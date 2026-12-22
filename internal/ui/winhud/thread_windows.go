//go:build windows

package winhud

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procMsgWaitForMultipleObjectsEx = user32.NewProc("MsgWaitForMultipleObjectsEx")
	procPeekMessageW                = user32.NewProc("PeekMessageW")
	procDispatchMessageW            = user32.NewProc("DispatchMessageW")
	procPostThreadMessageW          = user32.NewProc("PostThreadMessageW")
	procSetTimer                    = user32.NewProc("SetTimer")
	procKillTimer                   = user32.NewProc("KillTimer")
	procGetMessageTime              = user32.NewProc("GetMessageTime")
)

const (
	waitObject0        = 0
	waitTimeout        = 0x00000102
	waitFailed         = 0xFFFFFFFF
	qsAllInput         = 0x04FF
	mwmoInputAvailable = 0x0004
	pmRemove           = 0x0001
	wmQuit             = 0x0012
	wmTimer            = 0x0113
	// maxPerWake bounds the messages handled per pass, so a flood of mouse moves cannot starve
	// posted work or the quit signal.
	maxPerWake = 64
	// quitPoll bounds every wait: should both quit signals fail, the loop still sees the quit
	// flag within this long instead of waiting forever.
	quitPoll = time.Second
)

// msg is MSG: hwnd, message, wParam, lParam, time, pt (Go's layout matches the C one on 32-
// and 64-bit Windows; the native test asserts the size).
type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

// requiredProcs are the exports whose results cannot tell a missing export from success
// (call reports a missing one as 0, a valid result for these). They are looked up before the
// thread makes anything.
var requiredProcs = []*windows.LazyProc{
	procMsgWaitForMultipleObjectsEx, procPeekMessageW, procDispatchMessageW, procPostThreadMessageW,
	procSetTimer, procKillTimer, procGetMessageTime,
	procRegisterClassExW, procCreateWindowExW, procDestroyWindow, procDefWindowProcW,
	procShowWindow, procSetWindowPos, procGetWindowLongW, procSetWindowLongW,
	procTrackMouseEvent, procLoadCursorW,
}

func requireProcs() error {
	for _, p := range requiredProcs {
		if err := p.Find(); err != nil {
			return fmt.Errorf("winhud: Windows lacks %s: %w", p.Name, err)
		}
	}
	return nil
}

// uiThread is the HUD's OS thread: two events (quit, and wake for the work queue), its
// windows' messages and one thread timer. Everything here runs on that thread except
// signalWake and signalQuit, which never block and never depend on the message queue having
// room.
type uiThread struct {
	quit, wake windows.Handle
	quitting   atomic.Bool
	threadID   uint32
	timerID    uintptr
	// filter, when set, sees each window message before dispatch; true consumes it.
	filter func(*msg) bool
}

// newUIThread prepares the calling goroutine's locked OS thread.
func newUIThread() (_ *uiThread, err error) {
	if err := requireProcs(); err != nil {
		return nil, err
	}
	t := &uiThread{threadID: windows.GetCurrentThreadId()}
	defer func() {
		if err != nil {
			err = errors.Join(err, t.close())
		}
	}()
	// Manual reset: once quit is set the loop sees it on every wait until it returns.
	if t.quit, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
		return nil, fmt.Errorf("winhud: create the quit event: %w", err)
	}
	// Auto reset: one wait consumes one wake; the queue wakes once per batch.
	if t.wake, err = windows.CreateEvent(nil, 0, 0, nil); err != nil {
		return nil, fmt.Errorf("winhud: create the wake event: %w", err)
	}
	return t, nil
}

func (t *uiThread) signalWake() error {
	if err := windows.SetEvent(t.wake); err != nil {
		return fmt.Errorf("winhud: signal the HUD thread: %w", err)
	}
	return nil
}

// signalQuit asks the loop to return, from any goroutine. The flag is set first, so even if
// both the event and WM_QUIT fail the loop returns within quitPoll; the error says they did.
func (t *uiThread) signalQuit() error {
	t.quitting.Store(true)
	err := windows.SetEvent(t.quit)
	if err == nil {
		return nil
	}
	// ABI: PostThreadMessageW(DWORD thread, UINT, WPARAM, LPARAM) returns BOOL.
	if r, lastErr := call(procPostThreadMessageW, uintptr(t.threadID), wmQuit, 0, 0); r == 0 {
		return errors.Join(fmt.Errorf("winhud: signal the HUD to quit: %w", err), failed("post quit to the HUD", lastErr))
	}
	return nil
}

