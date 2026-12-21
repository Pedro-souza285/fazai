package tools

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"hash/adler32"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"math/rand/v2"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

// pngTestImage draws flat panels, noise and gradients so every filter type wins somewhere. alpha
// picks each pixel's alpha; colour channels are stored premultiplied (c <= a), as image.RGBA
// requires, so the image is valid.
func pngTestImage(w, h int, seed uint64, alpha func(x, y int, rng *rand.Rand) uint8) *image.RGBA {
	rng := rand.New(rand.NewPCG(seed, uint64(w)<<32|uint64(h)))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			var r, g, b uint8
			switch {
			case y%40 < 12:
				r, g, b = 30, 30, 36
			case x%97 < 20:
				r, g, b = uint8(rng.Uint32()), uint8(rng.Uint32()), uint8(rng.Uint32())
			default:
				r, g, b = uint8(x), uint8(y), uint8(x+y)
			}
			a := alpha(x, y, rng)
			premul := func(c uint8) uint8 { return uint8(uint32(c) * uint32(a) / 255) }
			i := img.PixOffset(x, y)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = premul(r), premul(g), premul(b), a
		}
	}
	return img
}

// pngDesktop is an opaque desktop-like frame: flat panels, a window with text-like runs and a
// gradient wallpaper, the content PNG sees in real screenshots.
func pngDesktop(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			r, g, b := uint8(30), uint8(32), uint8(36)
			switch {
			case y < 32:
				r, g, b = 50, 52, 58
			case x > w/8 && x < w/2 && y > h/6 && y < h*5/6:
				r, g, b = 245, 245, 245
				if (y/9)%3 == 0 && (x*7+y*3)%11 < 6 {
					r, g, b = 20, 20, 20
				}
			case x >= w/2:
				r, g, b = uint8(x*255/w), uint8(y*255/h), uint8((x+y)*127/(w+h))
			}
			i := img.PixOffset(x, y)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = r, g, b, 255
		}
	}
	return img
}

func opaqueAlpha(int, int, *rand.Rand) uint8 { return 255 }

func clearAlpha(int, int, *rand.Rand) uint8 { return 0 }

// mixedAlpha is mostly opaque with transparent, faint and half-covered pixels.
func mixedAlpha(x, y int, rng *rand.Rand) uint8 {
	switch (x + 3*y) % 7 {
	case 0:
		return uint8(rng.Uint32())
	case 1:
		return 0
	case 2:
		return 1 + uint8(rng.Uint32()%4)
	case 3:
		return 128
	}
	return 255
}

// translucentAlpha is never opaque, so RGBA is forced and every channel is unpremultiplied.
func translucentAlpha(_, _ int, rng *rand.Rand) uint8 { return 1 + uint8(rng.Uint32()%254) }

// padStride copies src into an image whose rows carry pad bytes of junk past the right edge.
func padStride(src *image.RGBA, pad int) *image.RGBA {
	b := src.Bounds()
	stride := 4*b.Dx() + pad
	dst := &image.RGBA{Pix: bytes.Repeat([]byte{0xab}, stride*b.Dy()), Stride: stride, Rect: b}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		copy(dst.Pix[dst.PixOffset(b.Min.X, y):][:4*b.Dx()], src.Pix[src.PixOffset(b.Min.X, y):][:4*b.Dx()])
	}
	return dst
}

// stdNRGBA is the reference: what image/png at BestSpeed stores for src, decoded.
func stdNRGBA(t *testing.T, src image.Image) image.Image {
	t.Helper()
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&buf, src); err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(&buf)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// assertSamePixels compares the decoded images as non-premultiplied 8-bit colours, the samples
// a PNG actually stores.
func assertSamePixels(t *testing.T, got, want image.Image) {
	t.Helper()
	gb, wb := got.Bounds(), want.Bounds()
	if gb.Dx() != wb.Dx() || gb.Dy() != wb.Dy() {
		t.Fatalf("decoded %v, want size %v", gb, wb)
	}
	for y := range wb.Dy() {
		for x := range wb.Dx() {
			g := color.NRGBAModel.Convert(got.At(gb.Min.X+x, gb.Min.Y+y)).(color.NRGBA)
			w := color.NRGBAModel.Convert(want.At(wb.Min.X+x, wb.Min.Y+y)).(color.NRGBA)
			if g != w {
				t.Fatalf("pixel (%d,%d) = %v, want %v", x, y, g, w)
			}
		}
	}
}

