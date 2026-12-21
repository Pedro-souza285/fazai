package tools

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/adler32"
	"hash/crc32"
	"image"
	"math"
	"sync"
	"sync/atomic"
)

// encodePNG writes img as an 8-bit PNG (RGB when every pixel is opaque, else non-premultiplied
// RGBA) at deflate BestSpeed, filtering and compressing bands of rows in parallel. The
// single-threaded image/png encoder dominated a screenshot's wall time once scaling went parallel.
//
// Each band is deflated by its own compressor and ends with a sync flush (the last one with the
// final block), so the bands concatenate into one valid zlib stream whose Adler-32 is combined
// from the bands' checksums. A row's filter reads only the previous unfiltered row, which every
// band rebuilds from img, so the bands are independent. The band layout depends only on the
// height, so the bytes are the same on every machine and every run.
func encodePNG(ctx context.Context, img *image.RGBA) ([]byte, error) {
	if !validRGBA(img) {
		return nil, errors.New("encode png: invalid image")
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if err := pngCheckSize(w, h); err != nil {
		return nil, fmt.Errorf("encode png: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	opaque := img.Opaque()
	bpp := 4
	if opaque {
		bpp = 3
	}
	rowLen := 1 + w*bpp

	n := pngBands(h)
	bands := make([]pngBand, n)
	var stop atomic.Bool // set by a failed band: the others are pointless
	var wg sync.WaitGroup
	for i := range bands {
		y0 := int(int64(h) * int64(i) / int64(n))
		y1 := int(int64(h) * int64(i+1) / int64(n))
		wg.Go(func() {
			bd := &bands[i]
			if bd.err = bd.encode(ctx, &stop, img, y0, y1, bpp, rowLen, i == n-1); bd.err != nil {
				stop.Store(true)
			}
		})
	}
	wg.Wait()
	// The first real failure by band index; errPNGStopped only echoes another band's.
	for i := range bands {
		if err := bands[i].err; err != nil && !errors.Is(err, errPNGStopped) {
			return nil, fmt.Errorf("encode png: %w", err)
		}
	}
	// Unreachable (a band stops only after another failed), but never emit a partial stream.
	for i := range bands {
		if err := bands[i].err; err != nil {
			return nil, fmt.Errorf("encode png: %w", err)
		}
	}

	var adler uint32 = 1 // Adler-32 of the empty string
	size := 0
	for i := range bands {
		adler = adler32Concat(adler, bands[i].adler, bands[i].n)
		size += bands[i].buf.Len() + 12
	}
	var out bytes.Buffer
	out.Grow(len(pngSignature) + 25 + 2 + 4 + size + 12)
	out.WriteString(pngSignature)
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:], uint32(w))
	binary.BigEndian.PutUint32(ihdr[4:], uint32(h))
	ihdr[8] = 8 // bit depth
	ihdr[9] = 6 // truecolour with alpha
	if opaque {
		ihdr[9] = 2 // truecolour
	}
	// ihdr[10:13]: deflate, adaptive filtering, no interlace.
	writePNGChunk(&out, "IHDR", ihdr[:])
	// One IDAT per band: the zlib stream may be split across IDATs anywhere. CMF 0x78 is deflate
	// with a 32 KiB window; FLG 0x01 marks the fastest level and makes 0x7801 a multiple of 31.
	for i := range bands {
		data := bands[i].buf.Bytes()
		if i == 0 {
			data = append([]byte{0x78, 0x01}, data...)
		}
		if i == n-1 {
			data = binary.BigEndian.AppendUint32(data, adler)
		}
		writePNGChunk(&out, "IDAT", data)
	}
	writePNGChunk(&out, "IEND", nil)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

const (
	pngSignature = "\x89PNG\r\n\x1a\n"
	// minPNGBandRows keeps bands large enough that deflate still finds matches across rows and
	// the per-band flush overhead stays negligible.
	minPNGBandRows = 32
	// pngCancelRows is how often a band checks for cancellation.
	pngCancelRows = 16
)

// pngCheckSize bounds both edges by maxImageEdge, the screenshot contract, before any product:
// every row buffer, filter sum and chunk length then stays small even on 386. validRGBA has
// already checked the rectangle against Pix and Stride; this adds only the size policy.
func pngCheckSize(w, h int) error {
	if w < 1 || h < 1 || w > maxImageEdge || h > maxImageEdge {
		return fmt.Errorf("%dx%d image is outside 1..%d per edge", w, h, maxImageEdge)
	}
	return nil
}

// errPNGStopped ends a band early because another band failed.
var errPNGStopped = errors.New("stopped after another band failed")

// pngBands is the band count for h rows: at most maxScaleWorkers (one goroutine each, so it also
// bounds parallelism and compressor memory) and never fewer than minPNGBandRows rows per band.
// Images under 2*minPNGBandRows rows get one band, encoded on a single goroutine.
func pngBands(h int) int {
	return min(maxScaleWorkers, max(1, h/minPNGBandRows))
}

type pngBand struct {
	buf   bytes.Buffer // raw deflate data for rows [y0, y1)
	adler uint32       // Adler-32 of the band's filtered rows
	n     int64        // length of the band's filtered rows
	err   error
}

// encode filters and deflates rows [y0, y1) of img. A non-final band ends with a sync flush,
// which leaves the stream byte-aligned and open so the next band's blocks can follow.
func (bd *pngBand) encode(ctx context.Context, stop *atomic.Bool, img *image.RGBA, y0, y1, bpp, rowLen int, final bool) error {
	// Checked before the compressor's allocation so a cancelled encode starts no work.
	if err := ctx.Err(); err != nil {
		return err
	}
	if stop.Load() {
		return errPNGStopped
	}
	zw, err := flate.NewWriter(&bd.buf, flate.BestSpeed)
	if err != nil {
		return err
	}
	var cand [pngFilterCount][]byte
	for f := range cand {
		cand[f] = make([]byte, rowLen)
	}
	cur := make([]byte, rowLen-1)
	prev := make([]byte, rowLen-1) // zero above the first row, as the PNG spec requires
	if y0 > 0 {
		pngRow(prev, img, y0-1, bpp)
	}
	sum := adler32.New()
	for y := y0; y < y1; y++ {
		if y > y0 && (y-y0)%pngCancelRows == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			if stop.Load() {
				return errPNGStopped
			}
		}
		pngRow(cur, img, y, bpp)
		row := cand[pngChooseFilter(&cand, cur, prev, bpp)]
		if _, err := zw.Write(row); err != nil {
			return err
		}
		sum.Write(row)
		cur, prev = prev, cur
	}
	if final {
		err = zw.Close()
	} else {
		err = zw.Flush()
	}
	if err != nil {
		return err
	}
	bd.adler = sum.Sum32()
	bd.n = int64(y1-y0) * int64(rowLen)
	return nil
}

// pngRow writes row y of img (relative to its bounds) into dst as RGB or RGBA samples. image.RGBA
// is alpha-premultiplied but PNG stores unassociated alpha, so RGBA samples are divided by alpha
// the way color.NRGBAModel does (16-bit, truncating), which keeps the pixels image/png would write.
func pngRow(dst []byte, img *image.RGBA, y, bpp int) {
	b := img.Bounds()
	off := img.PixOffset(b.Min.X, b.Min.Y+y)
	src := img.Pix[off : off+4*b.Dx()]
	if bpp == 4 {
		dst = dst[:len(src)]
		for i := 0; i < len(src); i += 4 {
			switch a := uint32(src[i+3]); a {
			case 0xff:
				copy(dst[i:i+4], src[i:i+4])
			case 0:
				dst[i], dst[i+1], dst[i+2], dst[i+3] = 0, 0, 0, 0
			default:
				dst[i] = pngUnpremul(src[i], a)
				dst[i+1] = pngUnpremul(src[i+1], a)
				dst[i+2] = pngUnpremul(src[i+2], a)
				dst[i+3] = src[i+3]
			}
		}
		return
	}
	for i, j := 0, 0; i < len(src); i, j = i+4, j+3 {
		dst[j], dst[j+1], dst[j+2] = src[i], src[i+1], src[i+2]
	}
}

// pngUnpremul is c/a scaled to 8 bits through 16-bit samples (c, a widened by 0x101), for
// 0 < a < 255. The product is at most 0xffff*0xffff, so it fits uint32 on every target. An
// invalid c > a truncates to 8 bits, as color.NRGBAModel's conversion does.
func pngUnpremul(c byte, a uint32) byte {
	return byte(uint32(c) * 0x101 * 0xffff / (a * 0x101) >> 8)
}

func writePNGChunk(buf *bytes.Buffer, typ string, data []byte) {
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[:4], uint32(len(data)))
	copy(hdr[4:], typ)
	buf.Write(hdr[:])
	buf.Write(data)
	crc := crc32.NewIEEE()
	crc.Write(hdr[4:])
	crc.Write(data)
	buf.Write(binary.BigEndian.AppendUint32(nil, crc.Sum32()))
}

