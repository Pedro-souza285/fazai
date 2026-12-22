package win32

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

const (
	idPrefix       = "win32:"
	focusPolls     = 10
	focusPollDelay = 15 * time.Millisecond
)

// SettingsWindowClass is the window class of fazai's settings window. No agent tool may list,
// focus or read it: the agent must not change its own permissions.
const SettingsWindowClass = "fazai.settings"

// windowInfo is what Windows reports about one top-level window. The cheap fields decide whether
// the window is listed; the rest are filled only for listed windows.
type windowInfo struct {
	hwnd uintptr

	visible, cloaked, owned, shell    bool
	toolWindow, noActivate, appWindow bool
	title                             string
	minimized                         bool
	own                               bool // fazai's settings window, of this or another fazai
	pid                               uint32
	appID, output                     string
	bounds                            desktop.Rect // empty when minimized or unknown
}

// windowSystem is what Windows needs from user32 and dwmapi. The real one calls them; tests fake it.
type windowSystem interface {
	// list returns the top-level windows in z-order, top first, with the cheap fields filled
	// and the rest filled for the ones switchable accepts.
	list() ([]windowInfo, error)
	// info describes one window's cheap fields; it fails when the handle is not a window.
	info(h uintptr) (windowInfo, error)
	foreground() uintptr
	// restore un-minimizes h without waiting on its thread.
	restore(h uintptr) error
	// setForeground asks Windows to bring h to the front; Windows may refuse.
	setForeground(h uintptr)
	focusedOutput() (string, error)
}

// switchable is the Alt+Tab rule, less fazai's own settings window: visible, not cloaked (other virtual desktops, suspended Store
// apps), titled, not the desktop itself, and either forced onto the taskbar (WS_EX_APPWINDOW) or
// an unowned window that is neither a tool window nor one that refuses activation.
func switchable(w windowInfo) bool {
	if !w.visible || w.cloaked || w.shell || w.own || w.title == "" {
		return false
	}
	return w.appWindow || (!w.owned && !w.toolWindow && !w.noActivate)
}

// Windows lists and focuses top-level windows: the ones Alt+Tab would show. IDs are
// "win32:<hex HWND>".
type Windows struct {
	sys   windowSystem
	input *Input // focus nudges the foreground lock with an empty input; nil skips it
}

var _ desktop.Windows = (*Windows)(nil)

// List returns the Alt+Tab windows, top of the z-order first.
func (w *Windows) List(ctx context.Context) ([]desktop.Window, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	infos, err := w.sys.list()
	if err != nil {
		return nil, err
	}
	fg := w.sys.foreground()
	var out []desktop.Window
	for _, in := range infos {
		if !switchable(in) {
			continue
		}
		win := desktop.Window{ID: formatID(in.hwnd), AppID: in.appID, Title: in.title,
			Output: in.output, Focused: in.hwnd == fg}
		if uint64(in.pid) <= math.MaxInt { // int is 32 bits on 386
			win.PID = int(in.pid)
		}
		if !in.minimized {
			win.Bounds = in.bounds
		}
		out = append(out, win)
	}
	return out, nil
}

// Focused returns the foreground window when it is one List would show.
func (w *Windows) Focused(ctx context.Context) (desktop.Window, bool, error) {
	ws, err := w.List(ctx)
	if err != nil {
		return desktop.Window{}, false, err
	}
	for _, win := range ws {
		if win.Focused {
			return win, true, nil
		}
	}
	return desktop.Window{}, false, nil
}

// FocusedOutput returns the monitor holding the foreground window.
func (w *Windows) FocusedOutput(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return w.sys.focusedOutput()
}

// Focus restores a minimized window and brings it to the foreground. Windows lets a process take
// the foreground only in some cases; an empty input first is the documented way through the
// foreground lock, and the result is checked rather than assumed: a refusal is an error. fazai
// does not attach to the foreground thread's input, which can stall on a hung app. Only a window
// List would show can be focused: a stale ID or a hidden window fails. Nothing happens after ctx
// is done.
func (w *Windows) Focus(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	h, err := parseID(id)
	if err != nil {
		return err
	}
	in, err := w.sys.info(h)
	if err != nil {
		return fmt.Errorf("win32: window %s no longer exists: %w", id, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !switchable(in) {
		return fmt.Errorf("win32: window %s is not one fazai can focus (hidden, cloaked or a tool window)", id)
	}
	if in.minimized {
		if err := w.sys.restore(h); err != nil {
			return fmt.Errorf("win32: restore %s: %w", id, err)
		}
	}
	if w.input != nil {
		_ = w.input.nudge(ctx) // best effort: without it Windows may refuse, which is reported below
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	w.sys.setForeground(h)
	ok, err := w.waitForeground(ctx, h)
	if ok || err != nil {
		return err
	}
	return fmt.Errorf("win32: Windows did not let fazai bring %s to the front", id)
}

func (w *Windows) waitForeground(ctx context.Context, h uintptr) (bool, error) {
	for i := range focusPolls {
		if w.sys.foreground() == h {
			return true, nil
		}
		if i < focusPolls-1 {
			if err := sleep(ctx, focusPollDelay); err != nil {
				return false, err
			}
		}
	}
	return false, nil
}

func formatID(h uintptr) string { return idPrefix + strconv.FormatUint(uint64(h), 16) }

// parseID accepts only IDs formatID makes: lowercase hex, no leading zeros, a non-zero handle
// that fits a uintptr.
func parseID(id string) (uintptr, error) {
	s, ok := strings.CutPrefix(id, idPrefix)
	if !ok {
		return 0, fmt.Errorf("win32: not a Windows window id: %q", id)
	}
	v, err := strconv.ParseUint(s, 16, strconv.IntSize)
	if err != nil || v == 0 || formatID(uintptr(v)) != id {
		return 0, fmt.Errorf("win32: malformed window id: %q", id)
	}
	return uintptr(v), nil
}

// Handle returns the window handle behind a window ID from List, for other Win32 backends (UI
// Automation) that start from a window.
func Handle(id string) (uintptr, error) { return parseID(id) }
