// Package wintest opens plain Win32 windows for live tests and records the messages they get, so a
// test can send input or accessibility actions to its own window and check what arrived. It is
// imported by tests only, and every window it opens requires winsys.LiveInputAllowed: the explicit
// opt-in plus Windows Sandbox or a marked disposable VM. It never opens a window on the user's own
// desktop.
package wintest

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")

	procRegisterClassExW    = user32.NewProc("RegisterClassExW")
	procCreateWindowExW     = user32.NewProc("CreateWindowExW")
	procDestroyWindow       = user32.NewProc("DestroyWindow")
	procDefWindowProcW      = user32.NewProc("DefWindowProcW")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessageW    = user32.NewProc("DispatchMessageW")
	procPostMessageW        = user32.NewProc("PostMessageW")
	procPostQuitMessage     = user32.NewProc("PostQuitMessage")
	procClientToScreen      = user32.NewProc("ClientToScreen")
	procSendMessageW        = user32.NewProc("SendMessageW")
	procGetWindowTextW      = user32.NewProc("GetWindowTextW")
	procGetWindowRect       = user32.NewProc("GetWindowRect")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
)

// Messages recorded.
const (
	WMKeyDown       = 0x0100
	WMKeyUp         = 0x0101
	WMChar          = 0x0102
	WMCommand       = 0x0111
	WMMouseMove     = 0x0200
	WMLButtonDown   = 0x0201
	WMLButtonUp     = 0x0202
	WMLButtonDblClk = 0x0203
	WMRButtonDown   = 0x0204
	WMRButtonUp     = 0x0205
	WMMouseWheel    = 0x020A
	WMMouseHWheel   = 0x020E

	wmClose   = 0x0010
	wmDestroy = 0x0002

	wsOverlappedWindow = 0x00CF0000
	wsVisible          = 0x10000000
	wsChild            = 0x40000000
	wsTabStop          = 0x00010000
	csDblClks          = 0x0008
	colorWindow        = 5

	BSPushButton   = 0x0000
	BSAutoCheckBox = 0x0003
	BMGetCheck     = 0x00F0
	BSTChecked     = 1
	ESAutoHScroll  = 0x0080

	closeTimeout = 5 * time.Second
	eventBuffer  = 4096
	textUnits    = 512
)

// Event is one recorded message. X and Y are client coordinates for mouse messages (screen
// coordinates for the wheel); keyboard and command messages carry their value in WParam.
type Event struct {
	Msg    uint32
	X, Y   int
	WParam uintptr
}

// Child is a control created inside the window.
type Child struct {
	Class, Text string
	ID          int
	Style       uint32
	X, Y, W, H  int
}

