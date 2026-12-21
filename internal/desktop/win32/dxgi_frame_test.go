package win32

import (
	"errors"
	"image"
	"math"
	"testing"
)

// bgraFrame builds a w×h BGRA frame with rows pitch bytes apart. Pixel (x, y) holds B = index,
// G = ^index, R = 7 and X = 0x55; padding bytes are 0xEE so a read past a row shows up.
func bgraFrame(w, h, pitch int) []byte {
	src := make([]byte, pitch*h)
	for i := range src {
		src[i] = 0xEE
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*w + x
			o := y*pitch + x*4
			src[o], src[o+1], src[o+2], src[o+3] = byte(i), ^byte(i), 7, 0x55
		}
	}
	return src
}

// texel returns the RGBA the frame's texture pixel (x, y) must become.
func texel(w, x, y int) [4]byte {
	i := y*w + x
	return [4]byte{7, ^byte(i), byte(i), 0xff}
}

func TestFrameLen(t *testing.T) {
	for _, c := range []struct {
		w, h, pitch, want int
	}{
		{1, 1, 4, 4},
		{3, 2, 12, 24},
		// padded rows: the last row ends at its last pixel
		{3, 2, 16, 28},
		{1920, 1080, 7680, 7680 * 1080},
		{maxCaptureSide, 1, maxCaptureSide * 4, maxCaptureSide * 4},
	} {
		got, err := frameLen(c.w, c.h, c.pitch)
		if err != nil || got != c.want {
			t.Errorf("frameLen(%d, %d, %d) = %d, %v; want %d", c.w, c.h, c.pitch, got, err, c.want)
		}
	}
	for _, c := range []struct{ w, h, pitch int }{
		{0, 1, 4}, {1, 0, 4}, {-1, 1, 4}, {1, -1, 4},
		// pitch shorter than a row, absurd pitch
		{2, 1, 7}, {1, 1, maxFramePitch + 1},
		// too wide, too tall, area over the limit
		{maxCaptureSide + 1, 1, 1 << 20}, {1, maxCaptureSide + 1, 4},
		{maxCaptureSide, maxCaptureSide, maxCaptureSide * 4},
		{math.MaxInt, 1, 4},
		{1, math.MaxInt, 4},
	} {
		if n, err := frameLen(c.w, c.h, c.pitch); err == nil {
			t.Errorf("frameLen(%d, %d, %d) = %d, want an error", c.w, c.h, c.pitch, n)
		}
	}
}

func TestRotatedSize(t *testing.T) {
	for rot, want := range map[uint32][2]int{
		dxgiRotationUnspecified: {3, 2}, dxgiRotationIdentity: {3, 2}, dxgiRotation180: {3, 2},
		dxgiRotation90: {2, 3}, dxgiRotation270: {2, 3},
	} {
		w, h, err := rotatedSize(3, 2, rot)
		if err != nil || w != want[0] || h != want[1] {
			t.Errorf("rotation %d: %dx%d, %v; want %dx%d", rot, w, h, err, want[0], want[1])
		}
	}
	if _, _, err := rotatedSize(3, 2, 5); err == nil {
		t.Error("rotation 5 accepted")
	}
}

func TestCopyFrameIdentityPaddedPitch(t *testing.T) {
	for _, pitch := range []int{12, 16, 64} {
		const w, h = 3, 4
		src := bgraFrame(w, h, pitch)
		img, err := newFrame(src[:pitch*(h-1)+w*4], w, h, pitch, dxgiRotationIdentity)
		if err != nil {
			t.Fatalf("pitch %d: %v", pitch, err)
		}
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				o := img.PixOffset(x, y)
				if got := [4]byte(img.Pix[o : o+4]); got != texel(w, x, y) {
					t.Fatalf("pitch %d (%d,%d) = %v, want %v", pitch, x, y, got, texel(w, x, y))
				}
			}
		}
	}
}

// TestCopyFrameRotations checks every rotation against an independent description: where each
// corner of the texture must end up on screen.
func TestCopyFrameRotations(t *testing.T) {
	const w, h, pitch = 3, 2, 20
	src := bgraFrame(w, h, pitch)
	// Texture rows: 0 1 2 / 3 4 5. ROTATE90 shows it turned clockwise.
	for _, c := range []struct {
		rot    uint32
		dw, dh int
		want   []int // texture index shown at each displayed pixel, row by row
	}{
		{dxgiRotationUnspecified, 3, 2, []int{0, 1, 2, 3, 4, 5}},
		{dxgiRotationIdentity, 3, 2, []int{0, 1, 2, 3, 4, 5}},
		{dxgiRotation90, 2, 3, []int{3, 0, 4, 1, 5, 2}},
		{dxgiRotation180, 3, 2, []int{5, 4, 3, 2, 1, 0}},
		{dxgiRotation270, 2, 3, []int{2, 5, 1, 4, 0, 3}},
	} {
		img, err := newFrame(src, w, h, pitch, c.rot)
		if err != nil {
			t.Fatalf("rotation %d: %v", c.rot, err)
		}
		if img.Rect.Dx() != c.dw || img.Rect.Dy() != c.dh {
			t.Fatalf("rotation %d: %v, want %dx%d", c.rot, img.Rect, c.dw, c.dh)
		}
		for k, idx := range c.want {
			x, y := k%c.dw, k/c.dw
			o := img.PixOffset(x, y)
			if got, want := [4]byte(img.Pix[o:o+4]), texel(w, idx%w, idx/w); got != want {
				t.Errorf("rotation %d (%d,%d) = %v, want texture %d %v", c.rot, x, y, got, idx, want)
			}
		}
	}
}

