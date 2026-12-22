package win32

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

var (
	dwmapi = windows.NewLazySystemDLL("dwmapi.dll")

	procEnumWindows          = user32.NewProc("EnumWindows")
	procGetWindow            = user32.NewProc("GetWindow")
	procGetWindowLong        = user32.NewProc(getWindowLongName())
	procIsIconic             = user32.NewProc("IsIconic")
	procGetWindowTextLengthW = user32.NewProc("GetWindowTextLengthW")
	procGetWindowTextW       = user32.NewProc("GetWindowTextW")
	procGetWindowRect        = user32.NewProc("GetWindowRect")
	procShowWindowAsync      = user32.NewProc("ShowWindowAsync")
	procSetForegroundWindow  = user32.NewProc("SetForegroundWindow")

	procDwmGetWindowAttribute = dwmapi.NewProc("DwmGetWindowAttribute")
)

const (
	gwOwner                  = 4
	gwlExStyle               = -20
	wsExToolWindow           = 0x00000080
	wsExAppWindow            = 0x00040000
	wsExNoActivate           = 0x08000000
	dwmwaExtendedFrameBounds = 9
	dwmwaCloaked             = 14
	swRestore                = 9
	monitorNearest           = 2 // MONITOR_DEFAULTTONEAREST

	maxTitleUnits = 2048    // longer titles are cut; Alt+Tab shows far less
	maxWindows    = 1 << 14 // more top-level windows than this fails List rather than cutting it
)

// getWindowLongName is GetWindowLongPtrW, which 32-bit user32 exports only as GetWindowLongW.
func getWindowLongName() string {
	if unsafe.Sizeof(uintptr(0)) == 4 {
		return "GetWindowLongW"
	}
	return "GetWindowLongPtrW"
}

// NewWindows returns the window lister. in, when non-nil, lets Focus pass Windows' foreground
// lock the documented way: the process that sent the last input may take the foreground.
func NewWindows(in *Input) *Windows { return &Windows{sys: nativeWindows{}, input: in} }

// windowEnumeration collects one EnumWindows call's handles. The callback finds it by the token
// passed as lParam, so no Go pointer travels through Windows.
type windowEnumeration struct {
	hwnds     []uintptr
	truncated bool
}

var (
	windowEnumMu    sync.Mutex
	windowEnumNext  uintptr
	windowEnumByKey = map[uintptr]*windowEnumeration{}

	// One callback for the process: NewCallback slots are limited and never freed. EnumWindows
	// calls it synchronously on the calling thread.
	windowEnumCallback = windows.NewCallback(func(hwnd, token uintptr) uintptr {
		windowEnumMu.Lock()
		defer windowEnumMu.Unlock()
		e := windowEnumByKey[token]
		if e == nil {
			return 0 // stop: nobody is collecting
		}
		if len(e.hwnds) >= maxWindows {
			e.truncated = true
			return 0
		}
		e.hwnds = append(e.hwnds, hwnd)
		return 1
	})
)

func listTopWindows() ([]uintptr, error) {
	e := &windowEnumeration{}
	windowEnumMu.Lock()
	windowEnumNext++
	token := windowEnumNext
	windowEnumByKey[token] = e
	windowEnumMu.Unlock()
	defer func() {
		windowEnumMu.Lock()
		delete(windowEnumByKey, token)
		windowEnumMu.Unlock()
	}()
	// ABI: EnumWindows(WNDENUMPROC, LPARAM) calls the callback once per top-level window on this
	// thread before returning a BOOL; the LPARAM is a plain token, not a pointer.
	r, err := call(procEnumWindows, windowEnumCallback, token)
	windowEnumMu.Lock()
	defer windowEnumMu.Unlock()
	if e.truncated {
		return nil, fmt.Errorf("win32: list windows: more than %d top-level windows", maxWindows)
	}
	if r == 0 {
		return nil, fmt.Errorf("win32: %w", failed("EnumWindows", err))
	}
	return e.hwnds, nil
}

// windowProcs are the calls List and Focus read windows with. call reports a missing function as
// a zero result, which would read as "no owner, no style, not cloaked": they are looked up first
// so a missing one fails instead of listing windows that should be hidden.
var windowProcs = []*windows.LazyProc{
	procEnumWindows, procGetWindow, procGetWindowLong, procIsIconic, procGetWindowTextLengthW,
	procGetWindowTextW, procGetWindowRect, procShowWindowAsync, procSetForegroundWindow,
	procDwmGetWindowAttribute, procMonitorFromWindow,
}

