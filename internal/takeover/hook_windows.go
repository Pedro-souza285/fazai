package takeover

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows takeover runner: WH_KEYBOARD_LL and WH_MOUSE_LL hooks see every physical event before
// any window does. They are serviced by a dedicated OS thread's message loop; hooks.go holds the
// classification and lifecycle.

const (
	whKeyboardLL = 13
	whMouseLL    = 14
	hcAction     = 0
	wmQuit       = 0x0012
	pmNoRemove   = 0x0000
	// GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT: the executable's own module is never unloaded.
	moduleUnchangedRefcount = 0x00000002
)

var (
	user32                  = windows.NewLazySystemDLL("user32.dll")
	procSetWindowsHookExW   = user32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx = user32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx      = user32.NewProc("CallNextHookEx")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procPeekMessageW        = user32.NewProc("PeekMessageW")
	procPostThreadMessageW  = user32.NewProc("PostThreadMessageW")
	procSetTimer            = user32.NewProc("SetTimer")
	procKillTimer           = user32.NewProc("KillTimer")
	procGetAsyncKeyState    = user32.NewProc("GetAsyncKeyState")
)

// kbdLLHookStruct mirrors KBDLLHOOKSTRUCT: four DWORDs then ULONG_PTR dwExtraInfo (24 bytes on
// 64-bit, 20 on 32-bit).
type kbdLLHookStruct struct {
	vkCode    uint32
	scanCode  uint32
	flags     uint32
	time      uint32
	extraInfo uintptr
}

// msLLHookStruct mirrors MSLLHOOKSTRUCT: POINT, three DWORDs, then ULONG_PTR dwExtraInfo, which
// 64-bit alignment pads to offset 24 (32 bytes on 64-bit, 24 on 32-bit).
type msLLHookStruct struct {
	x, y      int32
	mouseData uint32
	flags     uint32
	time      uint32
	extraInfo uintptr
}

// winMsg mirrors MSG without the _MAC-only lPrivate: HWND, UINT, WPARAM, LPARAM, DWORD, POINT
// (48 bytes on 64-bit with padding, 28 on 32-bit).
type winMsg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	x, y    int32
}

// ABI size checks, at compile time for any pointer size: each array length is negative (a build
// error) unless the Go mirror has exactly the documented size.
const ptrSize = unsafe.Sizeof(uintptr(0))

var (
	_ [unsafe.Sizeof(kbdLLHookStruct{}) - (16 + ptrSize)]struct{}
	_ [(16 + ptrSize) - unsafe.Sizeof(kbdLLHookStruct{})]struct{}
	_ [unsafe.Sizeof(msLLHookStruct{}) - (16 + 2*ptrSize)]struct{}
	_ [(16 + 2*ptrSize) - unsafe.Sizeof(msLLHookStruct{})]struct{}
	_ [unsafe.Sizeof(winMsg{}) - (8 + 5*ptrSize)]struct{}
	_ [(8 + 5*ptrSize) - unsafe.Sizeof(winMsg{})]struct{}
)

// Runner watches physical input through low-level hooks. One run owns the hooks at a time per
// process: the callbacks are process-wide.
type Runner struct {
	hooks hookRunner
}

// New returns the Windows takeover runner.
func New() *Runner { return &Runner{hooks: newHookRunner(winHooks{})} }

// Run installs the hooks on a dedicated OS thread with its own message loop, forwards human input
// to emit and reports health on start and every 200 ms, until ctx ends. The hooks are released
// on every way out. While it runs the hooks are replaced periodically, since Windows may remove
// one without saying so.
func (r *Runner) Run(ctx context.Context, emit func(Event), report func(Health)) error {
	return r.hooks.run(ctx, emit, report)
}

// Rearm has the running watcher replace its hooks now, so a turn starts on fresh ones. It never
// blocks, and does nothing while no watcher runs.
func (r *Runner) Rearm() { requestRearm() }

var (
	callbacksOnce sync.Once
	// The callbacks are created once and never freed: Windows callbacks are a bounded resource.
	keyboardCallback uintptr
	mouseCallback    uintptr
)

func hookCallbacks() (kbd, mouse uintptr) {
	callbacksOnce.Do(func() {
		keyboardCallback = windows.NewCallback(keyboardProc)
		mouseCallback = windows.NewCallback(mouseProc)
	})
	return keyboardCallback, mouseCallback
}

// keyboardProc is the LowLevelKeyboardProc. nCode is a C int passed in a pointer-sized slot: only
// its low 32 bits are defined, hence int32. info points at a KBDLLHOOKSTRUCT owned by Windows and
// valid only for this call; nothing keeps it.
func keyboardProc(code, wParam uintptr, info *kbdLLHookStruct) uintptr {
	if int32(code) == hcAction && info != nil {
		if s := activeHooks.Load(); s != nil {
			s.key(wParam, info.vkCode, info.flags)
		}
	}
	// ABI: the lParam handed to us goes back unchanged; hhk is ignored by CallNextHookEx.
	r, _, _ := procCallNextHookEx.Call(0, code, wParam, uintptr(unsafe.Pointer(info)))
	runtime.KeepAlive(info)
	return r
}

// mouseProc is the LowLevelMouseProc, with the same rules as keyboardProc for its arguments.
func mouseProc(code, wParam uintptr, info *msLLHookStruct) uintptr {
	if int32(code) == hcAction && info != nil {
		if s := activeHooks.Load(); s != nil {
			s.mouse(wParam, info.flags)
		}
	}
	// ABI: the lParam handed to us goes back unchanged; hhk is ignored by CallNextHookEx.
	r, _, _ := procCallNextHookEx.Call(0, code, wParam, uintptr(unsafe.Pointer(info)))
	runtime.KeepAlive(info)
	return r
}