func mustEncodePNG(t *testing.T, img *image.RGBA) []byte {
	t.Helper()
	data, err := encodePNG(context.Background(), img)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type pngChunk struct {
	typ  string
	data []byte
}

// parsePNGChunks splits data into chunks, failing on a bad signature, length or CRC.
func parsePNGChunks(t *testing.T, data []byte) []pngChunk {
	t.Helper()
	if !bytes.HasPrefix(data, []byte(pngSignature)) {
		t.Fatal("missing PNG signature")
	}
	data = data[len(pngSignature):]
	var chunks []pngChunk
	for len(data) > 0 {
		if len(data) < 12 {
			t.Fatalf("truncated chunk header: %d bytes left", len(data))
		}
		n := binary.BigEndian.Uint32(data)
		if n > math.MaxInt32 || int(n) > len(data)-12 {
			t.Fatalf("chunk length %d exceeds the %d bytes left", n, len(data)-12)
		}
		body := data[4 : 8+n]
		if crc := binary.BigEndian.Uint32(data[8+n:]); crc != crc32.ChecksumIEEE(body) {
			t.Fatalf("chunk %q: CRC %08x, want %08x", body[:4], crc, crc32.ChecksumIEEE(body))
		}
		chunks = append(chunks, pngChunk{string(body[:4]), body[4:]})
		data = data[12+n:]
	}
	return chunks
}

func TestEncodePNGMatchesStdlibPixels(t *testing.T) {
	sub := func(img *image.RGBA, r image.Rectangle) *image.RGBA { return img.SubImage(r).(*image.RGBA) }
	cases := []struct {
		name string
		img  *image.RGBA
	}{
		{"opaque 1x1", pngTestImage(1, 1, 1, opaqueAlpha)},
		{"opaque 7x3", pngTestImage(7, 3, 1, opaqueAlpha)},
		{"opaque 1280x720", pngTestImage(1280, 720, 1, opaqueAlpha)},
		{"desktop 1280x800", pngDesktop(1280, 800)},
		{"translucent 1x1", pngTestImage(1, 1, 2, translucentAlpha)},
		{"translucent 97x61", pngTestImage(97, 61, 2, translucentAlpha)},
		{"translucent 1279x719", pngTestImage(1279, 719, 2, translucentAlpha)},
		{"mixed 333x257", pngTestImage(333, 257, 3, mixedAlpha)},
		{"transparent 64x40", pngTestImage(64, 40, 4, clearAlpha)},
		{"one translucent pixel", func() *image.RGBA {
			img := pngTestImage(50, 70, 5, opaqueAlpha)
			img.SetRGBA(49, 69, color.RGBA{R: 40, G: 20, B: 10, A: 80})
			return img
		}()},
		{"narrow column", pngTestImage(1, 300, 6, mixedAlpha)},
		{"narrow row", pngTestImage(300, 1, 6, mixedAlpha)},
		{"two columns tall", pngTestImage(2, 1000, 6, translucentAlpha)},
		{"subimage opaque", sub(pngTestImage(400, 300, 7, opaqueAlpha), image.Rect(17, 9, 350, 266))},
		{"subimage translucent", sub(pngTestImage(400, 300, 7, mixedAlpha), image.Rect(1, 33, 399, 290))},
		{"padded stride opaque", padStride(pngTestImage(123, 77, 8, opaqueAlpha), 12)},
		{"padded stride translucent", padStride(pngTestImage(123, 77, 8, translucentAlpha), 7)},
		{"padded subimage", sub(padStride(pngTestImage(200, 150, 9, mixedAlpha), 5), image.Rect(3, 5, 190, 141))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := png.Decode(bytes.NewReader(mustEncodePNG(t, c.img)))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			assertSamePixels(t, got, stdNRGBA(t, c.img))
		})
	}
}

// TestEncodePNGStripEdges covers heights around band boundaries, where a band's first row
// filters against the last row of the previous band.
func TestEncodePNGStripEdges(t *testing.T) {
	for _, h := range []int{
		minPNGBandRows - 1, minPNGBandRows, minPNGBandRows + 1,
		2*minPNGBandRows - 1, 2 * minPNGBandRows, 2*minPNGBandRows + 1,
		maxScaleWorkers*minPNGBandRows - 1, maxScaleWorkers * minPNGBandRows,
		maxScaleWorkers*minPNGBandRows + 1, (maxScaleWorkers+1)*minPNGBandRows + 5, 1001,
	} {
		for _, alpha := range []func(int, int, *rand.Rand) uint8{opaqueAlpha, mixedAlpha} {
			img := pngTestImage(37, h, uint64(h), alpha)
			data := mustEncodePNG(t, img)
			got, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("h=%d: decode: %v", h, err)
			}
			assertSamePixels(t, got, stdNRGBA(t, img))
			var idats int
			for _, c := range parsePNGChunks(t, data) {
				if c.typ == "IDAT" {
					idats++
				}
			}
			if idats != pngBands(h) {
				t.Fatalf("h=%d: %d IDAT chunks, want one per band (%d)", h, idats, pngBands(h))
			}
		}
	}
}