// adler32Concat returns the Adler-32 of X||Y from adler(X), adler(Y) and len(Y). With
// A = 1 + Σbytes and B = Σ(running A) mod 65521, appending Y adds A(Y)-1 to A and, since each of
// Y's len(Y) running sums is offset by A(X)-1, B(Y) + len(Y)·(A(X)-1) to B.
func adler32Concat(x, y uint32, lenY int64) uint32 {
	const mod = 65521
	ax, bx := uint64(x&0xffff), uint64(x>>16)
	ay, by := uint64(y&0xffff), uint64(y>>16)
	n := uint64(lenY) % mod
	a := (ax + ay + mod - 1) % mod
	b := (bx + by + n*((ax+mod-1)%mod)) % mod
	return uint32(b<<16 | a)
}

// PNG filter types (PNG spec, section 9.2).
const (
	pngFilterNone = iota
	pngFilterSub
	pngFilterUp
	pngFilterAverage
	pngFilterPaeth
	pngFilterCount
)

// pngChooseFilter fills cand[f] with cur filtered by each type f (cand[f][0] = f) and returns the
// type with the smallest sum of absolute signed differences, the heuristic the PNG spec suggests
// (section 12.8). Ties go to the lower type. A candidate stops once it cannot win; its buffer is
// then incomplete but never chosen.
func pngChooseFilter(cand *[pngFilterCount][]byte, cur, prev []byte, bpp int) int {
	best, bestSum := 0, -1
	for f := range pngFilterCount {
		limit := bestSum
		if limit < 0 {
			limit = math.MaxInt
		}
		cand[f][0] = byte(f)
		if s := pngFilterRow(cand[f][1:], cur, prev, bpp, f, limit); s < limit {
			best, bestSum = f, s
		}
	}
	return best
}

