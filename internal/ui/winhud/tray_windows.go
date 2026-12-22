//go:build windows

package winhud

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

var (
	shell32 = windows.NewLazySystemDLL("shell32.dll")

	procShellNotifyIconW         = shell32.NewProc("Shell_NotifyIconW")
	procCreateIconFromResourceEx = user32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon              = user32.NewProc("DestroyIcon")
	procRegisterWindowMessageW   = user32.NewProc("RegisterWindowMessageW")
	procPostMessageW             = user32.NewProc("PostMessageW")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	procFindWindowExW            = user32.NewProc("FindWindowExW")
	procCreatePopupMenu          = user32.NewProc("CreatePopupMenu")
	procAppendMenuW              = user32.NewProc("AppendMenuW")
	procTrackPopupMenuEx         = user32.NewProc("TrackPopupMenuEx")
	procEndMenu                  = user32.NewProc("EndMenu")
	procDestroyMenu              = user32.NewProc("DestroyMenu")
	procInSendMessageEx          = user32.NewProc("InSendMessageEx")
)

// trayProcs are looked up before the tray makes anything: call reports a missing export as 0,
// which scanMenus would read as no menu on screen.
var trayProcs = []*windows.LazyProc{
	procShellNotifyIconW, procCreateIconFromResourceEx, procDestroyIcon, procRegisterWindowMessageW,
	procPostMessageW, procSetForegroundWindow, procFindWindowExW, procCreatePopupMenu,
	procAppendMenuW, procTrackPopupMenuEx, procEndMenu, procDestroyMenu,
	procInSendMessageEx,
}

const (
	nimAdd        = 0
	nimModify     = 1
	nimDelete     = 2
	nimSetVersion = 4

	nifMessage = 0x01
	nifIcon    = 0x02
	nifTip     = 0x04
	nifShowTip = 0x80

	notifyIconVersion4 = 4
	trayIconID         = 1

	// trayMenuTimer runs work every trayMenuTick while a menu is up.
	trayMenuTimer = 1
	trayMenuTick  = 25 * time.Millisecond

	iconResourceVersion = 0x00030000

	mfString  = 0x0000
	mfGrayed  = 0x0001
	mfChecked = 0x0008

	tpmRightButton = 0x0002
	tpmNoNotify    = 0x0080
	tpmReturnCmd   = 0x0100
	tpmNoAnimation = 0x4000

	wmNull = 0x0000
	wmApp  = 0x8000
	// wmTrayCallback is what the taskbar sends about the icon; wmTrayWork is wake.
	wmTrayCallback = wmApp + 1
	wmTrayWork     = wmApp + 2

	menuClassAtom = 32768 // the system class of popup menu windows, "#32768"
	// maxMenuWindows bounds the walk over every program's open menu windows.
	maxMenuWindows         = 64
	trayClassName          = "fazai.tray"
	taskbarCreatedMessage  = "TaskbarCreated"
	trayExitWait           = 3 * time.Second
	notifyIconTipLen       = 128
	notifyIconInfoLen      = 256
	notifyIconInfoTitleLen = 64
)

var errNoTrayWindow = errors.New("winhud: the tray has no window")

// notifyIconData is NOTIFYICONDATAW (its size is asserted in the native tests).
type notifyIconData struct {
	size            uint32
	hwnd            uintptr
	id              uint32
	flags           uint32
	callbackMessage uint32
	icon            uintptr
	tip             [notifyIconTipLen]uint16
	state           uint32
	stateMask       uint32
	info            [notifyIconInfoLen]uint16
	version         uint32 // a union with uTimeout
	infoTitle       [notifyIconInfoTitleLen]uint16
	infoFlags       uint32
	guid            windows.GUID
	balloonIcon     uintptr
}

// The tray's window class, registered once per process, and its live windows by handle.
var (
	trayClassOnce sync.Once
	trayClassErr  error
	trayClass     *uint16
	trayInstance  uintptr

	traysMu      sync.Mutex
	trayByHandle = map[uintptr]*winTray{}
)

