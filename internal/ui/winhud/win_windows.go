//go:build windows

package winhud

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The Win32 calls the HUD's pixels need. x/sys/windows has no GDI or layered-window wrappers,
// so these are lazy procs called through call, which checks the export exists first.
var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")
	shcore = windows.NewLazySystemDLL("shcore.dll")

	procUpdateLayeredWindow = user32.NewProc("UpdateLayeredWindow")
	procMonitorFromRect     = user32.NewProc("MonitorFromRect")
	procMonitorFromWindow   = user32.NewProc("MonitorFromWindow")
	procGetMonitorInfoW     = user32.NewProc("GetMonitorInfoW")

	procCreateCompatibleDC    = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC              = gdi32.NewProc("DeleteDC")
	procCreateDIBSection      = gdi32.NewProc("CreateDIBSection")
	procSelectObject          = gdi32.NewProc("SelectObject")
	procDeleteObject          = gdi32.NewProc("DeleteObject")
	procCreateFontW           = gdi32.NewProc("CreateFontW")
	procGetTextFaceW          = gdi32.NewProc("GetTextFaceW")
	procGetTextExtentPoint32W = gdi32.NewProc("GetTextExtentPoint32W")
	procExtTextOutW           = gdi32.NewProc("ExtTextOutW")
	procSetTextColor          = gdi32.NewProc("SetTextColor")
	procSetBkMode             = gdi32.NewProc("SetBkMode")
	procGdiFlush              = gdi32.NewProc("GdiFlush")

	procGetDpiForMonitor = shcore.NewProc("GetDpiForMonitor")
)

const (
	dibRGBColors       = 0
	biRGB              = 0
	hgdiError          = ^uintptr(0) // HGDI_ERROR, (HGDIOBJ)-1
	clrInvalid         = 0xFFFFFFFF  // CLR_INVALID
	transparentBk      = 1
	etoClipped         = 0x0004
	defaultCharset     = 1
	outTTPrecis        = 4
	clipDefaultPrecis  = 0
	antialiasedQuality = 4 // grayscale: equal channels, read back as coverage
	ffDontCare         = 0
	lfFaceSize         = 32 // LF_FACESIZE, the face name buffer including its NUL
	ulwAlpha           = 0x00000002
	acSrcOver          = 0x00
	acSrcAlpha         = 0x01
	monitorNearest     = 2
	mdtEffectiveDPI    = 0
)

// rect is RECT: four LONGs.
type rect struct{ left, top, right, bottom int32 }

// point is POINT and size is SIZE: two LONGs each.
type point struct{ x, y int32 }
type size struct{ cx, cy int32 }

// monitorInfo is MONITORINFO: cbSize, rcMonitor, rcWork, dwFlags.
type monitorInfo struct {
	size  uint32
	area  rect
	work  rect
	flags uint32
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

// blendFunction is BLENDFUNCTION: four bytes.
type blendFunction struct{ op, flags, alpha, format uint8 }

// The documented sizes, the same on every architecture; native tests assert them as well.
const (
	rectSize        = 16
	pointSize       = 8
	monitorInfoSize = 40
	bitmapInfoSize  = 44
	blendSize       = 4
)

// The build fails if a structure drifts from its documented size.
var (
	_ [unsafe.Sizeof(rect{}) - rectSize]struct{}
	_ [rectSize - unsafe.Sizeof(rect{})]struct{}
	_ [unsafe.Sizeof(point{}) - pointSize]struct{}
	_ [pointSize - unsafe.Sizeof(point{})]struct{}
	_ [unsafe.Sizeof(size{}) - pointSize]struct{}
	_ [pointSize - unsafe.Sizeof(size{})]struct{}
	_ [unsafe.Sizeof(monitorInfo{}) - monitorInfoSize]struct{}
	_ [monitorInfoSize - unsafe.Sizeof(monitorInfo{})]struct{}
	_ [unsafe.Sizeof(bitmapInfo{}) - bitmapInfoSize]struct{}
	_ [bitmapInfoSize - unsafe.Sizeof(bitmapInfo{})]struct{}
	_ [unsafe.Sizeof(blendFunction{}) - blendSize]struct{}
	_ [blendSize - unsafe.Sizeof(blendFunction{})]struct{}
)

// call runs a Win32 export, failing cleanly when it is missing (r = 0 and the lookup error).
// lastErr is GetLastError as Windows left it; only meaningful when the return value says the
// call failed.
//
// Like LazyProc.Call it is uintptrescapes: a Go pointer converted to uintptr in the call
// expression stays alive and in place until call returns, even if the stack moves. Callers
// keep their runtime.KeepAlive as well.
//
//go:uintptrescapes
func call(p *windows.LazyProc, args ...uintptr) (r uintptr, lastErr error) {
	if err := p.Find(); err != nil {
		return 0, err
	}
	r, _, e := syscall.SyscallN(p.Addr(), args...)
	if e != 0 {
		return r, e
	}
	return r, nil
}

// failed wraps a Win32 failure with what, naming the last error when Windows gave one.
func failed(what string, lastErr error) error {
	if lastErr != nil {
		return fmt.Errorf("winhud: %s: %w", what, lastErr)
	}
	return fmt.Errorf("winhud: %s failed", what)
}

// int32Of narrows a device coordinate for a LONG argument, refusing what would not fit.
func int32Of(v int) (int32, error) {
	if v < -1<<31 || v > 1<<31-1 {
		return 0, fmt.Errorf("winhud: coordinate %d out of range", v)
	}
	return int32(v), nil
}

// flush completes GDI's batched drawing, so the CPU may read or write a DIB section's memory.
// GdiFlush returns FALSE when a batched call failed; then the pixels cannot be trusted.
func flush() error {
	if r, lastErr := call(procGdiFlush); r == 0 {
		return failed("flush GDI drawing", lastErr)
	}
	return nil
}