func TestPNGBandsBounded(t *testing.T) {
	for _, h := range []int{1, minPNGBandRows - 1, minPNGBandRows, 2*minPNGBandRows - 1, 1000, maxImageEdge} {
		n := pngBands(h)
		if n < 1 || n > maxScaleWorkers {
			t.Fatalf("pngBands(%d) = %d, want 1..%d", h, n, maxScaleWorkers)
		}
		if h < 2*minPNGBandRows && n != 1 {
			t.Fatalf("pngBands(%d) = %d, want one band for a short image", h, n)
		}
		if n > 1 && h/n < minPNGBandRows {
			t.Fatalf("pngBands(%d) = %d leaves bands under %d rows", h, n, minPNGBandRows)
		}
	}
}

// TestEncodePNGStream checks the container by hand: signature, chunk CRCs, IHDR, one zlib stream
// across the IDATs with a valid header and Adler-32, valid filter bytes, and IEND last.
func TestEncodePNGStream(t *testing.T) {
	for _, c := range []struct {
		img       *image.RGBA
		colorType byte
		bpp       int
	}{
		{pngTestImage(301, 517, 11, opaqueAlpha), 2, 3},
		{pngTestImage(301, 517, 11, mixedAlpha), 6, 4},
		{pngTestImage(5, 5, 11, clearAlpha), 6, 4},
	} {
		w, h := c.img.Bounds().Dx(), c.img.Bounds().Dy()
		chunks := parsePNGChunks(t, mustEncodePNG(t, c.img))
		types := make([]string, len(chunks))
		for i, ch := range chunks {
			types[i] = ch.typ
		}
		// Types only: printing chunk data would dump the whole image on failure.
		if len(chunks) < 3 || chunks[0].typ != "IHDR" || chunks[len(chunks)-1].typ != "IEND" || len(chunks[len(chunks)-1].data) != 0 {
			t.Fatalf("chunks %v, want IHDR, IDAT..., empty IEND", types)
		}
		want := make([]byte, 13)
		binary.BigEndian.PutUint32(want, uint32(w))
		binary.BigEndian.PutUint32(want[4:], uint32(h))
		want[8], want[9] = 8, c.colorType
		if !bytes.Equal(chunks[0].data, want) {
			t.Fatalf("IHDR % x, want % x", chunks[0].data, want)
		}
		var z []byte
		for _, ch := range chunks[1 : len(chunks)-1] {
			if ch.typ != "IDAT" {
				t.Fatalf("unexpected chunk %q", ch.typ)
			}
			z = append(z, ch.data...)
		}
		// Two header bytes, at least one deflate byte, four Adler-32 bytes.
		if len(z) < 7 {
			t.Fatalf("zlib stream of %d bytes", len(z))
		}
		if (int(z[0])<<8|int(z[1]))%31 != 0 || z[0]&0x0f != 8 {
			t.Fatalf("bad zlib header % x", z[:2])
		}
		// zlib.Reader verifies the trailing Adler-32 against the inflated data at EOF.
		zr, err := zlib.NewReader(bytes.NewReader(z))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(zr)
		if cerr := zr.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			t.Fatalf("inflate: %v", err)
		}
		if got := binary.BigEndian.Uint32(z[len(z)-4:]); got != adler32.Checksum(raw) {
			t.Fatalf("adler %08x, want %08x", got, adler32.Checksum(raw))
		}
		rowLen := 1 + w*c.bpp
		if len(raw) != h*rowLen {
			t.Fatalf("inflated %d bytes, want %d", len(raw), h*rowLen)
		}
		for y := range h {
			if f := raw[y*rowLen]; f >= pngFilterCount {
				t.Fatalf("row %d: filter type %d", y, f)
			}
		}
	}
}