func registerTrayClass() error {
	trayClassOnce.Do(func() {
		var h windows.Handle
		if err := windows.GetModuleHandleEx(0, nil, &h); err != nil {
			trayClassErr = fmt.Errorf("winhud: find the module: %w", err)
			return
		}
		name, err := windows.UTF16PtrFromString(trayClassName)
		if err != nil {
			trayClassErr = err
			return
		}
		wc := wndClassEx{wndProc: windows.NewCallback(trayWndProc), instance: uintptr(h), className: name}
		wc.size = uint32(unsafe.Sizeof(wc))
		// ABI: RegisterClassExW(const WNDCLASSEXW*) returns an ATOM, 0 on failure; Windows
		// copies the class name. wc is Go memory kept alive across the call.
		atom, lastErr := call(procRegisterClassExW, uintptr(unsafe.Pointer(&wc)))
		runtime.KeepAlive(&wc)
		runtime.KeepAlive(name)
		if atom == 0 {
			trayClassErr = failed("register the tray window class", lastErr)
			return
		}
		trayClass, trayInstance = name, uintptr(h)
	})
	return trayClassErr
}

// winTray is the tray's OS thread: a hidden window that owns the icon and the menu, and the
// trayPlatform the shell drives.
type winTray struct {
	shell *trayShell
	model *trayModel
	done  chan struct{}

	hwnd atomic.Uintptr // the owner window; 0 before it exists and once it is going

	mu       sync.Mutex
	t        *uiThread // nil unless the loop may run, so quit never signals a closed event
	stopping bool

	// Tray-thread state.
	thread  *uiThread
	created uint32  // the TaskbarCreated message
	icon    uintptr // the HICON last given to the taskbar
}

var _ trayPlatform = (*winTray)(nil)

func newWinTray(m *trayModel) *winTray {
	w := &winTray{model: m, done: make(chan struct{})}
	w.shell = newTrayShell(w, m)
	return w
}

// run is the tray thread, a goroutine of its own. It keeps its OS thread for good, so if a
// window or menu outlives cleanup the thread's exit takes it along.
func (w *winTray) run() {
	runtime.LockOSThread()
	defer close(w.done)
	// Last, once no menu can choose: joins a settings save still being written.
	defer w.model.close()
	if err := w.loop(); err != nil {
		slog.Warn("winhud: tray stopped", "err", err)
	}
}

func (w *winTray) loop() (err error) {
	for _, p := range trayProcs {
		if err := p.Find(); err != nil {
			return fmt.Errorf("winhud: Windows lacks %s: %w", p.Name, err)
		}
	}
	t, err := newUIThread()
	if err != nil {
		return err
	}
	w.thread = t
	defer func() {
		w.mu.Lock()
		w.t = nil
		w.mu.Unlock()
		err = errors.Join(err, w.shell.finish(), w.destroyWindow(), w.dropIcon(), t.close())
	}()
	w.mu.Lock()
	w.t = t
	stopping := w.stopping
	w.mu.Unlock()
	if stopping {
		return nil
	}
	if err := w.createWindow(); err != nil {
		return err
	}
	w.shell.settle()
	return t.run(func() {}, w.shell.settle, w.shell.retry)
}

// stop ends the tray without waiting: its menu closes, nothing more can be chosen and the
// thread takes the icon away. Any goroutine.
func (w *winTray) stop() {
	w.shell.stop()
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopping = true
	if w.t != nil {
		if err := w.t.signalQuit(); err != nil {
			slog.Debug("winhud: stop the tray", "err", err)
		}
	}
}

// join waits for a stopped tray, off the HUD thread. The thread may be stuck in a call to an
// Explorer that is not answering, so that wait is bounded: the tray can no longer act, and its
// thread cleans up whenever the call returns. A settings change already accepted is always
// waited for.
func (w *winTray) join() {
	if !w.wait(trayExitWait) {
		slog.Warn("winhud: the tray did not close in time")
	}
	w.model.close()
}

// wait reports whether the tray thread ended within d.
func (w *winTray) wait(d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-w.done:
		return true
	case <-timer.C:
		return false
	}
}

