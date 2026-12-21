//go:build windows

package winhud

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The calls the overlay's guards need: display affinity, to keep fazai out of captures, and
// DwmFlush, to wait until a change is on screen.
var (
	dwmapi = windows.NewLazySystemDLL("dwmapi.dll")

	procSetWindowDisplayAffinity = user32.NewProc("SetWindowDisplayAffinity")
	procGetWindowDisplayAffinity = user32.NewProc("GetWindowDisplayAffinity")
	procDwmFlush                 = dwmapi.NewProc("DwmFlush")
)

// wdaExcludeFromCapture is WDA_EXCLUDEFROMCAPTURE (Windows 10 2004 and later): the window is
// left out of every capture yet stays on screen.
const wdaExcludeFromCapture = 0x00000011

// win32OverlayPlatform is overlayPlatform on Windows.
type win32OverlayPlatform struct{}

var _ overlayPlatform = win32OverlayPlatform{}

// exclude sets hwnd's display affinity to WDA_EXCLUDEFROMCAPTURE and reads it back: an older
// Windows accepts the call but can store another value, and only the readback proves the window
// is out of captures.
func (win32OverlayPlatform) exclude(hwnd uintptr) error {
	if hwnd == 0 {
		return errors.New("winhud: exclude a window from capture: no window")
	}
	// ABI: SetWindowDisplayAffinity(HWND, DWORD) returns BOOL.
	if r, lastErr := call(procSetWindowDisplayAffinity, hwnd, wdaExcludeFromCapture); r == 0 {
		return failed("exclude a window from capture", lastErr)
	}
	var got uint32
	// ABI: GetWindowDisplayAffinity(HWND, DWORD*) returns BOOL and stores the affinity in the
	// DWORD, Go memory kept alive across the call.
	r, lastErr := call(procGetWindowDisplayAffinity, hwnd, uintptr(unsafe.Pointer(&got)))
	runtime.KeepAlive(&got)
	if r == 0 {
		return failed("read a window's capture exclusion", lastErr)
	}
	if got != wdaExcludeFromCapture {
		return fmt.Errorf("winhud: window capture affinity is 0x%x, not excluded", got)
	}
	return nil
}

// flush waits for the compositor to present the frame with every change made so far.
func (win32OverlayPlatform) flush() error {
	// call reports a missing export as r == 0, which is S_OK here: look it up first.
	if err := procDwmFlush.Find(); err != nil {
		return failed("flush the compositor", err)
	}
	// ABI: DwmFlush(void) returns an HRESULT, S_OK (0) on success.
	if r, _ := call(procDwmFlush); r != 0 {
		return fmt.Errorf("winhud: flush the compositor: HRESULT 0x%08x", uint32(r))
	}
	return nil
}
