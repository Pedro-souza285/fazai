//go:build windows

package winhud

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procRegisterClassExW = user32.NewProc("RegisterClassExW")
	procCreateWindowExW  = user32.NewProc("CreateWindowExW")
	procDestroyWindow    = user32.NewProc("DestroyWindow")
	procDefWindowProcW   = user32.NewProc("DefWindowProcW")
	procShowWindow       = user32.NewProc("ShowWindow")
	procSetWindowPos     = user32.NewProc("SetWindowPos")
	procGetWindowLongW   = user32.NewProc("GetWindowLongW")
	procSetWindowLongW   = user32.NewProc("SetWindowLongW")
	procTrackMouseEvent  = user32.NewProc("TrackMouseEvent")
	procLoadCursorW      = user32.NewProc("LoadCursorW")
)

const (
	wsPopup         = 0x80000000
	wsExTopmost     = 0x00000008
	wsExTransparent = 0x00000020
	wsExToolWindow  = 0x00000080
	wsExLayered     = 0x00080000
	wsExNoActivate  = 0x08000000
	gwlExStyle      = -20

	swHide           = 0
	swShowNoActivate = 4

	swpNoSize        = 0x0001
	swpNoMove        = 0x0002
	swpNoZOrder      = 0x0004
	swpNoActivate    = 0x0010
	swpFrameChanged  = 0x0020
	swpNoOwnerZOrder = 0x0200
	hwndTopmost      = ^uintptr(0) // (HWND)-1
	idcArrow         = 32512
	errClassExists   = windows.Errno(1410) // ERROR_CLASS_ALREADY_EXISTS
	tmeLeave         = 0x00000002
	maNoActivate     = 3
	htTransparent    = ^uintptr(0) // HTTRANSPARENT, -1
	htClient         = 1
	spiSetWorkArea   = 0x002F
	wmClose          = 0x0010
	wmSettingChange  = 0x001A
	wmMouseActivate  = 0x0021
	wmDisplayChange  = 0x007E
	wmNCDestroy      = 0x0082
	wmNCHitTest      = 0x0084
	wmMouseMove      = 0x0200
	wmLButtonDown    = 0x0201
	wmLButtonUp      = 0x0202
	wmMouseLeave     = 0x02A3
	wmDPIChanged     = 0x02E0
	hudClassName     = "fazai.hud"
	hudWindowTitle   = "fazai"
)

// gwlExStyle as the int argument: a variable, so the negative index sign-extends at run time.
var gwlExStyleArg = int32(gwlExStyle)

// wndClassEx is WNDCLASSEXW.
type wndClassEx struct {
	size       uint32
	style      uint32
	wndProc    uintptr
	clsExtra   int32
	wndExtra   int32
	instance   uintptr
	icon       uintptr
	cursor     uintptr
	background uintptr
	menuName   *uint16
	className  *uint16
	iconSm     uintptr
}

// trackMouseEvent is TRACKMOUSEEVENT.
type trackMouseEvent struct {
	size      uint32
	flags     uint32
	hwndTrack uintptr
	hoverTime uint32
}

// The one window class and procedure every HUD window shares, registered once per process.
var (
	classOnce sync.Once
	classErr  error
	className *uint16
	instance  uintptr
)

// The live windows by handle, for the shared procedure. A window is added after
// CreateWindowExW returns and removed on WM_NCDESTROY; messages before or after reach
// DefWindowProcW.
var (
	windowsMu sync.Mutex
	byHandle  = map[uintptr]*hudWindow{}
)