func findWindowProcs() error {
	for _, p := range windowProcs {
		if err := p.Find(); err != nil {
			return fmt.Errorf("win32: %w", err)
		}
	}
	return nil
}

type nativeWindows struct{}

func (nativeWindows) list() ([]windowInfo, error) {
	if err := findWindowProcs(); err != nil {
		return nil, err
	}
	hwnds, err := listTopWindows()
	if err != nil {
		return nil, err
	}
	ms, err := monitors()
	if err != nil {
		return nil, err
	}
	out := make([]windowInfo, 0, len(hwnds))
	for _, h := range hwnds {
		in, err := cheapInfo(h)
		if err != nil {
			continue // closed while listing, or unreadable: never listed
		}
		if switchable(in) {
			fullInfo(&in, ms)
		}
		out = append(out, in)
	}
	return out, nil
}

func (nativeWindows) info(h uintptr) (windowInfo, error) {
	if err := findWindowProcs(); err != nil {
		return windowInfo{}, err
	}
	return cheapInfo(h)
}

// cheapInfo reads what the Alt+Tab rule needs. None of these calls waits on the window's thread.
// A handle that stops being a window while it is read fails: its zero answers would otherwise
// read as an unowned, uncloaked window. Callers have looked up windowProcs.
func cheapInfo(h uintptr) (windowInfo, error) {
	hw := windows.HWND(h)
	if !windows.IsWindow(hw) {
		return windowInfo{}, errors.New("not a window")
	}
	in := windowInfo{hwnd: h, visible: windows.IsWindowVisible(hw), shell: hw == windows.GetShellWindow()}
	// ABI: GetWindow(HWND, UINT) returns an HWND, 0 when there is none.
	owner, _ := call(procGetWindow, h, gwOwner)
	in.owned = owner != 0
	// ABI: GetWindowLongPtrW(HWND, int index) returns a LONG_PTR; the negative index passes
	// sign-extended. Only the low 32 style bits are meaningful.
	ex, _ := call(procGetWindowLong, h, signedArg(gwlExStyle))
	in.toolWindow = ex&wsExToolWindow != 0
	in.appWindow = ex&wsExAppWindow != 0
	in.noActivate = ex&wsExNoActivate != 0
	var cloaked uint32
	// ABI: DwmGetWindowAttribute(HWND, DWORD, PVOID, DWORD size) writes size bytes (a DWORD for
	// DWMWA_CLOAKED) and returns an HRESULT, 0 on success; cloaked is Go memory alive for the call.
	hr, _ := call(procDwmGetWindowAttribute, h, dwmwaCloaked, uintptr(unsafe.Pointer(&cloaked)), unsafe.Sizeof(cloaked))
	runtime.KeepAlive(&cloaked)
	if int32(uint32(hr)) != 0 {
		return windowInfo{}, fmt.Errorf("win32: read whether window %#x is cloaked: HRESULT %#x", h, uint32(hr))
	}
	in.cloaked = cloaked != 0
	// ABI: IsIconic(HWND) returns a BOOL.
	iconic, _ := call(procIsIconic, h)
	in.minimized = iconic != 0
	in.title = windowText(h)
	// A class that cannot be read fails the window, which keeps it unlisted rather than
	// taking it for someone else's.
	class := make([]uint16, 257) // a class name is at most 256 characters
	n, err := windows.GetClassName(hw, &class[0], int32(len(class)))
	if err != nil {
		return windowInfo{}, fmt.Errorf("win32: read the class of window %#x: %w", h, err)
	}
	in.own = windows.UTF16ToString(class[:n]) == SettingsWindowClass
	if !windows.IsWindow(hw) {
		return windowInfo{}, errors.New("not a window")
	}
	return in, nil
}

// fullInfo adds the process, monitor and bounds of a listed window.
func fullInfo(in *windowInfo, ms []monitor) {
	hw := windows.HWND(in.hwnd)
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(hw, &pid); err == nil {
		in.pid = pid
		in.appID = processName(pid)
	}
	// ABI: MonitorFromWindow(HWND, DWORD flags) returns an HMONITOR.
	if hm, _ := call(procMonitorFromWindow, in.hwnd, monitorNearest); hm != 0 {
		for _, m := range ms {
			if m.handle == hm {
				in.output = m.out.Name
			}
		}
	}
	if !in.minimized {
		in.bounds, _ = windowBounds(in.hwnd)
	}
}

