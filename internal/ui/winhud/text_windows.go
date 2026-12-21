//go:build windows

package winhud

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fontCount is the number of Font roles; the role constants are 0..fontCount-1.
const fontCount = int(FontMono) + 1

// Face preferences per role, best first: Windows 11's variable Segoe UI, then Segoe UI (every
// Windows since Vista). The fixed-pitch role prefers Cascadia Mono, then Consolas. GDI's font
// linking fills in scripts a face lacks (CJK, emoji) for both measuring and drawing.
var (
	uiFaces   = []string{"Segoe UI Variable Text", "Segoe UI"}
	monoFaces = []string{"Cascadia Mono", "Consolas"}
)

// gdiText is one DPI's fonts drawn with GDI. Text is drawn white on black with grayscale
// antialiasing into a DIB and read back as coverage, so it gets real per-pixel alpha on the
// layered window (GDI alone leaves alpha at zero). It belongs to the thread that made it.
type gdiText struct {
	sc    scale
	fonts [fontCount]uintptr
	faces [fontCount]string
	buf   *dib // the drawing target, grown as lines need; its DC also measures
	// stray are fonts GDI refused to delete, possibly still selected into a DC that could not
	// get its previous font back; close deletes them once the DCs are gone.
	stray []uintptr
	err   error
}

// newGDIText makes the role fonts at sc. On any failure it frees what it made.
func newGDIText(sc scale) (_ *gdiText, err error) {
	if sc.dpi == 0 {
		return nil, errors.New("winhud: text at no DPI")
	}
	t := &gdiText{sc: sc}
	defer func() {
		if err != nil {
			err = errors.Join(err, t.close())
		}
	}()
	if t.buf, err = newDIB(1, 1); err != nil {
		return nil, err
	}
	for f := range Font(fontCount) {
		faces := uiFaces
		if f.Monospace() {
			faces = monoFaces
		}
		if t.fonts[f], t.faces[f], err = t.createFont(f, faces); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// createFont makes f's font at the DPI from the first face installed. When none is, it keeps
// what GDI substitutes for the last one rather than fail: text in another face beats no HUD.
func (t *gdiText) createFont(f Font, faces []string) (uintptr, string, error) {
	spec := f.Spec()
	px := max(1, (spec.Size*t.sc.dpi+baseDPI/2)/baseDPI)
	italic := uintptr(0)
	if f.Italic() {
		italic = 1
	}
	for i, face := range faces {
		name, err := windows.UTF16PtrFromString(face)
		if err != nil {
			return 0, "", fmt.Errorf("winhud: font name %q: %w", face, err)
		}
		// ABI: CreateFontW takes 14 arguments: height (negative: character height in pixels),
		// width, escapement, orientation, weight, italic, underline, strikeout, charset,
		// out precision, clip precision, quality, pitch and family, face name; it returns an
		// HFONT freed by DeleteObject. name is Go memory kept alive for the call.
		h, lastErr := call(procCreateFontW, uintptr(-px), 0, 0, 0, uintptr(spec.Weight), italic, 0, 0,
			defaultCharset, outTTPrecis, clipDefaultPrecis, antialiasedQuality, ffDontCare, uintptr(unsafe.Pointer(name)))
		runtime.KeepAlive(name)
		if h == 0 {
			return 0, "", failed("create font "+face, lastErr)
		}
		got, err := t.faceOf(h)
		if err != nil {
			return 0, "", errors.Join(err, t.deleteFont(h))
		}
		if got == face || i == len(faces)-1 {
			return h, got, nil
		}
		if err := t.deleteFont(h); err != nil {
			return 0, "", err
		}
	}
	return 0, "", errors.New("winhud: no font faces to try")
}

// deleteFont frees h. A font GDI refuses to delete is kept for close, after the DCs are gone.
func (t *gdiText) deleteFont(h uintptr) error {
	// ABI: DeleteObject(HGDIOBJ) returns BOOL; it fails for an object selected into a DC.
	if r, lastErr := call(procDeleteObject, h); r == 0 {
		t.stray = append(t.stray, h)
		return failed("delete font", lastErr)
	}
	return nil
}

// faceOf is the face GDI actually chose for font h.
func (t *gdiText) faceOf(h uintptr) (_ string, err error) {
	restore, err := t.selectFont(h)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, restore()) }()
	var buf [lfFaceSize]uint16
	// ABI: GetTextFaceW(HDC, int count, LPWSTR) copies at most count UTF-16 units including
	// the NUL and returns how many it copied, 0 on failure. buf is Go memory kept alive.
	n, lastErr := call(procGetTextFaceW, t.buf.dc, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
	runtime.KeepAlive(&buf)
	if n == 0 || n > uintptr(len(buf)) {
		return "", failed("read font face", lastErr)
	}
	return windows.UTF16ToString(buf[:]), nil
}

// selectFont selects h into the drawing DC and returns how to put the previous font back.
func (t *gdiText) selectFont(h uintptr) (restore func() error, err error) {
	if t.buf == nil {
		return nil, errors.New("winhud: text renderer is closed")
	}
	dc := t.buf.dc
	// ABI: SelectObject(HDC, HGDIOBJ) returns the object it replaced, NULL or HGDI_ERROR on
	// failure.
	old, lastErr := call(procSelectObject, dc, h)
	if old == 0 || old == hgdiError {
		return nil, failed("select font", lastErr)
	}
	return func() error {
		if r, lastErr := call(procSelectObject, dc, old); r == 0 || r == hgdiError {
			return failed("restore font", lastErr)
		}
		return nil
	}, nil
}

func (t *gdiText) scale() scale { return t.sc }

// record keeps the first failure for takeErr.
func (t *gdiText) record(err error) {
	if t.err == nil {
		t.err = err
	}
}

func (t *gdiText) takeErr() error {
	err := t.err
	t.err = nil
	return err
}

// utf16Of encodes s without its NUL. Scene text has no NUL (control characters are drawn as
// U+FFFD), so an error here is a bug upstream.
func utf16Of(s string) ([]uint16, error) {
	u, err := windows.UTF16FromString(s)
	if err != nil {
		return nil, fmt.Errorf("winhud: text to draw: %w", err)
	}
	return u[:len(u)-1], nil
}

// extent is s's size in device pixels at f.
func (t *gdiText) extent(u []uint16, f Font) (_ size, err error) {
	if len(u) == 0 {
		return size{}, nil
	}
	restore, err := t.selectFont(t.fonts[f])
	if err != nil {
		return size{}, err
	}
	defer func() { err = errors.Join(err, restore()) }()
	var sz size
	// ABI: GetTextExtentPoint32W(HDC, LPCWSTR, int count, SIZE*) returns BOOL; u and sz are
	// Go memory kept alive across the call.
	r, lastErr := call(procGetTextExtentPoint32W, t.buf.dc, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)), uintptr(unsafe.Pointer(&sz)))
	runtime.KeepAlive(u)
	runtime.KeepAlive(&sz)
	if r == 0 || sz.cx < 0 || sz.cy < 0 {
		return size{}, failed("measure text", lastErr)
	}
	return sz, nil
}

