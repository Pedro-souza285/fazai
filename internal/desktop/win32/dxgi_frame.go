package win32

import (
	"errors"
	"fmt"
	"image"
	"math"
)

// DXGI_MODE_ROTATION values. Unspecified (0) is treated as identity, as Windows does.
const (
	dxgiRotationUnspecified = 0
	dxgiRotationIdentity    = 1
	dxgiRotation90          = 2
	dxgiRotation180         = 3
	dxgiRotation270         = 4
)

// maxFramePitch bounds a mapped row pitch a driver may report: four times the widest row plus
// generous alignment, so pitch*height cannot overflow and a bogus pitch is refused.
const maxFramePitch = 4*maxCaptureSide + 4096

// frameLen returns how many bytes a mapped BGRA frame of w×h pixels with rows pitch bytes apart
// spans: every row but the last in full, the last up to its final pixel. It refuses sizes,
// pitches or totals that do not fit, so the result is a safe length for a view of the mapping.
func frameLen(w, h, pitch int) (int, error) {
	if w <= 0 || h <= 0 || w > maxCaptureSide || h > maxCaptureSide || w*h > maxCapturePixels {
		return 0, fmt.Errorf("win32: frame size %dx%d is not usable", w, h)
	}
	row := w * 4
	if pitch < row || pitch > maxFramePitch {
		return 0, fmt.Errorf("win32: frame row pitch %d does not fit %d pixels", pitch, w)
	}
	n := uint64(pitch)*uint64(h-1) + uint64(row)
	if n > math.MaxInt {
		return 0, fmt.Errorf("win32: frame of %d bytes does not fit in memory", n)
	}
	return int(n), nil
}

// rotatedSize returns the displayed size of a w×h desktop texture under rotation.
func rotatedSize(w, h int, rotation uint32) (int, int, error) {
	switch rotation {
	case dxgiRotationUnspecified, dxgiRotationIdentity, dxgiRotation180:
		return w, h, nil
	case dxgiRotation90, dxgiRotation270:
		return h, w, nil
	}
	return 0, 0, fmt.Errorf("win32: unknown monitor rotation %d", rotation)
}

// copyFrame converts a w×h BGRA frame whose rows are pitch bytes apart into dst, opaque RGBA and
// turned to the displayed orientation. dst must be exactly the rotated size. The fourth source
// byte is ignored: GDI leaves it undefined and the desktop has no meaningful alpha.
//
// Rotation follows DXGI_MODE_ROTATION: ROTATE90 shows the texture turned 90° clockwise.
func copyFrame(dst *image.RGBA, src []byte, w, h, pitch int, rotation uint32) error {
	n, err := frameLen(w, h, pitch)
	if err != nil {
		return err
	}
	if len(src) < n {
		return fmt.Errorf("win32: frame has %d bytes, %dx%d with pitch %d needs %d", len(src), w, h, pitch, n)
	}
	dw, dh, err := rotatedSize(w, h, rotation)
	if err != nil {
		return err
	}
	if dst == nil {
		return errors.New("win32: no destination image")
	}
	if !holds(dst, dw, dh) {
		return fmt.Errorf("win32: destination %v does not hold a %dx%d frame", dst.Bounds(), dw, dh)
	}
	if rotation == dxgiRotationUnspecified || rotation == dxgiRotationIdentity {
		for y := 0; y < h; y++ {
			s := src[y*pitch : y*pitch+w*4]
			d := dst.Pix[y*dst.Stride : y*dst.Stride+w*4]
			for i := 0; i < len(s); i += 4 {
				d[i], d[i+1], d[i+2], d[i+3] = s[i+2], s[i+1], s[i], 0xff
			}
		}
		return nil
	}
	// at maps a displayed pixel to its texture pixel.
	var at func(x, y int) (int, int)
	switch rotation {
	case dxgiRotation90:
		at = func(x, y int) (int, int) { return y, h - 1 - x }
	case dxgiRotation180:
		at = func(x, y int) (int, int) { return w - 1 - x, h - 1 - y }
	default: // dxgiRotation270
		at = func(x, y int) (int, int) { return w - 1 - y, x }
	}
	for y := 0; y < dh; y++ {
		d := dst.Pix[y*dst.Stride : y*dst.Stride+dw*4]
		for x := 0; x < dw; x++ {
			sx, sy := at(x, y)
			s := src[sy*pitch+sx*4 : sy*pitch+sx*4+4]
			d[x*4], d[x*4+1], d[x*4+2], d[x*4+3] = s[2], s[1], s[0], 0xff
		}
	}
	return nil
}

// holds reports whether dst is dw×dh and its Pix has room for dh rows of dw pixels Stride bytes
// apart. It divides instead of multiplying, so a huge Stride cannot overflow into a small size.
func holds(dst *image.RGBA, dw, dh int) bool {
	b := dst.Bounds()
	row := dw * 4 // dw is bounded by frameLen's limits
	if b.Dx() != dw || b.Dy() != dh || dst.Stride < row || len(dst.Pix) < row {
		return false
	}
	return dh == 1 || dst.Stride <= (len(dst.Pix)-row)/(dh-1)
}

// mappedPitch turns a driver-reported row pitch into an int, refusing values over maxFramePitch
// before the conversion so a large UINT cannot turn negative on 386.
func mappedPitch(p uint32) (int, error) {
	if p > maxFramePitch {
		return 0, fmt.Errorf("win32: frame row pitch %d is not usable", p)
	}
	return int(p), nil
}

// textureSize checks a desktop texture's UINT size against the capture limits, including its
// area, before anything (a staging texture, an image) is allocated for it.
func textureSize(w, h uint32) (int, int, error) {
	if w == 0 || h == 0 || w > maxCaptureSide || h > maxCaptureSide {
		return 0, 0, fmt.Errorf("win32: desktop texture %dx%d is not usable", w, h)
	}
	if _, err := frameLen(int(w), int(h), int(w)*4); err != nil {
		return 0, 0, err
	}
	return int(w), int(h), nil
}

// errNoFirstFrame means a new duplication delivered only a pointer update, so no desktop image
// is known yet; the caller falls back to GDI rather than copy an image never presented.
var errNoFirstFrame = errors.New("win32: the compositor sent no first frame")

// frameUpdate decides what an acquired frame means: copy it only when it carries a presented
// desktop image (lastPresent non-zero); keep the held copy when only the pointer moved. When no
// image is held yet, a pointer-only frame is errNoFirstFrame, so the caller falls back to GDI.
func frameUpdate(haveFrame bool, lastPresent int64) (bool, error) {
	switch {
	case lastPresent != 0:
		return true, nil
	case haveFrame:
		return false, nil
	}
	return false, errNoFirstFrame
}

// newFrame converts a w×h BGRA frame into a new displayed-orientation RGBA image: the one
// allocation a capture needs.
func newFrame(src []byte, w, h, pitch int, rotation uint32) (*image.RGBA, error) {
	if _, err := frameLen(w, h, pitch); err != nil {
		return nil, err
	}
	dw, dh, err := rotatedSize(w, h, rotation)
	if err != nil {
		return nil, err
	}
	img := image.NewRGBA(image.Rect(0, 0, dw, dh))
	if err := copyFrame(img, src, w, h, pitch, rotation); err != nil {
		return nil, err
	}
	return img, nil
}
