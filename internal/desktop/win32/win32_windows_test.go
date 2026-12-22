package win32

import (
	"context"
	"errors"
	"os"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestABISizes(t *testing.T) {
	// The compile-time asserts already pin these; this reports the values when one is edited.
	// ABI: documented sizes from windef.h, winuser.h (MONITORINFOEXW, CCHDEVICENAME 32),
	// wingdi.h (BITMAPINFO), dxgi.h, dxgi1_2.h and d3d11.h; ptr-dependent ones end in a handle
	// or pointer, aligned to its size.
	ptr := unsafe.Sizeof(uintptr(0))
	for name, c := range map[string][2]uintptr{
		"RECT":                     {unsafe.Sizeof(rect{}), 16},
		"POINT":                    {unsafe.Sizeof(point{}), 8},
		"MONITORINFOEXW":           {unsafe.Sizeof(monitorInfoEx{}), 104},
		"BITMAPINFO":               {unsafe.Sizeof(bitmapInfo{}), 44},
		"DXGI_OUTPUT_DESC":         {unsafe.Sizeof(dxgiOutputDesc{}), 88 + ptr},
		"DXGI_OUTDUPL_DESC":        {unsafe.Sizeof(dxgiOutduplDesc{}), 36},
		"D3D11_TEXTURE2D_DESC":     {unsafe.Sizeof(d3d11Texture2DDesc{}), 44},
		"D3D11_MAPPED_SUBRESOURCE": {unsafe.Sizeof(d3d11Mapped{}), 8 + ptr},
		"DXGI_OUTDUPL_FRAME_INFO":  {unsafe.Sizeof(dxgiFrameInfo{}), 48},
	} {
		if c[0] != c[1] {
			t.Errorf("%s is %d bytes, want %d", name, c[0], c[1])
		}
	}
	if off := unsafe.Offsetof(monitorInfoEx{}.device); off != 40 {
		t.Errorf("MONITORINFOEXW.szDevice at %d, want 40", off)
	}
	if off := unsafe.Offsetof(dxgiOutputDesc{}.monitor); off != 88 {
		t.Errorf("DXGI_OUTPUT_DESC.Monitor at %d, want 88", off)
	}
	if off := unsafe.Offsetof(dxgiFrameInfo{}.pointer); off != 28 {
		t.Errorf("DXGI_OUTDUPL_FRAME_INFO.PointerPosition at %d, want 28", off)
	}
}

func TestGUIDs(t *testing.T) {
	for want, g := range map[string]windows.GUID{
		"{770AAE78-F26F-4DBA-A829-253C83D1B387}": iidIDXGIFactory1,
		"{00CDDEA8-939B-4B83-A340-A685226666CC}": iidIDXGIOutput1,
		"{6F15AAF2-D208-4E89-9AB4-489535D34F9C}": iidID3D11Texture2D,
	} {
		if g.String() != want {
			t.Errorf("GUID %s, want %s", g.String(), want)
		}
	}
}

func TestCallMissingProcIsAnError(t *testing.T) {
	missing := user32.NewProc("FazaiNoSuchFunction")
	r, err := call(missing)
	if r != 0 || err == nil {
		t.Fatalf("call of a missing function = %d, %v; want 0 and an error", r, err)
	}
}

func TestCallLastError(t *testing.T) {
	// GetMonitorInfoW on a NULL monitor fails; call reports r = 0 and does not panic.
	mi := monitorInfoEx{size: uint32(unsafe.Sizeof(monitorInfoEx{}))}
	// ABI: GetMonitorInfoW(HMONITOR, LPMONITORINFO) may write the MONITORINFOEXW out parameter
	// whose cbSize is set; mi is Go memory that uintptrescapes keeps in place for the call, and
	// KeepAlive keeps it live until after it.
	r, _ := call(procGetMonitorInfoW, 0, uintptr(unsafe.Pointer(&mi)))
	runtime.KeepAlive(&mi)
	if r != 0 {
		t.Fatal("GetMonitorInfoW(NULL) succeeded")
	}
	if err := failed("x", nil); err == nil || err.Error() != "x" {
		t.Errorf("failed without detail = %v", err)
	}
	if err := failed("x", windows.ERROR_ACCESS_DENIED); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Errorf("failed lost the last error: %v", err)
	}
}