func TestCopyFrameRejects(t *testing.T) {
	const w, h, pitch = 3, 2, 16
	src := bgraFrame(w, h, pitch)
	need := pitch*(h-1) + w*4
	if _, err := newFrame(src[:need-1], w, h, pitch, dxgiRotationIdentity); err == nil {
		t.Error("a short frame was read")
	}
	if _, err := newFrame(src, w, h, pitch, 9); err == nil {
		t.Error("an unknown rotation was accepted")
	}
	if _, err := newFrame(src, w, h, w*4-1, dxgiRotationIdentity); err == nil {
		t.Error("a pitch shorter than a row was accepted")
	}
	for _, dst := range []*image.RGBA{
		nil,
		// the rotated size, the wrong height, too little memory, a stride under a row
		image.NewRGBA(image.Rect(0, 0, 2, 3)),
		image.NewRGBA(image.Rect(0, 0, 3, 1)),
		{Pix: make([]byte, 8), Stride: 12, Rect: image.Rect(0, 0, 3, 2)},
		{Pix: make([]byte, 64), Stride: 4, Rect: image.Rect(0, 0, 3, 2)},
	} {
		if err := copyFrame(dst, src, w, h, pitch, dxgiRotationIdentity); err == nil {
			t.Errorf("copyFrame into %v accepted", dst)
		}
	}
}

func TestCopyFrameIntoSubImageStride(t *testing.T) {
	// A destination whose stride is wider than its rows (a sub-image buffer) is written row by
	// row without touching the gap.
	const w, h, pitch = 2, 2, 8
	src := bgraFrame(w, h, pitch)
	dst := &image.RGBA{Pix: make([]byte, 16*h), Stride: 16, Rect: image.Rect(0, 0, w, h)}
	for i := range dst.Pix {
		dst.Pix[i] = 0xAB
	}
	if err := copyFrame(dst, src, w, h, pitch, dxgiRotationIdentity); err != nil {
		t.Fatal(err)
	}
	for y := 0; y < h; y++ {
		for i := w * 4; i < dst.Stride; i++ {
			if dst.Pix[y*dst.Stride+i] != 0xAB {
				t.Fatalf("row %d gap byte %d was written", y, i)
			}
		}
	}
}

// Regression: a destination stride so large that stride*(rows-1) overflows must be refused, not
// make the copy index outside the buffer.
func TestCopyFrameRejectsOverflowingStride(t *testing.T) {
	const w, h, pitch = 2, 3, 8
	src := bgraFrame(w, h, pitch)
	for _, stride := range []int{math.MaxInt/2 + 1, math.MaxInt, math.MaxInt/(h-1) + 1} {
		dst := &image.RGBA{Pix: make([]byte, 64), Stride: stride, Rect: image.Rect(0, 0, w, h)}
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("stride %d: copy panicked: %v", stride, r)
				}
			}()
			if err := copyFrame(dst, src, w, h, pitch, dxgiRotationIdentity); err == nil {
				t.Errorf("stride %d accepted for a %d-byte buffer", stride, len(dst.Pix))
			}
		}()
	}
}

func TestMappedPitch(t *testing.T) {
	if p, err := mappedPitch(7680); err != nil || p != 7680 {
		t.Errorf("mappedPitch(7680) = %d, %v", p, err)
	}
	// Values that would turn negative in a 32-bit int must be refused before the conversion.
	for _, p := range []uint32{maxFramePitch + 1, 1 << 31, ^uint32(0)} {
		if got, err := mappedPitch(p); err == nil {
			t.Errorf("mappedPitch(%d) = %d, want an error", p, got)
		}
	}
}

func TestTextureSize(t *testing.T) {
	if w, h, err := textureSize(2560, 1440); err != nil || w != 2560 || h != 1440 {
		t.Errorf("textureSize(2560, 1440) = %d, %d, %v", w, h, err)
	}
	for _, c := range [][2]uint32{
		{0, 1}, {1, 0}, {maxCaptureSide + 1, 1}, {1, maxCaptureSide + 1}, {^uint32(0), ^uint32(0)},
		// each side fits, the area does not
		{maxCaptureSide, maxCaptureSide},
	} {
		if w, h, err := textureSize(c[0], c[1]); err == nil {
			t.Errorf("textureSize(%d, %d) = %d, %d, want an error", c[0], c[1], w, h)
		}
	}
}

func TestFrameUpdate(t *testing.T) {
	for _, c := range []struct {
		have        bool
		lastPresent int64
		copy        bool
		err         error
	}{
		{false, 42, true, nil},
		{true, 42, true, nil},
		{true, 0, false, nil},
		// a first frame with only a pointer update holds no desktop image
		{false, 0, false, errNoFirstFrame},
	} {
		got, err := frameUpdate(c.have, c.lastPresent)
		if got != c.copy || !errors.Is(err, c.err) || (c.err == nil) != (err == nil) {
			t.Errorf("frameUpdate(%v, %d) = %v, %v; want %v, %v", c.have, c.lastPresent, got, err, c.copy, c.err)
		}
	}
}