// Window is a test window running its own message loop on a locked OS thread.
type Window struct {
	Hwnd     uintptr
	Children map[int]uintptr
	Events   chan Event
	OriginX  int // client origin on the screen
	OriginY  int

	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

// RequireLiveInput skips t unless live input is allowed (the opt-in, and Windows Sandbox or a
// marked disposable VM).
func RequireLiveInput(t testing.TB) {
	t.Helper()
	if err := winsys.LiveInputAllowed(); err != nil {
		t.Skipf("live Windows input test skipped: %v", err)
	}
}

// wndClassEx is WNDCLASSEXW.
type wndClassEx struct {
	// ABI (winuser.h): UINT cbSize, style; WNDPROC; int cbClsExtra, cbWndExtra; HINSTANCE,
	// HICON, HCURSOR, HBRUSH; LPCWSTR menu, class; HICON small. 80 bytes on 64-bit, 48 on 32-bit.
	size, style        uint32
	wndProc            uintptr
	clsExtra, wndExtra int32
	instance, icon     uintptr
	cursor, background uintptr
	menuName           *uint16
	className          *uint16
	iconSm             uintptr
}

// msg is MSG.
type msg struct {
	// ABI (winuser.h): HWND; UINT; WPARAM; LPARAM; DWORD time; POINT pt (lPrivate exists only
	// under _MAC). 48 bytes on 64-bit (44 padded to pointer alignment), 28 on 32-bit; Go's
	// layout matches C's natural padding.
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type point struct{ X, Y int32 }

// childText holds a child's UTF-16 class and text, converted before the window thread starts.
type childText struct{ cls, txt *uint16 }

type rect struct{ L, T, R, B int32 }

const ptrSize = unsafe.Sizeof(uintptr(0))

// The build fails if the ABI structs drift from winuser.h's sizes.
var (
	_ [unsafe.Sizeof(wndClassEx{}) - (16 + 8*ptrSize)]struct{}
	_ [(16 + 8*ptrSize) - unsafe.Sizeof(wndClassEx{})]struct{}
	_ [unsafe.Sizeof(msg{}) - msgSize]struct{}
	_ [msgSize - unsafe.Sizeof(msg{})]struct{}
)

// msgSize is sizeof(MSG): 48 on 64-bit, 28 on 32-bit.
const msgSize = 28 + (ptrSize/8)*20

var (
	mu      sync.Mutex
	byHwnd  = map[uintptr]*Window{}
	regOnce sync.Once
	regErr  error
	clsName = [...]uint16{'f', 'a', 'z', 'a', 'i', '-', 'w', 'i', 'n', 't', 'e', 's', 't', 0}
	wndProc uintptr // the one callback: NewCallback slots are limited and never freed
)

// call invokes a user32 function, returning an error instead of panicking when it is missing.
//
//go:uintptrescapes
func call(p *windows.LazyProc, args ...uintptr) (uintptr, syscall.Errno, error) {
	if err := p.Find(); err != nil {
		return 0, 0, err
	}
	r, _, e := syscall.SyscallN(p.Addr(), args...)
	return r, e, nil
}

func windowProc(hwnd, m, wParam, lParam uintptr) uintptr {
	mu.Lock()
	w := byHwnd[hwnd]
	mu.Unlock()
	if w != nil {
		if e, ok := decode(uint32(m), wParam, lParam); ok {
			w.record(e)
		}
		if uint32(m) == wmDestroy {
			call(procPostQuitMessage, 0)
		}
	}
	r, _, _ := call(procDefWindowProcW, hwnd, m, wParam, lParam)
	return r
}

// decode turns a window message into an Event, for the messages tests wait on.
func decode(m uint32, wParam, lParam uintptr) (Event, bool) {
	switch m {
	case WMLButtonDown, WMLButtonUp, WMLButtonDblClk, WMRButtonDown, WMRButtonUp, WMMouseMove, WMMouseWheel, WMMouseHWheel:
		// GET_X_LPARAM / GET_Y_LPARAM: signed 16-bit halves of the low 32 bits.
		return Event{Msg: m, X: int(int16(uint16(lParam))), Y: int(int16(uint16(lParam >> 16))), WParam: wParam}, true
	case WMKeyDown, WMKeyUp, WMChar, WMCommand:
		return Event{Msg: m, WParam: wParam}, true
	}
	return Event{}, false
}

func (w *Window) record(e Event) {
	select {
	case w.Events <- e:
	default: // a test that stopped reading must not hang the window
	}
}

func register() error {
	regOnce.Do(func() {
		var inst windows.Handle
		// The executable's module: UNCHANGED_REFCOUNT takes no reference, so there is none to free,
		// and the executable stays loaded for the process's life.
		if err := windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &inst); err != nil {
			regErr = err
			return
		}
		wndProc = windows.NewCallback(windowProc)
		wc := wndClassEx{style: csDblClks, wndProc: wndProc, instance: uintptr(inst),
			background: colorWindow + 1, className: &clsName[0]}
		wc.size = uint32(unsafe.Sizeof(wc))
		// ABI: RegisterClassExW(const WNDCLASSEXW*) returns an ATOM, 0 on failure; wc and the
		// class name are Go memory alive for the call (the system copies the name).
		r, e, err := call(procRegisterClassExW, uintptr(unsafe.Pointer(&wc)))
		switch {
		case err != nil:
			regErr = err
		case r == 0:
			regErr = e
		}
	})
	if regErr != nil {
		return fmt.Errorf("wintest: register class: %w", regErr)
	}
	return nil
}

// Open shows a top-level window with the given title and screen rectangle, and its children, and
// brings it to the foreground. It fails unless winsys.LiveInputAllowed.
func Open(title string, x, y, w, h int, children ...Child) (*Window, error) {
	if err := winsys.LiveInputAllowed(); err != nil {
		return nil, fmt.Errorf("wintest: %w", err)
	}
	if err := register(); err != nil {
		return nil, err
	}
	t, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return nil, fmt.Errorf("wintest: title: %w", err)
	}
	texts := make([]childText, len(children))
	for i, c := range children {
		cls, err := windows.UTF16PtrFromString(c.Class)
		if err != nil {
			return nil, fmt.Errorf("wintest: child class: %w", err)
		}
		txt, err := windows.UTF16PtrFromString(c.Text)
		if err != nil {
			return nil, fmt.Errorf("wintest: child text: %w", err)
		}
		texts[i] = childText{cls, txt}
	}
	win := &Window{Events: make(chan Event, eventBuffer), Children: map[int]uintptr{}, done: make(chan struct{})}
	ready := make(chan error, 1)
	go func() {
		// The window and its queue belong to this thread; the goroutine never unlocks, so the
		// thread ends with it.
		runtime.LockOSThread()
		defer close(win.done)
		if err := win.create(t, x, y, w, h, children, texts); err != nil {
			ready <- err
			return
		}
		ready <- nil
		win.loop()
	}()
	if err := <-ready; err != nil {
		return nil, err
	}
	return win, nil
}