func registerClass() error {
	classOnce.Do(func() {
		var h windows.Handle
		if err := windows.GetModuleHandleEx(0, nil, &h); err != nil {
			classErr = fmt.Errorf("winhud: find the module: %w", err)
			return
		}
		name, err := windows.UTF16PtrFromString(hudClassName)
		if err != nil {
			classErr = err
			return
		}
		// ABI: LoadCursorW(HINSTANCE NULL, IDC_ARROW) returns the shared arrow cursor; a NULL
		// cursor only leaves the pointer shape to the window under it before.
		cursor, _ := call(procLoadCursorW, 0, idcArrow)
		wc := wndClassEx{
			wndProc:   windows.NewCallback(wndProc),
			instance:  uintptr(h),
			cursor:    cursor,
			className: name,
		}
		wc.size = uint32(unsafe.Sizeof(wc))
		// ABI: RegisterClassExW(const WNDCLASSEXW*) returns an ATOM, 0 on failure; Windows
		// copies the class name. wc is Go memory kept alive across the call.
		atom, lastErr := call(procRegisterClassExW, uintptr(unsafe.Pointer(&wc)))
		runtime.KeepAlive(&wc)
		runtime.KeepAlive(name)
		if atom == 0 {
			// This is the process's only registration, so an existing class of this name is
			// someone else's, with a procedure that is not ours: refuse it.
			if errors.Is(lastErr, errClassExists) {
				classErr = fmt.Errorf("winhud: another %q window class exists in this process", hudClassName)
				return
			}
			classErr = failed("register the HUD window class", lastErr)
			return
		}
		className, instance = name, uintptr(h)
	})
	return classErr
}

// hudWindow is one hidden, never-activating, topmost layered window. It is a thin, checked
// wrapper: the overlay decides visibility and pass-through, the loop decides content. A
// passive window always lets input through (WS_EX_TRANSPARENT on a layered window, which the
// system skips in hit testing for every process); an interactive one takes clicks on its
// pixels unless pass-through is on.
type hudWindow struct {
	hwnd     windows.HWND
	role     surfaceRole
	in       pointerSink
	changed  func() // monitors, DPI or the work area changed
	surf     layered
	through  bool
	tracking bool
}

var _ surfaceOps = (*hudWindow)(nil)

// newHUDWindow makes a hidden window on the calling (UI) thread.
func newHUDWindow(role surfaceRole, in pointerSink, changed func()) (*hudWindow, error) {
	if err := registerClass(); err != nil {
		return nil, err
	}
	title, err := windows.UTF16PtrFromString(hudWindowTitle)
	if err != nil {
		return nil, err
	}
	ex := uintptr(wsExLayered | wsExTopmost | wsExToolWindow | wsExNoActivate)
	if role == rolePassive {
		ex |= wsExTransparent
	}
	// ABI: CreateWindowExW(DWORD ex, LPCWSTR class, LPCWSTR title, DWORD style, int x, int y,
	// int w, int h, HWND parent, HMENU, HINSTANCE, LPVOID) returns the HWND, NULL on failure.
	// The window starts hidden and empty; UpdateLayeredWindow sizes it.
	hwnd, lastErr := call(procCreateWindowExW, ex, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(title)),
		wsPopup, 0, 0, 0, 0, 0, 0, instance, 0)
	runtime.KeepAlive(className)
	runtime.KeepAlive(title)
	if hwnd == 0 {
		return nil, failed("create a HUD window", lastErr)
	}
	w := &hudWindow{hwnd: windows.HWND(hwnd), role: role, in: in, changed: changed, through: role == rolePassive}
	windowsMu.Lock()
	byHandle[hwnd] = w
	windowsMu.Unlock()
	// The styles are the HUD's safety: never activating, and a passive window never taking
	// input. Read them back rather than trust the request.
	got, err := w.exStyle()
	if err == nil && uint32(got)&uint32(ex) != uint32(ex) {
		err = fmt.Errorf("winhud: HUD window style %#x lacks %#x", got, ex)
	}
	if err != nil {
		return nil, errors.Join(err, w.destroy())
	}
	return w, nil
}

func (w *hudWindow) handle() uintptr { return uintptr(w.hwnd) }

