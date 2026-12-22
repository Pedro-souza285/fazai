//go:build windows

package winhud

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The settings window's input: fazai's own never reaches it, and the keyboard works as in a
// dialog.

var (
	procIsChild            = user32.NewProc("IsChild")
	procGetKeyState        = user32.NewProc("GetKeyState")
	procGetWindowTextLenSW = user32.NewProc("GetWindowTextLengthW")
)

const (
	wmKeyFirst   = 0x0100
	wmKeyDown    = 0x0100
	wmKeyUp      = 0x0101
	wmNextDlgCtl = 0x0028
	wmSysKeyDown = 0x0104
	wmKeyLast    = 0x0109
	wmNCFirst    = 0x00A0
	wmNCRDown    = 0x00A4
	wmNCRDbl     = 0x00A6
	wmNCLast     = 0x00AD
	wmRDown      = 0x0204
	wmRDbl       = 0x0206
	wmMouseLast  = 0x020E

	vkTab    = 0x09
	vkShift  = 0x10
	vkReturn = 0x0D
	vkEscape = 0x1B
	vkApps   = 0x5D
	vkF10    = 0x79
)

func isInput(m uint32) bool {
	return (m >= wmKeyFirst && m <= wmKeyLast) || (m >= wmMouseMove && m <= wmMouseLast) ||
		(m >= wmNCFirst && m <= wmNCLast)
}

// blocked reports input that may be fazai's: a pointer guard holds, or the input was queued
// before the last guard change.
func (w *settingsWindow) blocked(at uint32) bool {
	return w.host.guarded() || stampTime(bootMillis(), at) <= w.since.Load()
}

// filter sees every message of the settings thread before it is dispatched; true consumes it.
func (w *settingsWindow) filter(m *msg) bool {
	hwnd := w.view.hwnd
	if hwnd == 0 || (m.hwnd != hwnd && !isChild(hwnd, m.hwnd)) {
		return false
	}
	if isInput(m.message) {
		if w.blocked(m.time) {
			return true
		}
		switch {
		// No popup menus: a menu is a window of its own, outside every guard.
		case (m.message >= wmRDown && m.message <= wmRDbl) || (m.message >= wmNCRDown && m.message <= wmNCRDbl):
			return true
		case (m.message == wmKeyDown || m.message == wmSysKeyDown) && (m.wParam == vkApps || m.wParam == vkF10):
			return true
		case m.message == wmKeyDown && m.wParam == vkReturn:
			w.enter(m.hwnd)
			return true
		case m.message == wmKeyDown && m.wParam == vkEscape:
			w.escape(m.hwnd)
			return true
		case m.message == wmMouseWheel && m.hwnd != w.view.ctls[ctlModels]:
			w.wheel(int(int16(uint16(m.wParam >> 16))))
			return true
		}
	}
	// ABI: IsDialogMessageW(HWND, MSG*) moves the focus for Tab, arrows and mnemonics and
	// dispatches what it takes; nonzero means it did.
	r, _ := call(procIsDialogMessageW, hwnd, uintptr(unsafe.Pointer(m)))
	runtime.KeepAlive(m)
	if r == 0 {
		return false
	}
	// Only for the keyboard: scrolling on a click would move the control from under the
	// pointer before the button is released.
	if m.message >= wmKeyFirst && m.message <= wmKeyLast {
		w.revealFocus()
	}
	return true
}

// enter saves from a field, moves from the search to the list and presses a focused button.
// focus is the control the key was sent to.
func (w *settingsWindow) enter(focus uintptr) {
	id, ok := w.view.ids[focus]
	if !ok {
		return
	}
	switch w.view.kinds[id] {
	case kindButton, kindRadio, kindCheck:
		sendMsg(focus, bmClick, 0, 0)
	case kindEdit:
		if id == ctlSearch {
			setFocus(w.view.ctls[ctlModels])
			w.revealFocus()
			return
		}
		w.click(ctlSave, false)
	}
}

// escape clears a search being typed, else closes the window.
func (w *settingsWindow) escape(focus uintptr) {
	search := w.view.ctls[ctlSearch]
	if focus == search && windowTextOf(search) != "" {
		setText(search, "")
		return
	}
	w.host.dismiss()
}

func isChild(parent, child uintptr) bool {
	// ABI: IsChild(HWND parent, HWND child) returns BOOL.
	r, _ := call(procIsChild, parent, child)
	return r != 0
}

// ownsFocus reports the keyboard focus on hwnd or inside it.
func ownsFocus(hwnd uintptr) bool {
	f := getFocus()
	return f != 0 && (f == hwnd || isChild(hwnd, f))
}

// guardVisible shows or hides the window for the overlay and reports that it is confirmed. A
// hidden window must hold neither the keyboard focus nor the foreground.
func (w *settingsWindow) guardVisible(on bool) bool {
	hwnd := w.view.hwnd
	w.since.Store(bootMillis())
	if on {
		// SW_SHOWNA keeps a minimized or maximized window as it was, without activating it.
		call(procShowWindow, hwnd, swShowNA)
		return windows.IsWindowVisible(windows.HWND(hwnd))
	}
	// End any mouse capture and modal move, size or scroll loop first.
	sendMsg(hwnd, wmCancelMode, 0, 0)
	if ownsFocus(hwnd) {
		w.view.lastFocus = getFocus()
	}
	call(procShowWindow, hwnd, swHide)
	if ownsFocus(hwnd) {
		setFocus(0)
	}
	if uintptr(windows.GetForegroundWindow()) == hwnd {
		// Nothing else took over: hand the foreground to the desktop.
		call(procSetForegroundWindow, uintptr(windows.GetShellWindow()))
	}
	return !windows.IsWindowVisible(windows.HWND(hwnd)) && !ownsFocus(hwnd) &&
		uintptr(windows.GetForegroundWindow()) != hwnd
}