// create makes the window and its children on the locked thread. On failure nothing is left.
func (win *Window) create(title *uint16, x, y, w, h int, children []Child, texts []childText) error {
	// The UTF-16 strings are passed as uintptr below: keep them alive until create returns.
	defer runtime.KeepAlive(title)
	defer runtime.KeepAlive(texts)
	var inst windows.Handle
	// The executable's module: UNCHANGED_REFCOUNT takes no reference, so there is none to free,
	// and the executable stays loaded for the process's life.
	if err := windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &inst); err != nil {
		return fmt.Errorf("wintest: module handle: %w", err)
	}
	// ABI: CreateWindowExW(DWORD ex, LPCWSTR class, LPCWSTR title, DWORD style, int x, y, w, h,
	// HWND parent, HMENU, HINSTANCE, LPVOID); ints pass sign-extended, strings stay alive.
	hwnd, e, err := call(procCreateWindowExW, 0, uintptr(unsafe.Pointer(&clsName[0])), uintptr(unsafe.Pointer(title)),
		wsOverlappedWindow|wsVisible, uintptr(x), uintptr(y), uintptr(w), uintptr(h), 0, 0, uintptr(inst), 0)
	if err == nil && hwnd == 0 {
		err = e
	}
	if err != nil {
		return fmt.Errorf("wintest: create window: %w", err)
	}
	mu.Lock()
	win.Hwnd = hwnd
	byHwnd[win.Hwnd] = win
	mu.Unlock()
	fail := func(err error) error {
		mu.Lock()
		delete(byHwnd, win.Hwnd)
		mu.Unlock()
		call(procDestroyWindow, hwnd) // destroys the children too
		return err
	}
	for i, c := range children {
		// ABI: as above; for a child the HMENU argument is the control ID.
		ch, e, err := call(procCreateWindowExW, 0, uintptr(unsafe.Pointer(texts[i].cls)), uintptr(unsafe.Pointer(texts[i].txt)),
			uintptr(wsChild|wsVisible|wsTabStop|c.Style), uintptr(c.X), uintptr(c.Y), uintptr(c.W), uintptr(c.H),
			hwnd, uintptr(c.ID), uintptr(inst), 0)
		if err == nil && ch == 0 {
			err = e
		}
		if err != nil {
			return fail(fmt.Errorf("wintest: create %s: %w", c.Class, err))
		}
		win.Children[c.ID] = ch
	}
	var pt point
	// ABI: ClientToScreen(HWND, POINT*) returns a BOOL; pt is Go memory alive for the call.
	if r, e, err := call(procClientToScreen, hwnd, uintptr(unsafe.Pointer(&pt))); err != nil || r == 0 {
		if err == nil {
			err = e
		}
		return fail(fmt.Errorf("wintest: client origin: %w", err))
	}
	win.OriginX, win.OriginY = int(pt.X), int(pt.Y)
	call(procSetForegroundWindow, hwnd) // best effort: the test checks what arrives
	return nil
}