// run waits for the quit event, the wake event or a message until quit is signalled or
// WM_QUIT arrives. A wake drains the queue (a bounded snapshot) and then handles a bounded
// batch of waiting messages too, so a steady stream of posts cannot starve input, and input
// cannot starve posts: the wake event stays set until a wait returns it. After each pass it
// calls settle.
func (t *uiThread) run(drain, settle, timer func()) error {
	handles := [2]windows.Handle{t.quit, t.wake}
	for !t.quitting.Load() {
		// ABI: MsgWaitForMultipleObjectsEx(DWORD n, const HANDLE* handles, DWORD ms, DWORD
		// wakeMask, DWORD flags) returns WAIT_OBJECT_0+i for handle i, WAIT_OBJECT_0+n for
		// input, WAIT_TIMEOUT, or WAIT_FAILED. handles is Go memory kept alive across the call.
		r, lastErr := call(procMsgWaitForMultipleObjectsEx, uintptr(len(handles)), uintptr(unsafe.Pointer(&handles[0])),
			uintptr(quitPoll/time.Millisecond), qsAllInput, mwmoInputAvailable)
		runtime.KeepAlive(&handles)
		switch r {
		case waitObject0:
			return nil
		case waitObject0 + 1:
			drain()
			fallthrough
		case waitObject0 + 2:
			quit, err := t.pump(timer)
			if err != nil {
				return err
			}
			if quit {
				return nil
			}
		case waitTimeout:
			continue
		case waitFailed:
			return failed("wait for HUD messages", lastErr)
		default:
			return fmt.Errorf("winhud: wait for HUD messages: unexpected result %#x", r)
		}
		settle()
	}
	return nil
}

// pump handles up to maxPerWake waiting messages. It reports WM_QUIT.
func (t *uiThread) pump(timer func()) (quit bool, err error) {
	var m msg
	for range maxPerWake {
		// ABI: PeekMessageW(MSG*, HWND, UINT min, UINT max, UINT remove) returns BOOL, nonzero
		// when a message was retrieved; m is Go memory kept alive across the call.
		r, _ := call(procPeekMessageW, uintptr(unsafe.Pointer(&m)), 0, 0, 0, pmRemove)
		runtime.KeepAlive(&m)
		if r == 0 {
			return false, nil
		}
		switch {
		case m.message == wmQuit:
			return true, nil
		case m.hwnd == 0 && m.message == wmTimer:
			// A thread timer. It repeats until killed; the loop wants one shot. A stale id is a
			// timer already replaced: its tick is dropped.
			if t.timerID != 0 && m.wParam == t.timerID {
				if err := t.killTimer(); err != nil {
					return false, err
				}
				timer()
			}
		case t.filter != nil && t.filter(&m):
		default:
			// ABI: DispatchMessageW(const MSG*) calls the window procedure; its result is the
			// procedure's and carries no error.
			call(procDispatchMessageW, uintptr(unsafe.Pointer(&m)))
			runtime.KeepAlive(&m)
		}
	}
	return false, nil
}

// setTimer arms the thread timer to fire once after d, replacing an armed one.
func (t *uiThread) setTimer(d time.Duration) error {
	if err := t.killTimer(); err != nil {
		return err
	}
	ms := (d + time.Millisecond - 1) / time.Millisecond
	ms = min(max(ms, 1), math.MaxInt32)
	// ABI: SetTimer(HWND NULL, UINT_PTR 0, UINT ms, TIMERPROC NULL) makes a thread timer and
	// returns its new id, 0 on failure; WM_TIMER arrives with hwnd NULL and wParam the id.
	id, lastErr := call(procSetTimer, 0, 0, uintptr(ms), 0)
	if id == 0 {
		return failed("set the HUD timer", lastErr)
	}
	t.timerID = id
	return nil
}

// killTimer disarms the timer.
func (t *uiThread) killTimer() error {
	if t.timerID == 0 {
		return nil
	}
	id := t.timerID
	t.timerID = 0
	// ABI: KillTimer(HWND NULL, UINT_PTR id) returns BOOL.
	if r, lastErr := call(procKillTimer, 0, id); r == 0 {
		return failed("stop the HUD timer", lastErr)
	}
	return nil
}

func (t *uiThread) stopTimer() error { return t.killTimer() }

// inputClock is the 64-bit uptime in milliseconds (GetTickCount64, which x/sys exposes as
// DurationSinceBoot). A message's stamp (GetMessageTime) is the low DWORD of the same count;
// the loop rebuilds its full value from this clock (stampTime).
func (t *uiThread) inputClock() uint64 { return bootMillis() }

func bootMillis() uint64 { return uint64(windows.DurationSinceBoot() / time.Millisecond) }

// messageTime is the stamp of the message being handled.
func messageTime() uint32 {
	// ABI: GetMessageTime() returns the LONG tick count of the last message retrieved.
	r, _ := call(procGetMessageTime)
	return uint32(r)
}

// close disarms the timer and closes the events. Call it on the UI thread once nothing can
// signal them: the context watcher and the pump have returned and the queue has stopped.
func (t *uiThread) close() error {
	errs := []error{t.killTimer()}
	for _, h := range []*windows.Handle{&t.wake, &t.quit} {
		if *h != 0 {
			if err := windows.CloseHandle(*h); err != nil {
				errs = append(errs, fmt.Errorf("winhud: close a HUD event: %w", err))
			}
			*h = 0
		}
	}
	return errors.Join(errs...)
}
