//go:build windows

package winhud

import (
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// monitor is one display in device pixels of the virtual desktop (signed: monitors left of or
// above the primary have negative origins), with its effective DPI.
type monitor struct {
	area, work pxRect
	sc         scale
}

// monitorNear is the monitor showing most of r, or the nearest one. Passing a RECT pointer
// keeps the call the same on 32- and 64-bit Windows (MonitorFromPoint takes POINT by value).
func monitorNear(r pxRect) (monitor, error) {
	for _, v := range []int{r.x0, r.y0, r.x1, r.y1} {
		if _, err := int32Of(v); err != nil {
			return monitor{}, err
		}
	}
	rc := rect{int32(r.x0), int32(r.y0), int32(r.x1), int32(r.y1)}
	// ABI: MonitorFromRect(const RECT*, DWORD flags) returns an HMONITOR; with
	// MONITOR_DEFAULTTONEAREST it is NULL only when there is no display. rc is Go memory kept
	// alive for the call.
	hm, lastErr := call(procMonitorFromRect, uintptr(unsafe.Pointer(&rc)), monitorNearest)
	runtime.KeepAlive(&rc)
	if hm == 0 {
		return monitor{}, failed("find the monitor", lastErr)
	}
	return monitorInfoOf(hm)
}

// monitorOf is the monitor showing most of window hwnd, or the nearest one.
func monitorOf(hwnd windows.HWND) (monitor, error) {
	// ABI: MonitorFromWindow(HWND, DWORD flags) returns an HMONITOR, NULL only when there is
	// no display.
	hm, lastErr := call(procMonitorFromWindow, uintptr(hwnd), monitorNearest)
	if hm == 0 {
		return monitor{}, failed("find the window's monitor", lastErr)
	}
	return monitorInfoOf(hm)
}

func monitorInfoOf(hm uintptr) (monitor, error) {
	mi := monitorInfo{size: monitorInfoSize}
	// ABI: GetMonitorInfoW(HMONITOR, MONITORINFO*) returns BOOL and reads cbSize first; mi is
	// Go memory kept alive for the call.
	r, lastErr := call(procGetMonitorInfoW, hm, uintptr(unsafe.Pointer(&mi)))
	runtime.KeepAlive(&mi)
	if r == 0 {
		return monitor{}, failed("read monitor information", lastErr)
	}
	// call reports a missing export as r == 0, which is S_OK here: look it up first.
	if err := procGetDpiForMonitor.Find(); err != nil {
		return monitor{}, failed("read monitor DPI", err)
	}
	var dx, dy uint32
	// ABI: GetDpiForMonitor(HMONITOR, MONITOR_DPI_TYPE, UINT* x, UINT* y) returns an HRESULT,
	// S_OK (0) on success. dx and dy are Go memory kept alive for the call. The process must
	// be per-monitor DPI aware for the effective DPI to be the monitor's own.
	hr, _ := call(procGetDpiForMonitor, hm, mdtEffectiveDPI, uintptr(unsafe.Pointer(&dx)), uintptr(unsafe.Pointer(&dy)))
	runtime.KeepAlive(&dx)
	runtime.KeepAlive(&dy)
	if hr != 0 {
		return monitor{}, fmt.Errorf("winhud: read monitor DPI: HRESULT %#08x", uint32(hr))
	}
	sc, err := newScale(int(dx))
	if err != nil {
		return monitor{}, err
	}
	return monitor{area: pxRectOf(mi.area), work: pxRectOf(mi.work), sc: sc}, nil
}

func pxRectOf(r rect) pxRect {
	return pxRect{int(r.left), int(r.top), int(r.right), int(r.bottom)}
}