// loop pumps messages until WM_QUIT or an error.
func (win *Window) loop() {
	defer func() {
		mu.Lock()
		delete(byHwnd, win.Hwnd)
		mu.Unlock()
	}()
	var m msg
	for {
		// ABI: GetMessageW(MSG*, HWND, UINT, UINT) fills m (Go memory alive for the call) and
		// returns a BOOL that is -1 on error.
		r, _, err := call(procGetMessageW, uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if err != nil || int32(uint32(r)) <= 0 {
			return
		}
		// ABI: TranslateMessage(const MSG*) reads m, which stays alive for the call.
		call(procTranslateMessage, uintptr(unsafe.Pointer(&m)))
		// ABI: DispatchMessageW(const MSG*) reads m, alive for the call; the window procedure it
		// runs gets copies of m's fields, never m's address.
		call(procDispatchMessageW, uintptr(unsafe.Pointer(&m)))
	}
}

// Close destroys the window and waits for its thread to end. It is safe to call more than once.
func (w *Window) Close() error {
	w.closeOnce.Do(func() {
		select {
		case <-w.done:
			return
		default:
		}
		// ABI: PostMessageW(HWND, UINT, WPARAM, LPARAM) returns a BOOL.
		if r, e, err := call(procPostMessageW, w.Hwnd, wmClose, 0, 0); err != nil || r == 0 {
			if err == nil {
				err = e
			}
			w.closeErr = fmt.Errorf("wintest: close window: %w", err)
			return
		}
		select {
		case <-w.done:
		case <-time.After(closeTimeout):
			w.closeErr = fmt.Errorf("wintest: the window did not close within %s", closeTimeout)
		}
	})
	return w.closeErr
}

// Wait returns the first event that satisfies ok, or an error after timeout. Other events are
// dropped.
func (w *Window) Wait(timeout time.Duration, ok func(Event) bool) (Event, error) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		select {
		case e := <-w.Events:
			if ok(e) {
				return e, nil
			}
		case <-deadline.C:
			return Event{}, errors.New("wintest: timed out waiting for the window to receive the event")
		}
	}
}

// Drain discards recorded events.
func (w *Window) Drain() {
	for {
		select {
		case <-w.Events:
		default:
			return
		}
	}
}

// Text returns up to 511 units of a control's window text.
func Text(hwnd uintptr) string {
	var buf [textUnits]uint16
	// ABI: GetWindowTextW(HWND, LPWSTR, int max) returns the units copied, excluding the NUL,
	// at most max-1; buf is Go memory alive for the call.
	n, _, err := call(procGetWindowTextW, hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if err != nil || n >= uintptr(len(buf)) {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

// Checked reports whether a check box is checked.
func Checked(hwnd uintptr) bool {
	r, _, err := call(procSendMessageW, hwnd, BMGetCheck, 0, 0)
	return err == nil && r == BSTChecked
}

// Rect returns a window's screen rectangle.
func Rect(hwnd uintptr) (x, y, w, h int, err error) {
	var r rect
	// ABI: GetWindowRect(HWND, RECT*) returns a BOOL; r is Go memory alive for the call.
	ok, e, err := call(procGetWindowRect, hwnd, uintptr(unsafe.Pointer(&r)))
	if err == nil && ok == 0 {
		err = e
	}
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("wintest: window rectangle: %w", err)
	}
	return int(r.L), int(r.T), int(r.R - r.L), int(r.B - r.T), nil
}