// Advance is s's width at f in logical pixels, rounded up so a line that measures as fitting
// does fit in device pixels. A failure measures as 0 and is kept for takeErr.
func (t *gdiText) Advance(s string, f Font) int {
	if s == "" {
		return 0
	}
	u, err := utf16Of(s)
	if err == nil {
		var sz size
		if sz, err = t.extent(u, f); err == nil {
			return int((int64(sz.cx)*baseDPI + int64(t.sc.dpi) - 1) / int64(t.sc.dpi))
		}
	}
	t.record(err)
	return 0
}

// draw renders s white on black into the DIB and reads the green channel back as coverage:
// grayscale antialiasing makes the channels equal.
func (t *gdiText) draw(m mask, s string, f Font) (err error) {
	if m.w <= 0 || m.h <= 0 || len(m.cov) < m.w*m.h {
		return fmt.Errorf("winhud: bad text mask %d×%d", m.w, m.h)
	}
	u, err := utf16Of(s)
	if err != nil || len(u) == 0 {
		return err
	}
	sz, err := t.extent(u, f)
	if err != nil {
		return err
	}
	if err := t.grow(m.w, m.h); err != nil {
		return err
	}
	// The DIB is read and cleared by the CPU below; earlier batched drawing must be done.
	if err := flush(); err != nil {
		return err
	}
	pix := t.buf.pixels()
	stride := t.buf.w * 4
	for y := range m.h {
		clear(pix[y*stride : y*stride+m.w*4])
	}
	restore, err := t.selectFont(t.fonts[f])
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, restore()) }()
	// ABI: SetBkMode(HDC, int) returns the previous mode, 0 on failure; SetTextColor(HDC,
	// COLORREF) returns the previous color, CLR_INVALID on failure.
	if r, lastErr := call(procSetBkMode, t.buf.dc, transparentBk); r == 0 {
		return failed("set text background", lastErr)
	}
	// call reports a missing export as r == 0, a valid color here: look it up first.
	if err := procSetTextColor.Find(); err != nil {
		return failed("set text color", err)
	}
	if r, lastErr := call(procSetTextColor, t.buf.dc, 0x00FFFFFF); r == clrInvalid {
		return failed("set text color", lastErr)
	}
	clip := rect{0, 0, int32(m.w), int32(m.h)}
	y := (m.h - int(sz.cy)) / 2
	// ABI: ExtTextOutW(HDC, int x, int y, UINT options, const RECT*, LPCWSTR, UINT count,
	// const INT* dx) returns BOOL; ETO_CLIPPED keeps the glyphs inside clip. A negative y is
	// passed sign-extended and Windows reads its low 32 bits. clip and u are Go memory kept
	// alive across the call.
	r, lastErr := call(procExtTextOutW, t.buf.dc, 0, uintptr(y), etoClipped, uintptr(unsafe.Pointer(&clip)),
		uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)), 0)
	runtime.KeepAlive(&clip)
	runtime.KeepAlive(u)
	if r == 0 {
		return failed("draw text", lastErr)
	}
	if err := flush(); err != nil {
		return err
	}
	for y := range m.h {
		row := pix[y*stride:]
		out := m.cov[y*m.w : (y+1)*m.w]
		for x := range out {
			out[x] = row[x*4+1]
		}
	}
	return nil
}

// grow keeps a drawing DIB at least w×h, never shrinking it.
func (t *gdiText) grow(w, h int) error {
	if t.buf == nil {
		return errors.New("winhud: text renderer is closed")
	}
	if t.buf.w >= w && t.buf.h >= h {
		return nil
	}
	d, err := newDIB(max(w, t.buf.w), max(h, t.buf.h))
	if err != nil {
		return err
	}
	err = t.buf.close()
	t.buf = d
	return err
}

// close frees the DIB, then the fonts, once; the renderer fails every later call. The DC goes
// first, so no font is still selected into it when the fonts are deleted.
func (t *gdiText) close() error {
	var errs []error
	if t.buf != nil {
		errs = append(errs, t.buf.close())
		t.buf = nil
	}
	hs := append(t.stray, t.fonts[:]...)
	t.stray, t.fonts = nil, [fontCount]uintptr{}
	for _, h := range hs {
		if h == 0 {
			continue
		}
		if r, lastErr := call(procDeleteObject, h); r == 0 {
			errs = append(errs, failed("delete font", lastErr))
		}
	}
	return errors.Join(errs...)
}