// TestEncodePNGSizeNearStdlib guards against a regression to stored blocks or bad filtering: with
// the same level and heuristic the output stays close to image/png's.
func TestEncodePNGSizeNearStdlib(t *testing.T) {
	for _, img := range []*image.RGBA{
		pngTestImage(1280, 720, 12, opaqueAlpha),
		pngTestImage(1279, 719, 12, mixedAlpha),
		pngDesktop(1280, 800),
		pngDesktop(1280, 720),
	} {
		var std bytes.Buffer
		if err := (&png.Encoder{CompressionLevel: png.BestSpeed}).Encode(&std, img); err != nil {
			t.Fatal(err)
		}
		if n := len(mustEncodePNG(t, img)); float64(n) > float64(std.Len())*1.1+1024 {
			t.Errorf("%v: %d bytes vs stdlib %d", img.Bounds(), n, std.Len())
		}
	}
}

func TestEncodePNGInvalid(t *testing.T) {
	ok := pngTestImage(4, 4, 13, opaqueAlpha)
	cases := map[string]*image.RGBA{
		"nil":          nil,
		"empty":        image.NewRGBA(image.Rect(0, 0, 0, 0)),
		"zero width":   {Pix: nil, Stride: 0, Rect: image.Rect(0, 0, 0, 4)},
		"zero height":  {Pix: make([]byte, 16), Stride: 16, Rect: image.Rect(0, 0, 4, 0)},
		"inverted":     {Pix: make([]byte, 64), Stride: 16, Rect: image.Rectangle{Min: image.Pt(4, 4), Max: image.Pt(0, 0)}},
		"short stride": {Pix: ok.Pix, Stride: 12, Rect: ok.Rect},
		"short pix":    {Pix: ok.Pix[:63], Stride: 16, Rect: ok.Rect},
		"huge rect":    {Pix: ok.Pix, Stride: 16, Rect: image.Rect(0, 0, 1<<20, 1<<20)},
		"too wide":     image.NewRGBA(image.Rect(0, 0, maxImageEdge+1, 1)),
		"too tall":     image.NewRGBA(image.Rect(0, 0, 1, maxImageEdge+1)),
	}
	for name, img := range cases {
		t.Run(name, func(t *testing.T) {
			if data, err := encodePNG(context.Background(), img); err == nil {
				t.Fatalf("encoded %d bytes, want an error", len(data))
			}
		})
	}
}

func TestPNGCheckSize(t *testing.T) {
	for _, c := range []struct {
		w, h int
		ok   bool
	}{
		{1, 1, true},
		{maxImageEdge, maxImageEdge, true},
		{0, 1, false},
		{1, 0, false},
		{-1, 5, false},
		{maxImageEdge + 1, 1, false},
		{1, maxImageEdge + 1, false},
		{math.MaxInt32, math.MaxInt32, false}, // products would wrap int32 on 386
		{math.MaxInt, 1, false},
		{1, math.MinInt, false},
	} {
		if err := pngCheckSize(c.w, c.h); (err == nil) != c.ok {
			t.Errorf("pngCheckSize(%d, %d) = %v, want ok=%v", c.w, c.h, err, c.ok)
		}
	}
}

// TestPNGRowUnpremultiplies checks every (colour, alpha) pair, invalid c > a included, against
// color.NRGBAModel, and that opaque rows drop alpha and pass colour through unchanged.
func TestPNGRowUnpremultiplies(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 256, 256))
	for a := range 256 {
		for c := range 256 {
			i := img.PixOffset(c, a)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = byte(c), byte(255-c), byte(c/2), byte(a)
		}
	}
	row := make([]byte, 4*256)
	for a := range 256 {
		pngRow(row, img, a, 4)
		for c := range 256 {
			want := color.NRGBAModel.Convert(img.RGBAAt(c, a)).(color.NRGBA)
			got := color.NRGBA{R: row[4*c], G: row[4*c+1], B: row[4*c+2], A: row[4*c+3]}
			if got != want {
				t.Fatalf("RGBA %v: got %v, want %v", img.RGBAAt(c, a), got, want)
			}
		}
	}
	rgb := make([]byte, 3*256)
	pngRow(rgb, img, 255, 3)
	for c := range 256 {
		if rgb[3*c] != byte(c) || rgb[3*c+1] != byte(255-c) || rgb[3*c+2] != byte(c/2) {
			t.Fatalf("opaque pixel %d: got % x", c, rgb[3*c:3*c+3])
		}
	}
}