// pngFilterRow writes cur filtered by type f into dst and returns the sum of absolute signed
// differences, or a value >= limit as soon as the sum reaches limit. a, b and c are the bytes
// left of, above and above-left of the current one (zero outside the image).
// The type switch sits outside the byte loops: this is the encoder's hot path.
func pngFilterRow(dst, cur, prev []byte, bpp, f, limit int) int {
	dst, prev = dst[:len(cur)], prev[:len(cur)]
	sum := 0
	switch f {
	case pngFilterNone:
		for i, x := range cur {
			dst[i] = x
			if sum += pngCost(x); sum >= limit {
				return sum
			}
		}
	case pngFilterSub:
		for i, x := range cur {
			var a byte
			if i >= bpp {
				a = cur[i-bpp]
			}
			dst[i] = x - a
			if sum += pngCost(dst[i]); sum >= limit {
				return sum
			}
		}
	case pngFilterUp:
		for i, x := range cur {
			dst[i] = x - prev[i]
			if sum += pngCost(dst[i]); sum >= limit {
				return sum
			}
		}
	case pngFilterAverage:
		for i, x := range cur {
			var a byte
			if i >= bpp {
				a = cur[i-bpp]
			}
			dst[i] = x - byte((int(a)+int(prev[i]))/2)
			if sum += pngCost(dst[i]); sum >= limit {
				return sum
			}
		}
	case pngFilterPaeth:
		for i, x := range cur {
			var a, c byte
			if i >= bpp {
				a, c = cur[i-bpp], prev[i-bpp]
			}
			dst[i] = x - pngPaeth(a, prev[i], c)
			if sum += pngCost(dst[i]); sum >= limit {
				return sum
			}
		}
	}
	return sum
}

// pngCost is the magnitude of a filtered byte read as a signed difference.
func pngCost(d byte) int {
	return min(int(d), 256-int(d))
}

// pngPaeth is the Paeth predictor (PNG spec, section 9.4): whichever of a, b, c is nearest to
// a + b - c, preferring a, then b.
func pngPaeth(a, b, c byte) byte {
	p := int(a) + int(b) - int(c)
	pa, pb, pc := pngAbs(p-int(a)), pngAbs(p-int(b)), pngAbs(p-int(c))
	switch {
	case pa <= pb && pa <= pc:
		return a
	case pb <= pc:
		return b
	}
	return c
}

func pngAbs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
