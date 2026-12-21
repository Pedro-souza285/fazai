package winhud

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

const (
	// trayIconLogical is the notification area icon's side at 100% (SM_CXSMICON at 96 DPI).
	trayIconLogical = 16
	// iconHeaderSize is BITMAPINFOHEADER, which starts an icon resource.
	iconHeaderSize = 40
	// minIconSide and maxIconSide are the icon at the smallest and largest DPI (trayIconSide).
	minIconSide = trayIconLogical * minDPI / baseDPI
	maxIconSide = trayIconLogical * maxDPI / baseDPI
	// maxPixmapSide bounds a source image, far above any the tray renders.
	maxPixmapSide = 1024
)

// trayIconSide is the notification area icon's side in device pixels at sc: 16, 20, 24, 28 and
// 32 at 100% to 200%.
func trayIconSide(sc scale) int { return (trayIconLogical*sc.dpi + baseDPI/2) / baseDPI }

// trayIconBits is the icon for a set of pixmaps at exactly side pixels, as the bytes of a
// Windows icon resource. A size the set lacks is averaged down from the next larger one, so
// Windows never stretches the glyph itself.
func trayIconBits(set []tray.Pixmap, side int) ([]byte, error) {
	if side < minIconSide || side > maxIconSide {
		return nil, fmt.Errorf("winhud: tray icon side %d outside %d..%d", side, minIconSide, maxIconSide)
	}
	src, err := pickPixmap(set, side)
	if err != nil {
		return nil, err
	}
	return iconResource(resampleARGB(src.Data, int(src.Width), side), side), nil
}

// pickPixmap is the smallest pixmap at least side pixels wide, or the largest there is.
func pickPixmap(set []tray.Pixmap, side int) (tray.Pixmap, error) {
	var best tray.Pixmap
	for _, p := range set {
		if p.Width <= 0 || p.Width > maxPixmapSide || p.Width != p.Height || len(p.Data) != int(p.Width)*int(p.Height)*4 {
			return tray.Pixmap{}, fmt.Errorf("winhud: tray pixmap %dx%d holds %d bytes", p.Width, p.Height, len(p.Data))
		}
		have, w := int(best.Width), int(p.Width)
		if have == 0 || (have < side && w > have) || (w >= side && w < have) {
			best = p
		}
	}
	if best.Width == 0 {
		return tray.Pixmap{}, errors.New("winhud: no tray pixmaps")
	}
	return best, nil
}

// resampleARGB scales a from×from image of straight A, R, G, B bytes to to×to by area average.
// Colors are weighted by alpha, so transparent corners never darken the plate's edge. src is
// shared cache storage: it is only read, and returned as is when no scaling is needed.
func resampleARGB(src []byte, from, to int) []byte {
	if from == to {
		return src
	}
	out := make([]byte, to*to*4)
	// In units of 1/to source pixel, source pixel i covers [i*to, (i+1)*to) and destination
	// pixel d covers [d*from, (d+1)*from): every overlap is an exact integer.
	overlap := func(d, i int) int64 {
		return int64(min((d+1)*from, (i+1)*to) - max(d*from, i*to))
	}
	area := int64(from) * int64(from)
	for y := range to {
		for x := range to {
			var a, r, g, b int64
			for sy := y * from / to; sy < from && sy*to < (y+1)*from; sy++ {
				for sx := x * from / to; sx < from && sx*to < (x+1)*from; sx++ {
					p := src[(sy*from+sx)*4:]
					w := overlap(y, sy) * overlap(x, sx) * int64(p[0])
					a += w
					r += w * int64(p[1])
					g += w * int64(p[2])
					b += w * int64(p[3])
				}
			}
			if a == 0 {
				continue
			}
			// Averages of bytes: each is at most 255.
			q := out[(y*to+x)*4:]
			q[0] = byte((a + area/2) / area)
			q[1] = byte((r + a/2) / a)
			q[2] = byte((g + a/2) / a)
			q[3] = byte((b + a/2) / a)
		}
	}
	return out
}

// iconResource encodes straight ARGB pixels as CreateIconFromResourceEx reads an icon: a
// BITMAPINFOHEADER of twice the height, the BGRA rows bottom up, then the 1-bit AND mask, also
// bottom up with rows padded to 32 bits, set where the icon is fully transparent. trayIconBits
// bounds side, so no size here can overflow.
func iconResource(argb []byte, side int) []byte {
	stride := side * 4
	maskStride := (side + 31) / 32 * 4
	out := make([]byte, iconHeaderSize+(stride+maskStride)*side)
	le := binary.LittleEndian
	le.PutUint32(out[0:], iconHeaderSize)
	le.PutUint32(out[4:], uint32(side))
	le.PutUint32(out[8:], uint32(2*side))
	le.PutUint16(out[12:], 1)  // planes
	le.PutUint16(out[14:], 32) // bits per pixel; compression stays BI_RGB (0)
	le.PutUint32(out[20:], uint32((stride+maskStride)*side))
	pixels, mask := out[iconHeaderSize:], out[iconHeaderSize+stride*side:]
	for y := range side {
		row := side - 1 - y
		for x := range side {
			p := argb[(y*side+x)*4:]
			q := pixels[row*stride+x*4:]
			q[0], q[1], q[2], q[3] = p[3], p[2], p[1], p[0]
			if p[0] == 0 {
				mask[row*maskStride+x/8] |= 0x80 >> (x % 8)
			}
		}
	}
	return out
}