// setVisible shows the window without activating it, kept topmost, or hides it, and checks
// Windows did.
func (w *hudWindow) setVisible(on bool) error {
	if w.hwnd == 0 {
		return errors.New("winhud: HUD window is destroyed")
	}
	cmd := uintptr(swHide)
	if on {
		cmd = swShowNoActivate
	}
	// ABI: ShowWindow(HWND, int) returns the previous visibility, not an error.
	call(procShowWindow, uintptr(w.hwnd), cmd)
	if on {
		// ABI: SetWindowPos(HWND, HWND after, int x, int y, int cx, int cy, UINT flags)
		// returns BOOL.
		if r, lastErr := call(procSetWindowPos, uintptr(w.hwnd), hwndTopmost, 0, 0, 0, 0,
			swpNoMove|swpNoSize|swpNoActivate|swpNoOwnerZOrder); r == 0 {
			return failed("keep the HUD on top", lastErr)
		}
	}
	if windows.IsWindowVisible(w.hwnd) != on {
		return fmt.Errorf("winhud: HUD window visibility did not change to %t", on)
	}
	return nil
}

// setPassThrough makes an interactive window ignore pointer input across processes, or take
// it again. A passive window always ignores it.
func (w *hudWindow) setPassThrough(on bool) error {
	if w.hwnd == 0 {
		return errors.New("winhud: HUD window is destroyed")
	}
	if w.role == rolePassive {
		return nil
	}
	ex, err := w.exStyle()
	if err != nil {
		return err
	}
	want := ex &^ wsExTransparent
	if on {
		want |= wsExTransparent
	}
	if want != ex {
		// ABI: SetWindowLongW(HWND, int index, LONG) returns the previous value; the new style
		// is read back below instead of interpreting a 0 return.
		call(procSetWindowLongW, uintptr(w.hwnd), uintptr(gwlExStyleArg), uintptr(want))
		// Extended styles are cached; SWP_FRAMECHANGED makes the change take effect now.
		if r, lastErr := call(procSetWindowPos, uintptr(w.hwnd), 0, 0, 0, 0, 0,
			swpNoMove|swpNoSize|swpNoZOrder|swpNoActivate|swpFrameChanged); r == 0 {
			return failed("apply HUD pass-through", lastErr)
		}
		if got, err := w.exStyle(); err != nil {
			return err
		} else if got&wsExTransparent != want&wsExTransparent {
			return fmt.Errorf("winhud: HUD pass-through did not change to %t", on)
		}
	}
	w.through = on
	if on {
		w.tracking = false
	}
	return nil
}

func (w *hudWindow) exStyle() (uint32, error) {
	// ABI: GetWindowLongW(HWND, GWL_EXSTYLE) returns the LONG style, 0 on failure; a HUD
	// window always has WS_EX_LAYERED, so 0 is never a real value.
	r, lastErr := call(procGetWindowLongW, uintptr(w.hwnd), uintptr(gwlExStyleArg))
	if uint32(r) == 0 {
		return 0, failed("read HUD window style", lastErr)
	}
	return uint32(r), nil
}

// present shows c with its top-left at device (x, y).
func (w *hudWindow) present(c *canvas, x, y int) error {
	if w.hwnd == 0 {
		return errors.New("winhud: HUD window is destroyed")
	}
	return w.surf.present(w.hwnd, c, x, y)
}

// destroy destroys the window and frees its bitmap. It is idempotent.
func (w *hudWindow) destroy() error {
	var errs []error
	if w.hwnd != 0 {
		h := w.hwnd
		w.hwnd, w.in, w.changed = 0, nil, nil
		// ABI: DestroyWindow(HWND) returns BOOL; it sends WM_NCDESTROY, which forgets h.
		if r, lastErr := call(procDestroyWindow, uintptr(h)); r == 0 {
			errs = append(errs, failed("destroy a HUD window", lastErr))
		}
		windowsMu.Lock()
		delete(byHandle, uintptr(h))
		windowsMu.Unlock()
	}
	errs = append(errs, w.surf.close())
	return errors.Join(errs...)
}

