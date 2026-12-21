//go:build windows

package winhud

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

var (
	procRegisterHotKey   = user32.NewProc("RegisterHotKey")
	procUnregisterHotKey = user32.NewProc("UnregisterHotKey")
)

const (
	wmMouseWheel = 0x020A
	wmHotkey     = 0x0312
	// pageKeyBase is the first shortcut's id; ids are per window, 0 to 0xBFFF for an app.
	pageKeyBase = 1
)

var _ pageKeyOps = (*hudWindow)(nil)

// registerPageKey makes k a system-wide shortcut that posts WM_HOTKEY to w. Windows refuses a
// chord another app registered.
func (w *hudWindow) registerPageKey(k pageKey) error {
	if w.hwnd == 0 {
		return errors.New("winhud: HUD window is destroyed")
	}
	if k >= pageKeys {
		return fmt.Errorf("winhud: no paging shortcut %d", k)
	}
	b := pageBindings[k]
	// ABI: RegisterHotKey(HWND, int id, UINT fsModifiers, UINT vk) returns BOOL.
	if r, lastErr := call(procRegisterHotKey, uintptr(w.hwnd), pageKeyBase+uintptr(k), uintptr(b.mods), uintptr(b.vk)); r == 0 {
		return failed("register "+b.chord, lastErr)
	}
	return nil
}

// unregisterPageKey gives k back. Destroying the window releases it too.
func (w *hudWindow) unregisterPageKey(k pageKey) error {
	if w.hwnd == 0 {
		return nil
	}
	if k >= pageKeys {
		return fmt.Errorf("winhud: no paging shortcut %d", k)
	}
	// ABI: UnregisterHotKey(HWND, int id) returns BOOL.
	r, lastErr := call(procUnregisterHotKey, uintptr(w.hwnd), pageKeyBase+uintptr(k))
	if r == 0 && !errors.Is(lastErr, windows.ERROR_HOTKEY_NOT_REGISTERED) {
		return failed("release "+pageBindings[k].chord, lastErr)
	}
	return nil
}

// pageMessage hands a shortcut or a wheel step to the loop. The wheel reaches a window that
// never has the focus only when Windows scrolls inactive windows, and then only where the
// window takes the pointer: over the buttons.
func (w *hudWindow) pageMessage(m uint32, wp uintptr) {
	switch {
	case w.in == nil:
	case m == wmHotkey:
		if wp >= pageKeyBase && wp < pageKeyBase+uintptr(pageKeys) {
			w.in(pointerPageKey, int(wp-pageKeyBase), 0, messageTime())
		}
	case m == wmMouseWheel:
		if w.role == roleInteractive && w.through {
			return
		}
		w.in(pointerWheel, wheelDelta(wp), 0, messageTime())
	}
}

// wheelDelta is GET_WHEEL_DELTA_WPARAM: positive away from the user.
func wheelDelta(wp uintptr) int { return int(int16(uint16(wp >> 16))) }
