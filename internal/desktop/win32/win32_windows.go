package win32

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Shared Win32 declarations for every file of this package. Each backend declares the procs only
// it uses next to its code; the ones here are used by more than one.
var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")

	procGetForegroundWindow = user32.NewProc("GetForegroundWindow")
	procMonitorFromWindow   = user32.NewProc("MonitorFromWindow")
	procGetSystemMetrics    = user32.NewProc("GetSystemMetrics")

	procSetProcessDpiAwarenessContext       = user32.NewProc("SetProcessDpiAwarenessContext")
	procGetThreadDpiAwarenessContext        = user32.NewProc("GetThreadDpiAwarenessContext")
	procGetAwarenessFromDpiAwarenessContext = user32.NewProc("GetAwarenessFromDpiAwarenessContext")
)

// rect is RECT: four LONGs, 16 bytes on every architecture.
type rect struct{ Left, Top, Right, Bottom int32 }

// point is POINT: two LONGs, 8 bytes on every architecture.
type point struct{ X, Y int32 }

// The build fails if rect or point drift from the documented sizes.
var (
	_ [unsafe.Sizeof(rect{}) - 16]struct{}
	_ [16 - unsafe.Sizeof(rect{})]struct{}
	_ [unsafe.Sizeof(point{}) - 8]struct{}
	_ [8 - unsafe.Sizeof(point{})]struct{}
)

// call calls a system DLL function and returns its raw result and the thread's last error.
//
// It never panics: a missing DLL or function (older Windows) is returned as lastErr with r = 0,
// where LazyProc.Call would panic. Success is judged by r as the function's documentation says
// (a non-zero handle, TRUE, …), never by lastErr: Windows sets the last error only on some
// failures and leaves stale values on success, so lastErr is detail for an error message once r
// already reported a failure. It is nil when the last error is zero.
//
// Like LazyProc.Call it is uintptrescapes: a Go pointer converted to uintptr in the call
// expression (an out parameter) stays alive and in place until call returns.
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
	if lastErr == nil {
		return errors.New(what)
	}
	return fmt.Errorf("%s: %w", what, lastErr)
}

const (
	// dpiAwarenessContextPerMonitorAwareV2 is DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2, the
	// pseudo-handle (DPI_AWARENESS_CONTEXT)-4.
	dpiAwarenessContextPerMonitorAwareV2 = ^uintptr(3)
)

// EnableDPIAwareness makes Windows report and accept physical pixels on every monitor. Call it
// once at startup, before any window exists. When the mode was already set (an earlier call, the
// manifest), Windows refuses with ERROR_ACCESS_DENIED: that is accepted only if the mode in force
// is per-monitor aware, since any other mode would put capture and input in scaled coordinates.
func EnableDPIAwareness() error {
	r, lastErr := call(procSetProcessDpiAwarenessContext, dpiAwarenessContextPerMonitorAwareV2)
	if procSetProcessDpiAwarenessContext.Find() != nil {
		return fmt.Errorf("win32: per-monitor DPI awareness needs Windows 10 version 1703 or later: %w", lastErr)
	}
	if r != 0 {
		return nil
	}
	if !errors.Is(lastErr, windows.ERROR_ACCESS_DENIED) {
		return dpiAwarenessResult(false, lastErr, 0, nil)
	}
	awareness, qerr := currentDPIAwareness()
	return dpiAwarenessResult(true, lastErr, awareness, qerr)
}

// currentDPIAwareness returns the DPI_AWARENESS of the calling thread, which follows the process
// mode unless the thread changed it.
func currentDPIAwareness() (int, error) {
	ctx, lastErr := call(procGetThreadDpiAwarenessContext)
	if ctx == 0 {
		return 0, failed("win32: read DPI awareness", lastErr)
	}
	// ABI: GetAwarenessFromDpiAwarenessContext(DPI_AWARENESS_CONTEXT) returns the DPI_AWARENESS
	// enum (an int, -1 when invalid) in the low 32 bits.
	aw, lastErr := call(procGetAwarenessFromDpiAwarenessContext, ctx)
	if procGetAwarenessFromDpiAwarenessContext.Find() != nil {
		return 0, failed("win32: read DPI awareness", lastErr)
	}
	return int(int32(uint32(aw))), nil
}