func TestAdler32Concat(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	modes := []struct {
		name string
		byte func() byte
	}{
		{"zeros", func() byte { return 0 }},
		{"ones", func() byte { return 0xff }}, // largest sums: most modular reductions
		{"random", func() byte { return byte(rng.Uint32()) }},
	}
	for _, n := range [][2]int{{0, 0}, {1, 0}, {0, 1}, {5, 7}, {65521, 3}, {3, 65521}, {70000, 140000}, {5552, 5553}} {
		for _, mx := range modes {
			for _, my := range modes {
				x, y := make([]byte, n[0]), make([]byte, n[1])
				for i := range x {
					x[i] = mx.byte()
				}
				for i := range y {
					y[i] = my.byte()
				}
				want := adler32.Checksum(append(append([]byte{}, x...), y...))
				if got := adler32Concat(adler32.Checksum(x), adler32.Checksum(y), int64(len(y))); got != want {
					t.Fatalf("concat %v %s+%s: %08x, want %08x", n, mx.name, my.name, got, want)
				}
			}
		}
	}
}

// TestPNGFilterRowSpec checks each filter against the PNG spec definitions computed directly,
// including the a/c = 0 left edge and the Paeth tie order.
func TestPNGFilterRowSpec(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for _, bpp := range []int{3, 4} {
		cur, prev := make([]byte, 5*bpp+2), make([]byte, 5*bpp+2)
		for i := range cur {
			cur[i], prev[i] = byte(rng.Uint32()), byte(rng.Uint32())
		}
		cur[0], prev[0] = 255, 0 // a wrap-around difference
		for f := range pngFilterCount {
			dst := make([]byte, len(cur))
			pngFilterRow(dst, cur, prev, bpp, f, math.MaxInt)
			for i, x := range cur {
				var a, c int
				if i >= bpp {
					a, c = int(cur[i-bpp]), int(prev[i-bpp])
				}
				b := int(prev[i])
				var pred int
				switch f {
				case pngFilterSub:
					pred = a
				case pngFilterUp:
					pred = b
				case pngFilterAverage:
					pred = (a + b) / 2
				case pngFilterPaeth:
					p := a + b - c
					pa, pb, pc := pngAbs(p-a), pngAbs(p-b), pngAbs(p-c)
					switch {
					case pa <= pb && pa <= pc:
						pred = a
					case pb <= pc:
						pred = b
					default:
						pred = c
					}
				}
				if want := byte(int(x) - pred); dst[i] != want {
					t.Fatalf("bpp %d filter %d byte %d: %d, want %d", bpp, f, i, dst[i], want)
				}
			}
		}
	}
	// Ties that decide the result, with p = a+b-c and distances pa, pb, pc from p.
	for _, c := range []struct{ a, b, c, want byte }{
		{6, 0, 2, 6},      // p=4: pa=2 ties pc=2 (pb=4): a wins over c
		{0, 6, 2, 6},      // p=4: pb=2 ties pc=2 (pa=4): b wins over c
		{1, 9, 5, 5},      // p=5: pa=4 ties pb=4 but pc=0 wins
		{3, 3, 3, 3},      // three-way tie at 0
		{200, 10, 0, 200}, // p=210: pa=10 < pb=200 < pc=210
		{0, 0, 255, 0},    // p=-255: pa=pb=255 < pc=510, a
	} {
		if got := pngPaeth(c.a, c.b, c.c); got != c.want {
			t.Fatalf("paeth(%d,%d,%d) = %d, want %d", c.a, c.b, c.c, got, c.want)
		}
	}
}

// TestPNGChooseFilterMinimum checks the chooser returns a filter whose complete row has the
// smallest cost, with ties going to the lower type.
func TestPNGChooseFilterMinimum(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	const bpp, n = 4, 64
	var cand [pngFilterCount][]byte
	for f := range cand {
		cand[f] = make([]byte, n+1)
	}
	cost := func(row []byte) (s int) {
		for _, d := range row {
			s += pngCost(d)
		}
		return s
	}
	for trial := range 200 {
		cur, prev := make([]byte, n), make([]byte, n)
		for i := range cur {
			switch trial % 4 {
			case 0: // flat: every filter but None ties at zero after the first pixel
				cur[i], prev[i] = 7, 7
			case 1:
				cur[i], prev[i] = byte(i), byte(i)
			default:
				cur[i], prev[i] = byte(rng.Uint32()), byte(rng.Uint32())
			}
		}
		got := pngChooseFilter(&cand, cur, prev, bpp)
		full := make([]byte, n)
		costs := make([]int, pngFilterCount)
		for f := range pngFilterCount {
			pngFilterRow(full, cur, prev, bpp, f, math.MaxInt)
			costs[f] = cost(full)
		}
		best := 0
		for f := range costs {
			if costs[f] < costs[best] {
				best = f
			}
		}
		if got != best {
			t.Fatalf("trial %d: chose %d, want %d (costs %v)", trial, got, best, costs)
		}
		pngFilterRow(full, cur, prev, bpp, got, math.MaxInt)
		if cand[got][0] != byte(got) || !bytes.Equal(cand[got][1:], full) {
			t.Fatalf("trial %d: chosen buffer is not the full filtered row", trial)
		}
	}
}