// findHookProcs resolves every user32 entry point up front, so no LazyProc.Call can panic later.
func findHookProcs() error {
	for _, p := range []*windows.LazyProc{
		procSetWindowsHookExW, procUnhookWindowsHookEx, procCallNextHookEx, procGetMessageW,
		procPeekMessageW, procPostThreadMessageW, procSetTimer, procKillTimer, procGetAsyncKeyState,
	} {
		if err := p.Find(); err != nil {
			return fmt.Errorf("load %s: %w", p.Name, err)
		}
	}
	return nil
}

type winHooks struct{}

func (winHooks) start(sink *hookSink) hookSession {
	s := &winSession{readyc: make(chan error, 1), donec: make(chan struct{})}
	if err := findHookProcs(); err != nil {
		s.readyc <- err
		close(s.donec)
		return s
	}
	go s.loop(sink)
	return s
}

// winSession is one hook thread. tid is set while the thread's message queue can receive a
// WM_QUIT and cleared before the thread exits, so stop never posts to a dead (or reused) thread.
type winSession struct {
	readyc chan error
	donec  chan struct{}

	mu   sync.Mutex
	tid  uint32
	quit bool

	loopErr error // written before donec closes
	// hooks is what the thread installed, set before ready yields nil. Like hookSet itself it
	// may only be used on the hook thread (tests reach it from a hook callback).
	hooks *hookSet
}

func (s *winSession) ready() <-chan error   { return s.readyc }
func (s *winSession) done() <-chan struct{} { return s.donec }
func (s *winSession) err() error            { return s.loopErr }

func (s *winSession) quitRequested() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.quit
}

func (s *winSession) stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.quit = true
	if s.tid == 0 {
		return nil // not started (it will see quit) or already leaving
	}
	if r, _, err := procPostThreadMessageW.Call(uintptr(s.tid), wmQuit, 0, 0); r == 0 {
		return fmt.Errorf("stop the input hook thread: %w", err)
	}
	return nil
}

func (s *winSession) loop(sink *hookSink) {
	defer close(s.donec)
	// The thread stays locked and is destroyed with this goroutine, taking its message queue
	// with it instead of returning to the scheduler.
	runtime.LockOSThread()

	var m winMsg
	// ABI: &m is a live local MSG for the call; PeekMessage creates the thread's queue so a
	// WM_QUIT posted from now on is kept.
	procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, pmNoRemove)
	runtime.KeepAlive(&m)
	s.mu.Lock()
	s.tid = windows.GetCurrentThreadId()
	quit := s.quit
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.tid = 0
		s.mu.Unlock()
	}()
	if quit {
		s.readyc <- errors.New("stopped before the input hooks were installed")
		return
	}

	var mod windows.Handle
	if err := windows.GetModuleHandleEx(moduleUnchangedRefcount, nil, &mod); err != nil {
		s.readyc <- fmt.Errorf("find the module handle: %w", err)
		return
	}
	hooks, err := installHooks(nativeHooks{mod: mod})
	if err != nil {
		s.readyc <- err
		return
	}
	s.hooks = hooks
	var loopErr error
	defer func() { s.loopErr = errors.Join(loopErr, hooks.release()) }()
	s.readyc <- nil

	loopErr = hooks.pump(sink, func() (bool, error) {
		// ABI: &m is a live local MSG for the call. GetMessage returns a 32-bit BOOL: 0 for
		// WM_QUIT, -1 on error, so only the low 32 bits are read.
		r, _, err := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		runtime.KeepAlive(&m)
		switch int32(r) {
		case 0:
			return false, nil
		case -1:
			return false, fmt.Errorf("read hook messages: %w", err)
		}
		return true, nil
	}, s.quitRequested)
}

// nativeHooks is hookAPI on user32, for the calling thread. Every call must come from the hook
// thread: hooks and thread timers belong to the thread that made them.
type nativeHooks struct {
	mod windows.Handle
}

func (n nativeHooks) installKeyboard() (uintptr, error) {
	kbd, _ := hookCallbacks()
	return n.install(whKeyboardLL, kbd)
}

func (n nativeHooks) installMouse() (uintptr, error) {
	_, mouse := hookCallbacks()
	return n.install(whMouseLL, mouse)
}

func (n nativeHooks) install(id, callback uintptr) (uintptr, error) {
	h, _, err := procSetWindowsHookExW.Call(id, callback, uintptr(n.mod), 0)
	if h == 0 {
		return 0, err
	}
	return h, nil
}

func (nativeHooks) uninstall(name string, h uintptr) error {
	if r, _, err := procUnhookWindowsHookEx.Call(h); r == 0 {
		return fmt.Errorf("remove %s hook: %w", name, err)
	}
	return nil
}

// keyHeld asks for the key's asynchronous state, whose top bit means down.
func (nativeHooks) keyHeld(vk uint32) bool {
	r, _, _ := procGetAsyncKeyState.Call(uintptr(vk))
	return r&0x8000 != 0
}

// startPulse starts a thread timer (no window): it posts WM_TIMER to this thread's queue, and
// each one taken proves the loop turns.
func (nativeHooks) startPulse() (uintptr, error) {
	id, _, err := procSetTimer.Call(0, 0, uintptr(hookPulse.Milliseconds()), 0)
	if id == 0 {
		return 0, err
	}
	return id, nil
}

func (nativeHooks) stopPulse(id uintptr) error {
	if r, _, err := procKillTimer.Call(0, id); r == 0 {
		return fmt.Errorf("stop the hook pulse timer: %w", err)
	}
	return nil
}
