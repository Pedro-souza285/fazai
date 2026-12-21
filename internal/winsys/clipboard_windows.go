package winsys

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")

	procOpenClipboard              = user32.NewProc("OpenClipboard")
	procCloseClipboard             = user32.NewProc("CloseClipboard")
	procEmptyClipboard             = user32.NewProc("EmptyClipboard")
	procGetClipboardData           = user32.NewProc("GetClipboardData")
	procSetClipboardData           = user32.NewProc("SetClipboardData")
	procIsClipboardFormatAvailable = user32.NewProc("IsClipboardFormatAvailable")
	procCreateWindowExW            = user32.NewProc("CreateWindowExW")
	procDestroyWindow              = user32.NewProc("DestroyWindow")
	procGlobalAlloc                = kernel32.NewProc("GlobalAlloc")
	procGlobalFree                 = kernel32.NewProc("GlobalFree")
	procGlobalLock                 = kernel32.NewProc("GlobalLock")
	procGlobalUnlock               = kernel32.NewProc("GlobalUnlock")
	procGlobalSize                 = kernel32.NewProc("GlobalSize")
)

const (
	gmemMoveable = 0x0002
	// hwndMessage is HWND_MESSAGE, ((HWND)-3): the parent of message-only windows.
	hwndMessage = ^uintptr(2)
)

// staticClass is the predefined "STATIC" window class: a message-only owner needs no class of
// its own.
var staticClass = [...]uint16{'S', 'T', 'A', 'T', 'I', 'C', 0}

// ReadClipboardText returns up to max UTF-8 bytes of the clipboard's Unicode text, cut between
// runes, and how many UTF-8 bytes were left out. It returns ErrClipboardEmpty when there is no
// text and ErrClipboardBusy when another program holds the clipboard past timeout.
func ReadClipboardText(timeout time.Duration, max int) (text string, dropped int64, err error) {
	return readClipboard(win32Clipboard{}, timeout, max)
}

// WriteClipboardText replaces the clipboard with text; empty text empties it. Text with a NUL,
// invalid UTF-8 or over MaxClipboardWriteBytes is refused before the clipboard is touched.
func WriteClipboardText(timeout time.Duration, text string) error {
	return writeClipboard(win32Clipboard{}, timeout, text)
}

// WriteClipboardTextContext is WriteClipboardText that gives up, leaving the clipboard untouched,
// when ctx ends before the clipboard is emptied. Once emptied, the new text is always set.
func WriteClipboardTextContext(ctx context.Context, timeout time.Duration, text string) error {
	return writeClipboardContext(ctx, win32Clipboard{}, timeout, text)
}

// win32Clipboard is the real clipboardOS.
type win32Clipboard struct{}

var _ clipboardOS = win32Clipboard{}

func (win32Clipboard) lockThread() func() {
	runtime.LockOSThread()
	return runtime.UnlockOSThread
}

func (win32Clipboard) now() time.Time        { return time.Now() }
func (win32Clipboard) sleep(d time.Duration) { time.Sleep(d) }

// lastErr returns the call's last error, or a generic one when Windows set none.
func lastErr(what string, e syscall.Errno) error {
	if e != 0 {
		return fmt.Errorf("%s: %w", what, e)
	}
	return errors.New(what + ": failed")
}

// callErr is callProc with the thread's last error, for BOOL and handle results.
//
//go:uintptrescapes
func callErr(p *windows.LazyProc, args ...uintptr) (uintptr, syscall.Errno, error) {
	if err := p.Find(); err != nil {
		return 0, 0, err
	}
	r, _, e := syscall.SyscallN(p.Addr(), args...)
	return r, e, nil
}

func (win32Clipboard) newOwner() (uintptr, func(), error) {
	var inst windows.Handle
	// The executable's module: UNCHANGED_REFCOUNT takes no reference, so there is none to free,
	// and the executable stays loaded for the process's life.
	if err := windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &inst); err != nil {
		return 0, nil, fmt.Errorf("owner window: %w", err)
	}
	// ABI: CreateWindowExW(DWORD ex, LPCWSTR class, LPCWSTR title, DWORD style, int x, y, w, h,
	// HWND parent, HMENU, HINSTANCE, LPVOID); the class name is Go memory alive for the call and
	// HWND_MESSAGE makes the window message-only: never shown, owned by this thread.
	h, e, err := callErr(procCreateWindowExW, 0, uintptr(unsafe.Pointer(&staticClass[0])), 0, 0,
		0, 0, 0, 0, hwndMessage, 0, uintptr(inst), 0)
	if err != nil {
		return 0, nil, fmt.Errorf("owner window: %w", err)
	}
	if h == 0 {
		return 0, nil, lastErr("owner window", e)
	}
	// ABI: DestroyWindow(HWND) must run on the creating thread, which the caller keeps locked.
	return h, func() { callProc(procDestroyWindow, h) }, nil
}