// TestEncodePNGDeterministic encodes one image from several goroutines and under one and many
// procs: the bytes must not depend on scheduling or the CPU count.
func TestEncodePNGDeterministic(t *testing.T) {
	img := pngTestImage(640, 1000, 14, mixedAlpha)
	want := mustEncodePNG(t, img)

	got := func() []byte {
		// Deferred so a Fatal inside (runtime.Goexit) still restores it for later tests.
		defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
		return mustEncodePNG(t, img)
	}()
	if !bytes.Equal(got, want) {
		t.Fatal("output differs with GOMAXPROCS=1")
	}

	const workers = 4
	outs := make([][]byte, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			for range 2 {
				if outs[i], errs[i] = encodePNG(context.Background(), img); errs[i] != nil {
					return
				}
			}
		})
	}
	wg.Wait()
	for i := range workers {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if !bytes.Equal(outs[i], want) {
			t.Fatalf("goroutine %d: output differs", i)
		}
	}
}

// errAfterCtx reports Canceled from the (n+1)th Err call on, so cancellation lands at a known
// point. encodePNG polls Err rather than Done, which this context never closes.
type errAfterCtx struct {
	context.Context
	n     int64
	calls atomic.Int64
}

func (c *errAfterCtx) Err() error {
	if c.calls.Add(1) > c.n {
		return context.Canceled
	}
	return nil
}

func TestEncodePNGCancel(t *testing.T) {
	img := pngTestImage(64, maxImageEdge, 15, opaqueAlpha)
	bands := pngBands(img.Bounds().Dy())
	rowsPerBand := img.Bounds().Dy() / bands

	t.Run("before start", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := encodePNG(ctx, img); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want Canceled", err)
		}
	})
	// The entry check passes, then every band sees the cancel at its first row and stops.
	t.Run("at band start", func(t *testing.T) {
		ctx := &errAfterCtx{Context: context.Background(), n: 1}
		if _, err := encodePNG(ctx, img); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want Canceled", err)
		}
		if calls := ctx.calls.Load(); calls != int64(1+bands) {
			t.Fatalf("%d Err calls, want %d: a band kept working after the cancel", calls, 1+bands)
		}
	})
	// Every band passes its first check and is cancelled mid-band, pngCancelRows rows in.
	t.Run("mid band", func(t *testing.T) {
		if rowsPerBand <= pngCancelRows {
			t.Fatalf("bands of %d rows are too short for a mid-band check", rowsPerBand)
		}
		ctx := &errAfterCtx{Context: context.Background(), n: int64(1 + bands)}
		if _, err := encodePNG(ctx, img); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want Canceled", err)
		}
		if calls := ctx.calls.Load(); calls != int64(1+2*bands) {
			t.Fatalf("%d Err calls, want %d", calls, 1+2*bands)
		}
	})
	// A one-band image shorter than pngCancelRows makes exactly three checks: entry, band start
	// and after assembly. Cancelling at the third discards the finished file.
	t.Run("after assembly", func(t *testing.T) {
		small := pngTestImage(9, pngCancelRows-1, 16, mixedAlpha)
		if n := pngBands(small.Bounds().Dy()); n != 1 {
			t.Fatalf("%d bands, want 1", n)
		}
		ctx := &errAfterCtx{Context: context.Background(), n: 2}
		data, err := encodePNG(ctx, small)
		if !errors.Is(err, context.Canceled) || data != nil {
			t.Fatalf("got %d bytes, err %v; want nil, Canceled", len(data), err)
		}
		if calls := ctx.calls.Load(); calls != 3 {
			t.Fatalf("%d Err calls, want 3", calls)
		}
		// One check fewer passes: the same encode succeeds.
		ok := &errAfterCtx{Context: context.Background(), n: 3}
		if _, err := encodePNG(ok, small); err != nil {
			t.Fatalf("with the third check passing: %v", err)
		}
	})
}