// createWindow makes the hidden owner. It is a top-level window, not a message-only one, which
// would never hear the TaskbarCreated broadcast.
func (w *winTray) createWindow() error {
	if err := registerTrayClass(); err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(taskbarCreatedMessage)
	if err != nil {
		return err
	}
	// ABI: RegisterWindowMessageW(LPCWSTR) returns the message number, 0 on failure.
	m, lastErr := call(procRegisterWindowMessageW, uintptr(unsafe.Pointer(name)))
	runtime.KeepAlive(name)
	if m == 0 {
		return failed("register for taskbar restarts", lastErr)
	}
	w.created = uint32(m)
	title, err := windows.UTF16PtrFromString(hudWindowTitle)
	if err != nil {
		return err
	}
	// ABI: CreateWindowExW(DWORD ex, LPCWSTR class, LPCWSTR title, DWORD style, int x, int y,
	// int w, int h, HWND parent, HMENU, HINSTANCE, LPVOID) returns the HWND, NULL on failure.
	// The window is never shown.
	hwnd, lastErr := call(procCreateWindowExW, wsExToolWindow, uintptr(unsafe.Pointer(trayClass)), uintptr(unsafe.Pointer(title)),
		wsPopup, 0, 0, 0, 0, 0, 0, trayInstance, 0)
	runtime.KeepAlive(trayClass)
	runtime.KeepAlive(title)
	if hwnd == 0 {
		return failed("create the tray window", lastErr)
	}
	traysMu.Lock()
	trayByHandle[hwnd] = w
	traysMu.Unlock()
	w.hwnd.Store(hwnd)
	return nil
}

func (w *winTray) destroyWindow() error {
	hwnd := w.hwnd.Swap(0)
	if hwnd == 0 {
		return nil
	}
	traysMu.Lock()
	delete(trayByHandle, hwnd)
	traysMu.Unlock()
	// ABI: DestroyWindow(HWND) returns BOOL.
	if r, lastErr := call(procDestroyWindow, hwnd); r == 0 {
		return failed("destroy the tray window", lastErr)
	}
	return nil
}

func trayWndProc(hwnd, m, wp, lp uintptr) uintptr {
	traysMu.Lock()
	w := trayByHandle[hwnd]
	traysMu.Unlock()
	if w != nil && w.message(uint32(m), wp, lp) {
		return 0
	}
	// ABI: DefWindowProcW(HWND, UINT, WPARAM, LPARAM) returns the LRESULT for the message.
	r, _ := call(procDefWindowProcW, hwnd, m, wp, lp)
	return r
}

// message handles the tray window's messages; false hands one to DefWindowProcW. Any program on
// the desktop can send these, so none of them acts: WM_COMMAND is not handled at all, and the
// most a forged one does is open the menu, redraw the icon or close the menu.
func (w *winTray) message(m uint32, wp, lp uintptr) bool {
	switch {
	case m == wmTrayCallback:
		// Version 4: LOWORD(lParam) is the event, HIWORD(lParam) the icon id, and wParam the
		// signed screen position to anchor the menu at.
		if uint16(lp>>16) == trayIconID && trayActivates(uint16(lp)) {
			w.shell.activated(lowX(wp), lowY(wp), trayMessageTime())
		}
		return true
	case m == wmTrayWork || (m == wmTimer && wp == trayMenuTimer):
		w.shell.work()
		return true
	case m == w.created:
		w.shell.taskbarCreated()
		return true
	case m == wmDisplayChange || m == wmDPIChanged:
		w.shell.redraw()
	case m == wmClose:
		return true
	}
	return false
}

// trayMessageTime is the stamp of the callback being handled. The taskbar sends it, and
// GetMessageTime only knows messages taken from the queue: for a sent one it gives an older
// message's time, or 0, which reads as a click from before the last guard. A sent message is
// handled as soon as the thread looks at its messages, so now is its time.
func trayMessageTime() uint32 {
	// ABI: InSendMessageEx(LPVOID NULL) returns the ISMEX_* flags, 0 for a posted message.
	if r, _ := call(procInSendMessageEx, 0); r != 0 {
		return uint32(bootMillis())
	}
	return messageTime()
}

func (w *winTray) wake() error {
	if err := w.post(wmTrayWork, 0, 0); !errors.Is(err, errNoTrayWindow) {
		return err
	}
	return nil // not up yet, or going: nothing waits for it
}

// post queues a message for the tray window, or returns errNoTrayWindow. The handle is read
// once: posting to HWND 0 would queue the message on the calling thread instead.
func (w *winTray) post(m, wp, lp uintptr) error {
	hwnd := w.hwnd.Load()
	if hwnd == 0 {
		return errNoTrayWindow
	}
	// ABI: PostMessageW(HWND, UINT, WPARAM, LPARAM) returns BOOL and never waits.
	if r, lastErr := call(procPostMessageW, hwnd, m, wp, lp); r == 0 {
		return failed("post to the tray window", lastErr)
	}
	return nil
}

func (w *winTray) inputClock() uint64 { return bootMillis() }