func (win32Clipboard) open(owner uintptr) (bool, error) {
	// ABI: OpenClipboard(HWND) returns a BOOL; failure while another program holds it is normal.
	r, err := callProc(procOpenClipboard, owner)
	return r != 0, err
}

func (win32Clipboard) close() error {
	r, e, err := callErr(procCloseClipboard)
	if err != nil {
		return err
	}
	if r == 0 {
		return lastErr("close clipboard", e)
	}
	return nil
}

func (win32Clipboard) empty() error {
	r, e, err := callErr(procEmptyClipboard)
	if err != nil {
		return err
	}
	if r == 0 {
		return lastErr("empty clipboard", e)
	}
	return nil
}

func (win32Clipboard) available(format uint32) (bool, error) {
	r, err := callProc(procIsClipboardFormatAvailable, uintptr(format))
	return r != 0, err
}

func (win32Clipboard) data(format uint32) (uintptr, error) {
	// ABI: GetClipboardData(UINT) returns a HANDLE the clipboard owns, NULL on failure.
	h, e, err := callErr(procGetClipboardData, uintptr(format))
	if err != nil {
		return 0, err
	}
	if h == 0 {
		return 0, lastErr("clipboard data", e)
	}
	return h, nil
}

func (win32Clipboard) setData(format uint32, h uintptr) error {
	// ABI: SetClipboardData(UINT, HANDLE) returns the handle on success, NULL on failure.
	r, e, err := callErr(procSetClipboardData, uintptr(format), h)
	if err != nil {
		return err
	}
	if r == 0 {
		return lastErr("set clipboard data", e)
	}
	return nil
}

func (c win32Clipboard) globalText(units []uint16) (uintptr, error) {
	if len(units) == 0 {
		return 0, errors.New("global memory: no text")
	}
	// Bounded by MaxClipboardWriteBytes+1 units, so the byte size fits a 32-bit SIZE_T.
	size := uintptr(len(units)) * 2
	// ABI: GlobalAlloc(UINT flags, SIZE_T bytes) returns an HGLOBAL or NULL.
	h, e, err := callErr(procGlobalAlloc, gmemMoveable, size)
	if err != nil {
		return 0, err
	}
	if h == 0 {
		return 0, lastErr("allocate global memory", e)
	}
	p, err := c.lock(h)
	if err != nil {
		c.free(h)
		return 0, err
	}
	// ABI: RtlMoveMemory(dst, src, n): dst is the locked block of at least size bytes, src is
	// Go memory kept alive for the call.
	_, err = callProc(procRtlMoveMemory, p, uintptr(unsafe.Pointer(&units[0])), size)
	runtime.KeepAlive(units)
	c.unlock(h)
	if err != nil {
		c.free(h)
		return 0, err
	}
	return h, nil
}

func (win32Clipboard) free(h uintptr) {
	// ABI: GlobalFree(HGLOBAL) returns NULL on success; a failure leaves nothing to recover.
	callProc(procGlobalFree, h)
}

func (win32Clipboard) size(h uintptr) (uintptr, error) {
	// ABI: GlobalSize(HGLOBAL) returns a SIZE_T, 0 on failure.
	n, e, err := callErr(procGlobalSize, h)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, lastErr("global memory size", e)
	}
	return n, nil
}

func (win32Clipboard) lock(h uintptr) (uintptr, error) {
	// ABI: GlobalLock(HGLOBAL) returns the block's address, fixed until GlobalUnlock.
	p, e, err := callErr(procGlobalLock, h)
	if err != nil {
		return 0, err
	}
	if p == 0 {
		return 0, lastErr("lock global memory", e)
	}
	return p, nil
}

func (win32Clipboard) unlock(h uintptr) {
	// GlobalUnlock returns 0 both on failure and when the lock count reaches zero; each lock here
	// is paired with one unlock, so there is nothing to check.
	callProc(procGlobalUnlock, h)
}

func (win32Clipboard) copyUnits(p uintptr, n int) ([]uint16, error) {
	return readUnits(p, n)
}