// windowBounds prefers DWM's frame bounds, which leave out the invisible resize borders, over the
// window rectangle.
func windowBounds(h uintptr) (desktop.Rect, bool) {
	var r rect
	// ABI: DwmGetWindowAttribute writes a RECT (four LONGs) for DWMWA_EXTENDED_FRAME_BOUNDS and
	// returns an HRESULT; r is Go memory alive for the call.
	hr, _ := call(procDwmGetWindowAttribute, h, dwmwaExtendedFrameBounds, uintptr(unsafe.Pointer(&r)), unsafe.Sizeof(r))
	runtime.KeepAlive(&r)
	if hr != 0 {
		// ABI: GetWindowRect(HWND, LPRECT) writes a RECT and returns a BOOL; r stays alive.
		ok, _ := call(procGetWindowRect, h, uintptr(unsafe.Pointer(&r)))
		runtime.KeepAlive(&r)
		if ok == 0 {
			return desktop.Rect{}, false
		}
	}
	if r.Right <= r.Left || r.Bottom <= r.Top {
		return desktop.Rect{}, false
	}
	return desktop.Rect{X: float64(r.Left), Y: float64(r.Top),
		W: float64(int64(r.Right) - int64(r.Left)), H: float64(int64(r.Bottom) - int64(r.Top))}, true
}

func signedArg(v int32) uintptr { return uintptr(v) }

// windowText reads at most maxTitleUnits of the title. For another process's window Windows
// copies its stored caption without sending WM_GETTEXT, so a hung app cannot block the list.
func windowText(h uintptr) string {
	// ABI: GetWindowTextLengthW(HWND) returns an int length in UTF-16 units, 0 when empty.
	n, _ := call(procGetWindowTextLengthW, h)
	units := int(int32(uint32(n)))
	if units <= 0 {
		return ""
	}
	buf := make([]uint16, min(units, maxTitleUnits)+1)
	// ABI: GetWindowTextW(HWND, LPWSTR, int max) writes at most max units including the NUL and
	// returns the count without it; buf is Go heap memory alive for the call.
	got, _ := call(procGetWindowTextW, h, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	runtime.KeepAlive(buf)
	c := int(int32(uint32(got)))
	if c <= 0 || c >= len(buf) {
		return ""
	}
	return windows.UTF16ToString(buf[:c])
}

// processName is the executable's base name without ".exe", the closest thing to an app ID every
// window has ("msedge", "notepad", "Code"). Store apps report their frame host.
func processName(pid uint32) string {
	if pid == 0 {
		return ""
	}
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(p)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(p, 0, &buf[0], &n); err != nil || int(n) > len(buf) {
		return ""
	}
	base := filepath.Base(windows.UTF16ToString(buf[:n]))
	return strings.TrimSuffix(base, filepath.Ext(base))
}

func (nativeWindows) foreground() uintptr { return uintptr(windows.GetForegroundWindow()) }

func (nativeWindows) restore(h uintptr) error {
	// ABI: ShowWindowAsync(HWND, int) posts the request and returns a BOOL; it never waits on the
	// window's thread, so a hung app cannot block fazai.
	if r, err := call(procShowWindowAsync, h, swRestore); r == 0 {
		return fmt.Errorf("win32: %w", failed("ShowWindowAsync", err))
	}
	return nil
}

func (nativeWindows) setForeground(h uintptr) {
	// ABI: SetForegroundWindow(HWND) returns a BOOL; the caller checks the foreground instead.
	_, _ = call(procSetForegroundWindow, h)
}

func (nativeWindows) focusedOutput() (string, error) {
	fg := uintptr(windows.GetForegroundWindow())
	if fg == 0 {
		return "", nil
	}
	ms, err := monitors()
	if err != nil {
		return "", err
	}
	hm, _ := call(procMonitorFromWindow, fg, monitorNearest)
	for _, m := range ms {
		if m.handle == hm {
			return m.out.Name, nil
		}
	}
	return "", nil
}