// scanMenus walks every program's open popup menu windows for a visible one of this process; the
// HUD has no other menus.
func (w *winTray) scanMenus() menuScan {
	pid := windows.GetCurrentProcessId()
	var after uintptr
	for range maxMenuWindows {
		// ABI: FindWindowExW(HWND parent NULL, HWND after, LPCWSTR class or atom, LPCWSTR
		// title NULL) returns the next top-level window of the class, NULL at the end or on
		// failure.
		h, _ := call(procFindWindowExW, 0, after, menuClassAtom, 0)
		if h == 0 {
			// The last error does not tell the end from a failure. The walk only fails when
			// the window it stood on is gone, and then it may have missed ours.
			if after != 0 && !windows.IsWindow(windows.HWND(after)) {
				return menuUnknown
			}
			return menuGone
		}
		var owner uint32
		if _, err := windows.GetWindowThreadProcessId(windows.HWND(h), &owner); err != nil || owner == 0 {
			return menuUnknown
		}
		if owner == pid && windows.IsWindowVisible(windows.HWND(h)) {
			return menuShown
		}
		after = h
	}
	return menuUnknown
}

// notify calls Shell_NotifyIconW for the icon, with d's flags and contents.
func (w *winTray) notify(op uintptr, d *notifyIconData) error {
	d.size = uint32(unsafe.Sizeof(*d))
	d.hwnd, d.id = w.hwnd.Load(), trayIconID
	// ABI: Shell_NotifyIconW(DWORD op, NOTIFYICONDATAW*) returns BOOL; it waits for Explorer.
	// d is Go memory kept alive across the call.
	r, lastErr := call(procShellNotifyIconW, op, uintptr(unsafe.Pointer(d)))
	runtime.KeepAlive(d)
	if r == 0 {
		return failed("update the notification area", lastErr)
	}
	return nil
}

func (w *winTray) addIcon(s tray.Snapshot) error {
	return w.showIcon(s, func(d *notifyIconData) error {
		if err := w.notify(nimAdd, d); err != nil {
			return err
		}
		return w.notify(nimSetVersion, &notifyIconData{version: notifyIconVersion4})
	})
}

func (w *winTray) modifyIcon(s tray.Snapshot) error {
	return w.showIcon(s, func(d *notifyIconData) error { return w.notify(nimModify, d) })
}

func (w *winTray) removeIcon() error { return w.notify(nimDelete, &notifyIconData{}) }

// showIcon draws s at the taskbar monitor's scale and hands it to send. The icon the taskbar
// had is destroyed only once it has the new one.
func (w *winTray) showIcon(s tray.Snapshot, send func(*notifyIconData) error) error {
	// The notification area is on the primary monitor, which holds the desktop's origin.
	m, err := monitorNear(pxRect{0, 0, 1, 1})
	if err != nil {
		return err
	}
	icon, err := newTrayIcon(s, trayIconSide(m.sc))
	if err != nil {
		return err
	}
	d := &notifyIconData{flags: nifMessage | nifIcon | nifTip | nifShowTip, callbackMessage: wmTrayCallback, icon: icon}
	tip, err := windows.UTF16FromString(s.Title())
	if err != nil {
		return errors.Join(err, destroyIcon(icon))
	}
	copy(d.tip[:len(d.tip)-1], tip) // the last unit stays NUL
	if err := send(d); err != nil {
		return errors.Join(err, destroyIcon(icon))
	}
	old := w.icon
	w.icon = icon
	if err := destroyIcon(old); err != nil {
		slog.Debug("winhud: free the old tray icon", "err", err)
	}
	return nil
}

func (w *winTray) dropIcon() error {
	icon := w.icon
	w.icon = 0
	return destroyIcon(icon)
}

// newTrayIcon makes the HICON for s at side pixels; the caller destroys it.
func newTrayIcon(s tray.Snapshot, side int) (uintptr, error) {
	bits, err := trayIconBits(s.Pixmaps(), side)
	if err != nil {
		return 0, err
	}
	// ABI: CreateIconFromResourceEx(PBYTE bits, DWORD n, BOOL icon, DWORD version, int cx, int
	// cy, UINT flags) returns an HICON, NULL on failure; it copies bits, Go memory kept alive
	// across the call and, being far over 8 bytes, aligned for the header's DWORDs.
	h, lastErr := call(procCreateIconFromResourceEx, uintptr(unsafe.Pointer(&bits[0])), uintptr(len(bits)), 1,
		iconResourceVersion, uintptr(side), uintptr(side), 0)
	runtime.KeepAlive(bits)
	if h == 0 {
		return 0, failed("create the tray icon", lastErr)
	}
	return h, nil
}