// wndProc is every HUD window's procedure, on the UI thread.
func wndProc(hwnd, m, wp, lp uintptr) uintptr {
	windowsMu.Lock()
	w := byHandle[hwnd]
	windowsMu.Unlock()
	if w != nil {
		if r, ok := w.message(uint32(m), wp, lp); ok {
			return r
		}
	}
	// ABI: DefWindowProcW(HWND, UINT, WPARAM, LPARAM) returns the LRESULT for the message.
	r, _ := call(procDefWindowProcW, hwnd, m, wp, lp)
	return r
}

// message handles what the HUD cares about; ok false hands the message to DefWindowProcW.
func (w *hudWindow) message(m uint32, wp, lp uintptr) (uintptr, bool) {
	switch m {
	case wmMouseActivate:
		return maNoActivate, true
	case wmNCHitTest:
		if w.role == rolePassive || w.through {
			return htTransparent, true
		}
		return htClient, true
	case wmMouseMove:
		if w.in == nil || w.through {
			return 0, true
		}
		if !w.tracking && !w.trackLeave() {
			// Without WM_MOUSELEAVE a press could outlive the pointer leaving: treat the move
			// as a leave, which voids hover and any press, and try again on the next move.
			w.in(pointerLeave, 0, 0, messageTime())
			return 0, true
		}
		w.in(pointerMove, lowX(lp), lowY(lp), messageTime())
		return 0, true
	case wmLButtonDown, wmLButtonUp:
		if w.in == nil || w.through {
			return 0, true
		}
		// A button press needs leave tracking as much as hover does, even when no move came
		// first; without it the press is refused like a leave (fail closed).
		if !w.tracking && !w.trackLeave() {
			w.in(pointerLeave, 0, 0, messageTime())
			return 0, true
		}
		k := pointerDown
		if m == wmLButtonUp {
			k = pointerUp
		}
		w.in(k, lowX(lp), lowY(lp), messageTime())
		return 0, true
	case wmMouseLeave:
		w.tracking = false
		if w.in != nil {
			w.in(pointerLeave, 0, 0, messageTime())
		}
		return 0, true
	case wmHotkey, wmMouseWheel:
		w.pageMessage(m, wp)
		return 0, true
	case wmDisplayChange:
		w.notifyChanged()
	case wmSettingChange:
		if wp == spiSetWorkArea {
			w.notifyChanged()
		}
	case wmDPIChanged:
		// The loop places and sizes HUD windows itself; the suggested rectangle is not used.
		w.notifyChanged()
		return 0, true
	case wmClose:
		return 0, true
	case wmNCDestroy:
		windowsMu.Lock()
		delete(byHandle, uintptr(w.hwnd))
		windowsMu.Unlock()
	}
	return 0, false
}

func (w *hudWindow) notifyChanged() {
	if w.changed != nil {
		w.changed()
	}
}

// trackLeave asks for WM_MOUSELEAVE, so hover and a press end when the pointer goes. It
// reports whether Windows agreed.
func (w *hudWindow) trackLeave() bool {
	tme := trackMouseEvent{flags: tmeLeave, hwndTrack: uintptr(w.hwnd)}
	tme.size = uint32(unsafe.Sizeof(tme))
	// ABI: TrackMouseEvent(TRACKMOUSEEVENT*) returns BOOL; tme is Go memory kept alive across
	// the call.
	r, _ := call(procTrackMouseEvent, uintptr(unsafe.Pointer(&tme)))
	runtime.KeepAlive(&tme)
	w.tracking = r != 0
	return w.tracking
}

// lowX and lowY are GET_X_LPARAM and GET_Y_LPARAM: signed client coordinates.
func lowX(lp uintptr) int { return int(int16(uint16(lp))) }
func lowY(lp uintptr) int { return int(int16(uint16(lp >> 16))) }