func TestEnableDPIAwarenessTwice(t *testing.T) {
	// The second call finds the mode set by the first and accepts it. Neither touches the screen.
	if err := EnableDPIAwareness(); err != nil {
		t.Fatalf("first call: %v", err)
	}
	if err := EnableDPIAwareness(); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if aw, err := currentDPIAwareness(); err != nil || aw != dpiAwarenessPerMonitorAware {
		t.Fatalf("awareness %d, %v; want per-monitor", aw, err)
	}
}

func TestCaptureRectRejectsBadAreas(t *testing.T) {
	for _, r := range [][4]int32{{0, 0, 0, 1}, {0, 0, 1, -1}, {0, 0, maxCaptureSide + 1, 1}} {
		if _, err := captureRect(r[0], r[1], r[2], r[3]); err == nil {
			t.Errorf("captureRect%v accepted", r)
		}
	}
}

// TestLiveCapture reads the real desktop: monitors and one capture per monitor, through GDI and
// through Desktop Duplication, held in memory only. It sends no input. Run it only on a
// disposable Windows machine: opt in with FAZAI_LIVE_WIN32=1.
func TestLiveCapture(t *testing.T) {
	if os.Getenv("FAZAI_LIVE_WIN32") != "1" {
		t.Skip("set FAZAI_LIVE_WIN32=1 on a disposable Windows machine")
	}
	if err := EnableDPIAwareness(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var s Screen
	defer s.Close()
	outs, err := s.Outputs(ctx)
	if err != nil || len(outs) == 0 {
		t.Fatalf("outputs %v, %v", outs, err)
	}
	for _, o := range outs {
		t.Logf("output %s %+v focused=%v", o.Name, o.Logical, o.Focused)
		c, err := s.Capture(ctx, o.Name)
		if err != nil {
			t.Fatalf("%s: %v", o.Name, err)
		}
		b := c.Image.Bounds()
		if float64(b.Dx()) != o.Logical.W || float64(b.Dy()) != o.Logical.H {
			t.Fatalf("%s: capture %v for %+v", o.Name, b, o.Logical)
		}
		// Say which path produced the capture: a failure recorded by the capturer means this one
		// came from the GDI fallback and duplication was not exercised.
		s.dx.mu.Lock()
		dxErr, held := s.dx.lastError, s.dx.dups[o.Name] != nil
		s.dx.mu.Unlock()
		switch {
		case dxErr != nil:
			t.Logf("%s: captured with the GDI fallback; desktop duplication failed: %v", o.Name, dxErr)
		case held:
			t.Logf("%s: captured with desktop duplication", o.Name)
		default:
			t.Logf("%s: capture path unknown (no duplication held, no failure recorded)", o.Name)
		}
		x, y, w, h, err := pixelRect(o.Logical)
		if err != nil {
			t.Fatal(err)
		}
		gdi, err := captureRect(x, y, w, h)
		if err != nil {
			t.Fatalf("%s: GDI: %v", o.Name, err)
		}
		if gdi.Bounds() != b {
			t.Fatalf("%s: direct GDI %v, Screen.Capture %v", o.Name, gdi.Bounds(), b)
		}
		if remote, _ := call(procGetSystemMetrics, 0x1000); remote != 0 { // SM_REMOTESESSION
			t.Logf("%s: remote session, duplication may have fallen back to GDI", o.Name)
		}
	}
}

// The class is what marks fazai's settings window. The window made here is never shown.
func TestNativeInfoMarksTheSettingsClass(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	def := user32.NewProc("DefWindowProcW")
	if err := def.Find(); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(SettingsWindowClass)
	if err != nil {
		t.Fatal(err)
	}
	wc := struct {
		size, style                        uint32
		proc                               uintptr
		clsExtra, wndExtra                 int32
		instance, icon, cursor, background uintptr
		menu, class                        *uint16
		iconSm                             uintptr
	}{proc: def.Addr(), class: name}
	wc.size = uint32(unsafe.Sizeof(wc))
	if atom, err := call(user32.NewProc("RegisterClassExW"), uintptr(unsafe.Pointer(&wc))); atom == 0 {
		t.Fatal(err)
	}
	hwnd, err := call(user32.NewProc("CreateWindowExW"), 0, uintptr(unsafe.Pointer(name)), 0, 0,
		0, 0, 0, 0, 0, 0, 0, 0)
	runtime.KeepAlive(name)
	if hwnd == 0 {
		t.Fatal(err)
	}
	defer call(user32.NewProc("DestroyWindow"), hwnd)
	in, ierr := nativeWindows{}.info(hwnd)
	if ierr != nil || !in.own {
		t.Fatalf("info = %+v, %v: want it marked as fazai's", in, ierr)
	}
}