func destroyIcon(h uintptr) error {
	if h == 0 {
		return nil
	}
	// ABI: DestroyIcon(HICON) returns BOOL.
	if r, lastErr := call(procDestroyIcon, h); r == 0 {
		return failed("destroy a tray icon", lastErr)
	}
	return nil
}

func (w *winTray) trackMenu(items []tray.Item, x, y int) (_ uint32, err error) {
	menu, err := newPopupMenu(items)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, destroyMenu(menu)) }()
	hwnd := w.hwnd.Load()
	// Running before the menu is, so no cancel can fall between them. Without it a menu might
	// not close for a guard, so it is not shown.
	// ABI: SetTimer(HWND, UINT_PTR id, UINT ms, TIMERPROC NULL) returns nonzero, 0 on failure;
	// WM_TIMER goes to the window until KillTimer.
	if r, lastErr := call(procSetTimer, hwnd, trayMenuTimer, uintptr(trayMenuTick/time.Millisecond), 0); r == 0 {
		return 0, failed("watch over the tray menu", lastErr)
	}
	defer func() {
		// ABI: KillTimer(HWND, UINT_PTR id) returns BOOL.
		if r, lastErr := call(procKillTimer, hwnd, trayMenuTimer); r == 0 {
			slog.Debug("winhud: stop the tray menu timer", "err", lastErr)
		}
	}()
	// ABI: SetForegroundWindow(HWND) returns BOOL. Without the foreground a click elsewhere
	// would not close the menu; the user just clicked the icon, so Windows allows it.
	if r, _ := call(procSetForegroundWindow, hwnd); r == 0 {
		slog.Debug("winhud: the tray menu could not take the foreground")
	}
	// ABI: TrackPopupMenuEx(HMENU, UINT flags, int x, int y, HWND owner, TPMPARAMS* NULL) runs
	// the menu and, with TPM_RETURNCMD, returns the chosen id or 0 for none or a failure, which
	// both mean no choice. TPM_NONOTIFY keeps WM_COMMAND from being sent at all.
	r, _ := call(procTrackPopupMenuEx, menu, tpmReturnCmd|tpmNoNotify|tpmNoAnimation|tpmRightButton, uintptr(x), uintptr(y), hwnd, 0)
	// An empty message right after a tray menu keeps the next one from closing at once
	// (documented for TrackPopupMenu).
	if perr := w.post(wmNull, 0, 0); perr != nil {
		slog.Debug("winhud: after the tray menu", "err", perr)
	}
	return uint32(r), nil
}

// newPopupMenu makes the menu for items; the caller destroys it.
func newPopupMenu(items []tray.Item) (uintptr, error) {
	// ABI: CreatePopupMenu(void) returns an HMENU, NULL on failure.
	menu, lastErr := call(procCreatePopupMenu)
	if menu == 0 {
		return 0, failed("create the tray menu", lastErr)
	}
	for _, it := range items {
		flags := uintptr(mfString)
		if !it.Enabled {
			flags |= mfGrayed
		}
		if it.Checked {
			flags |= mfChecked
		}
		// "&" would mark a shortcut letter: the labels have none.
		label, err := windows.UTF16PtrFromString(strings.ReplaceAll(it.Label, "&", "&&"))
		if err != nil {
			return 0, errors.Join(err, destroyMenu(menu))
		}
		// ABI: AppendMenuW(HMENU, UINT flags, UINT_PTR id, LPCWSTR) returns BOOL and copies the
		// label, Go memory kept alive across the call.
		r, lastErr := call(procAppendMenuW, menu, flags, uintptr(uint32(it.Action)), uintptr(unsafe.Pointer(label)))
		runtime.KeepAlive(label)
		if r == 0 {
			return 0, errors.Join(failed("fill the tray menu", lastErr), destroyMenu(menu))
		}
	}
	return menu, nil
}

func destroyMenu(menu uintptr) error {
	// ABI: DestroyMenu(HMENU) returns BOOL.
	if r, lastErr := call(procDestroyMenu, menu); r == 0 {
		return failed("destroy the tray menu", lastErr)
	}
	return nil
}

func (w *winTray) endMenu() error {
	// ABI: EndMenu(void) returns BOOL; it ends the calling thread's menu.
	if r, lastErr := call(procEndMenu); r == 0 {
		return failed("close the tray menu", lastErr)
	}
	return nil
}

func (w *winTray) setTimer(d time.Duration) error { return w.thread.setTimer(d) }
