package win32

import (
	"context"
	"errors"
	"fmt"
	"image"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

var (
	procEnumDisplayMonitors = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW     = user32.NewProc("GetMonitorInfoW")
	procGetDC               = user32.NewProc("GetDC")
	procReleaseDC           = user32.NewProc("ReleaseDC")

	procCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC           = gdi32.NewProc("DeleteDC")
	procCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	procSelectObject       = gdi32.NewProc("SelectObject")
	procDeleteObject       = gdi32.NewProc("DeleteObject")
	procBitBlt             = gdi32.NewProc("BitBlt")
	procGdiFlush           = gdi32.NewProc("GdiFlush")
)

const (
	monitorinfofPrimary   = 1
	monitorDefaultToNull  = 0
	srcCopy               = 0x00CC0020
	captureBlt            = 0x40000000
	dibRGBColors          = 0
	biRGB                 = 0
	hgdiError             = ^uintptr(0) // HGDI_ERROR, (HGDIOBJ)-1
	monitorDeviceNameSize = 32          // CCHDEVICENAME
)

// monitorInfoEx is MONITORINFOEXW: cbSize, rcMonitor, rcWork, dwFlags, szDevice[CCHDEVICENAME].
type monitorInfoEx struct {
	size    uint32
	monitor rect
	work    rect
	flags   uint32
	device  [monitorDeviceNameSize]uint16
}

// bitmapInfo is BITMAPINFO with its one-entry color table, unused for 32-bit BI_RGB but part of
// the structure CreateDIBSection reads.
type bitmapInfo struct {
	size          uint32
	width, height int32
	planes, bits  uint16
	compression   uint32
	sizeImage     uint32
	xppm, yppm    int32
	clrUsed       uint32
	clrImportant  uint32
	colors        [1]uint32
}

// The build fails if the GDI structures drift from their documented sizes: MONITORINFOEXW is 104
// bytes and BITMAPINFO 44 (a 40-byte header and one RGBQUAD) on every architecture.
var (
	_ [unsafe.Sizeof(monitorInfoEx{}) - 104]struct{}
	_ [104 - unsafe.Sizeof(monitorInfoEx{})]struct{}
	_ [unsafe.Sizeof(bitmapInfo{}) - 44]struct{}
	_ [44 - unsafe.Sizeof(bitmapInfo{})]struct{}
)

// Screen lists monitors and captures them. Capture uses DXGI Desktop Duplication and falls back
// to a GDI blit when duplication is unavailable (a remote session, no GPU access, a secure
// desktop). The zero value is ready to use and safe for concurrent use.
type Screen struct {
	// GDIOnly skips DXGI and always blits through the screen DC.
	GDIOnly bool

	dx dxgiCapturer
}

var _ desktop.Screen = (*Screen)(nil)

// Close releases the DXGI duplications. The Screen stays usable and reopens them on demand.
func (s *Screen) Close() error {
	s.dx.close()
	return nil
}

// enumMu serializes monitor enumeration: the callback adds to enumFound instead of receiving a
// Go pointer through EnumDisplayMonitors' LPARAM.
var (
	enumMu    sync.Mutex
	enumFound monitorCollector
)

// enumMonitorsCallback is a MONITORENUMPROC. It runs synchronously on the enumerating thread,
// under enumMu. Arguments arrive as plain words: the HDC and RECT* are unused and never
// dereferenced. Returning FALSE stops the enumeration.
var enumMonitorsCallback = windows.NewCallback(func(hmon, _, _, _ uintptr) uintptr {
	if enumFound.add(hmon) {
		return 1
	}
	return 0
})

func monitorHandles() ([]uintptr, error) {
	enumMu.Lock()
	defer enumMu.Unlock()
	enumFound = monitorCollector{handles: enumFound.handles[:0]}
	// ABI: EnumDisplayMonitors(HDC, LPCRECT, MONITORENUMPROC, LPARAM) returns BOOL; a NULL HDC and
	// clip rectangle enumerate every monitor on the virtual desktop.
	r, lastErr := call(procEnumDisplayMonitors, 0, 0, enumMonitorsCallback, 0)
	if enumFound.overflow {
		return enumFound.result()
	}
	if r == 0 {
		return nil, failed("win32: list monitors", lastErr)
	}
	return enumFound.result()
}

// monitors lists the monitors in layout order, with the one holding the foreground window
// focused (the primary monitor when that is unknown).
func monitors() ([]monitor, error) {
	handles, err := monitorHandles()
	if err != nil {
		return nil, err
	}
	var ms []monitor
	for _, h := range handles {
		mi := monitorInfoEx{size: uint32(unsafe.Sizeof(monitorInfoEx{}))}
		// ABI: GetMonitorInfoW(HMONITOR, LPMONITORINFO) fills the MONITORINFOEXW whose cbSize is
		// set; mi is Go memory kept alive for the call.
		if r, _ := call(procGetMonitorInfoW, h, uintptr(unsafe.Pointer(&mi))); r == 0 {
			continue // the monitor went away during the enumeration
		}
		r, err := outputRect(mi.monitor.Left, mi.monitor.Top, mi.monitor.Right, mi.monitor.Bottom)
		if err != nil {
			continue // not a usable display surface
		}
		name := windows.UTF16ToString(mi.device[:])
		ms = append(ms, monitor{handle: h, primary: mi.flags&monitorinfofPrimary != 0, out: desktop.Output{
			Name: name, Label: name, Logical: r, Scale: 1,
		}})
	}
	if len(ms) == 0 {
		return nil, errors.New("win32: no monitors")
	}
	sortMonitors(ms)
	var fg uintptr
	if w, _ := call(procGetForegroundWindow); w != 0 {
		// ABI: MonitorFromWindow(HWND, DWORD) returns an HMONITOR, NULL with MONITOR_DEFAULTTONULL
		// when the window is on no monitor.
		fg, _ = call(procMonitorFromWindow, w, monitorDefaultToNull)
	}
	markFocused(ms, fg)
	return ms, nil
}

// Outputs lists the monitors in layout order.
func (s *Screen) Outputs(ctx context.Context) ([]desktop.Output, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ms, err := monitors()
	if err != nil {
		return nil, err
	}
	out := make([]desktop.Output, len(ms))
	for i, m := range ms {
		out[i] = m.out
	}
	return out, nil
}

// FocusedOutput returns the monitor holding the foreground window.
func (s *Screen) FocusedOutput(ctx context.Context) (string, error) {
	outs, err := s.Outputs(ctx)
	if err != nil {
		return "", err
	}
	for _, o := range outs {
		if o.Focused {
			return o.Name, nil
		}
	}
	return "", nil
}

// Capture copies one monitor's pixels. fazai's own HUD windows are excluded from capture by the
// window manager (WDA_EXCLUDEFROMCAPTURE) and are hidden through Overlay.HideForCapture where that
// is unavailable.
func (s *Screen) Capture(ctx context.Context, output string) (desktop.Capture, error) {
	outs, err := s.Outputs(ctx)
	if err != nil {
		return desktop.Capture{}, err
	}
	if !s.GDIOnly {
		s.dx.prune(outs)
	}
	o, err := pickOutput(outs, output)
	if err != nil {
		return desktop.Capture{}, err
	}
	img, err := captureOutput(ctx, o, s.GDIOnly, &s.dx, captureRect)
	if err != nil {
		return desktop.Capture{}, err
	}
	return desktop.Capture{Output: o, Image: img}, nil
}

// captureRect copies a rectangle of the virtual desktop, in physical pixels, with BitBlt.
func captureRect(x, y, w, h int32) (*image.RGBA, error) {
	if _, _, _, _, err := pixelRect(desktop.Rect{X: float64(x), Y: float64(y), W: float64(w), H: float64(h)}); err != nil {
		return nil, err
	}
	// A window DC belongs to the thread that got it: GetDC and ReleaseDC must run on one thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// ABI: GetDC(HWND) with NULL returns the DC of the whole virtual screen, released with
	// ReleaseDC(NULL, hdc) on the same thread.
	screen, lastErr := call(procGetDC, 0)
	if screen == 0 {
		return nil, failed("win32: no screen device context (is the session locked?)", lastErr)
	}
	defer call(procReleaseDC, 0, screen)
	mem, lastErr := call(procCreateCompatibleDC, screen)
	if mem == 0 {
		return nil, failed("win32: create memory device context", lastErr)
	}
	defer call(procDeleteDC, mem)

	bi := bitmapInfo{size: 40, width: w, height: -h, planes: 1, bits: 32, compression: biRGB}
	// bits receives the DIB section's pixel address. It is driver-owned memory, valid until the
	// bitmap is deleted, which happens after the copy below.
	var bits unsafe.Pointer
	// ABI: CreateDIBSection(HDC, const BITMAPINFO*, UINT usage, void** bits, HANDLE section,
	// DWORD offset) returns an HBITMAP; bi and bits are Go memory kept alive for the call. A
	// negative height makes the rows top-down; 32-bit rows need no padding (stride w*4).
	bmp, lastErr := call(procCreateDIBSection, mem, uintptr(unsafe.Pointer(&bi)), dibRGBColors, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 || bits == nil {
		if bmp != 0 {
			call(procDeleteObject, bmp)
		}
		return nil, failed("win32: create capture bitmap", lastErr)
	}
	defer call(procDeleteObject, bmp)
	old, lastErr := call(procSelectObject, mem, bmp)
	if old == 0 || old == hgdiError {
		return nil, failed("win32: select capture bitmap", lastErr)
	}
	// Runs before DeleteObject (defers unwind in reverse): a bitmap still selected into a DC
	// cannot be deleted.
	defer call(procSelectObject, mem, old)

	// ABI: BitBlt(HDC dst, int x, int y, int cx, int cy, HDC src, int x1, int y1, DWORD rop)
	// returns BOOL. The ints are passed as sign-extended words; Windows reads their low 32 bits,
	// so negative monitor origins arrive intact.
	if r, lastErr := call(procBitBlt, mem, 0, 0, uintptr(w), uintptr(h), screen, uintptr(x), uintptr(y), srcCopy|captureBlt); r == 0 {
		return nil, failed("win32: copy the screen", lastErr)
	}
	// GDI may batch drawing; the DIB's memory is only complete after a flush. GdiFlush returns
	// FALSE when a batched call failed, and then the pixels cannot be trusted.
	if r, lastErr := call(procGdiFlush); r == 0 {
		return nil, failed("win32: flush the screen copy", lastErr)
	}

	n, err := frameLen(int(w), int(h), int(w)*4)
	if err != nil {
		return nil, err
	}
	// ABI: the DIB section holds h top-down rows of w 32-bit pixels, n bytes, valid until
	// DeleteObject runs after this function returns; the slice does not outlive the copy.
	src := unsafe.Slice((*byte)(bits), n)
	img, err := newFrame(src, int(w), int(h), int(w)*4, dxgiRotationIdentity)
	if err != nil {
		return nil, fmt.Errorf("win32: read capture bitmap: %w", err)
	}
	return img, nil
}
