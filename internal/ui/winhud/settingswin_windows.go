//go:build windows

package winhud

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/desktop/win32"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// The settings window: standard controls, so keyboard use and UI Automation names work as in
// any Windows dialog, in the light system colours. Windows has no documented dark mode for
// these controls.

var (
	procSendMessageW           = user32.NewProc("SendMessageW")
	procSetWindowTextW         = user32.NewProc("SetWindowTextW")
	procGetWindowTextW         = user32.NewProc("GetWindowTextW")
	procEnableWindow           = user32.NewProc("EnableWindow")
	procIsWindowEnabled        = user32.NewProc("IsWindowEnabled")
	procGetFocus               = user32.NewProc("GetFocus")
	procSetFocus               = user32.NewProc("SetFocus")
	procGetDC                  = user32.NewProc("GetDC")
	procReleaseDC              = user32.NewProc("ReleaseDC")
	procDrawTextW              = user32.NewProc("DrawTextW")
	procGetClientRect          = user32.NewProc("GetClientRect")
	procGetDpiForWindow        = user32.NewProc("GetDpiForWindow")
	procAdjustWindowRectExDpi  = user32.NewProc("AdjustWindowRectExForDpi")
	procGetSystemMetricsForDpi = user32.NewProc("GetSystemMetricsForDpi")
	procSetScrollInfo          = user32.NewProc("SetScrollInfo")
	procGetScrollInfo          = user32.NewProc("GetScrollInfo")
	procShowScrollBar          = user32.NewProc("ShowScrollBar")
	procInvalidateRect         = user32.NewProc("InvalidateRect")
	procIsIconic               = user32.NewProc("IsIconic")
	procGetNextDlgTabItem      = user32.NewProc("GetNextDlgTabItem")
	procGetClassInfoExW        = user32.NewProc("GetClassInfoExW")
	procBeginDeferWindowPos    = user32.NewProc("BeginDeferWindowPos")
	procDeferWindowPos         = user32.NewProc("DeferWindowPos")
	procEndDeferWindowPos      = user32.NewProc("EndDeferWindowPos")
	procRedrawWindow           = user32.NewProc("RedrawWindow")
)

const (
	settingsClassName = win32.SettingsWindowClass
	settingsViewClass = win32.SettingsWindowClass + ".view"

	wsChild            = 0x40000000
	wsVisible          = 0x10000000
	wsTabStop          = 0x00010000
	wsGroup            = 0x00020000
	wsVScroll          = 0x00200000
	wsClipChildren     = 0x02000000
	wsOverlappedWindow = 0x00CF0000
	wsExClientEdge     = 0x00000200
	wsExControlParent  = 0x00010000
	gwlStyle           = -16

	bsDefPushButton  = 0x0001
	bsAutoCheckBox   = 0x0003
	bsAutoRadio      = 0x0009
	bsMultiline      = 0x2000
	esAutoHScroll    = 0x0080
	esAutoVScroll    = 0x0040
	esMultiline      = 0x0004
	esReadOnly       = 0x0800
	ssNoPrefix       = 0x0080
	ssEditControl    = 0x2000
	lbsNotify        = 0x0001
	lbsHasStrings    = 0x0040
	lbsNoIntegralHgt = 0x0100

	wmActivate       = 0x0006
	wmSetFocus       = 0x0007
	wmSetRedraw      = 0x000B
	wmSize           = 0x0005
	wmCancelMode     = 0x001F
	wmGetMinMaxInfo  = 0x0024
	wmSetFont        = 0x0030
	wmCommand        = 0x0111
	wmSysCommand     = 0x0112
	wmVScroll        = 0x0115
	bmGetCheck       = 0x00F0
	bmSetCheck       = 0x00F1
	bmClick          = 0x00F5
	emSetCueBanner   = 0x1501
	lbAddString      = 0x0180
	lbResetContent   = 0x0184
	lbSetCurSel      = 0x0186
	lbGetCurSel      = 0x0188
	lbSetItemHeight  = 0x01A0
	enChange         = 0x0300
	lbnSelChange     = 1
	bnClicked        = 0
	scKeyMenu        = 0xF100
	scMouseMenu      = 0xF090
	swShowNA         = 8
	swRestoreWindow  = 9
	colorButtonFace  = 15
	sbVert           = 1
	sifAll           = 0x0017
	smCxVScroll      = 2
	dtCalcRect       = 0x0400
	dtWordBreak      = 0x0010
	dtSingleLine     = 0x0020
	dtNoPrefix       = 0x0800
	dtEditControl    = 0x2000
	swpNoCopyBits    = 0x0100
	rdwInvalidate    = 0x0001
	rdwErase         = 0x0004
	rdwAllChildren   = 0x0080
	clearTypeQuality = 5
	fontPointsBody   = 9
	fontPointsTitle  = 12
	fontWeightNormal = 400
	fontWeightTitle  = 600
)

var gwlStyleArg = int32(gwlStyle)

// scrollInfo is SCROLLINFO.
type scrollInfo struct {
	size, mask        uint32
	minimum, maximum  int32
	page              uint32
	position, tracked int32
}

// settingsView is the window and its controls: settings-thread state.
type settingsView struct {
	hwnd, body uintptr
	ctls       map[ctlID]uintptr
	ids        map[uintptr]ctlID
	kinds      map[ctlID]ctlKind

	sc                  scale
	font, titleFont     uintptr
	line, item          int
	states              map[ctlID]ctlState
	list                modelList
	layout              settingsLayout
	scroll, viewH       int
	lastFocus, revealed uintptr
	syncing             bool // controls are being set from the model: not edits
}

var (
	settingsClassMu sync.Mutex
	// One callback for the process: NewCallback slots are limited and never freed.
	settingsProc = sync.OnceValue(func() uintptr { return windows.NewCallback(settingsWndProc) })

	settingsByHandleMu sync.Mutex
	settingsByHandle   = map[uintptr]*settingsWindow{}
)

// registerSettingsClasses makes sure both classes exist now. Windows can drop them with the
// thread that registered them, so every new window looks rather than trusting an earlier one.
func registerSettingsClasses() error {
	settingsClassMu.Lock()
	defer settingsClassMu.Unlock()
	var h windows.Handle
	if err := windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &h); err != nil {
		return fmt.Errorf("winhud: find the module: %w", err)
	}
	cursor, _ := call(procLoadCursorW, 0, idcArrow)
	for _, class := range []string{settingsClassName, settingsViewClass} {
		name, err := windows.UTF16PtrFromString(class)
		if err != nil {
			return err
		}
		var have wndClassEx
		have.size = uint32(unsafe.Sizeof(have))
		// ABI: GetClassInfoExW(HINSTANCE, LPCWSTR, WNDCLASSEXW*) returns BOOL.
		found, _ := call(procGetClassInfoExW, uintptr(h), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&have)))
		runtime.KeepAlive(&have)
		if found != 0 {
			continue
		}
		wc := wndClassEx{wndProc: settingsProc(), instance: uintptr(h), cursor: cursor,
			background: colorButtonFace + 1, className: name}
		wc.size = uint32(unsafe.Sizeof(wc))
		// ABI: RegisterClassExW(const WNDCLASSEXW*) returns an ATOM, 0 on failure.
		atom, lastErr := call(procRegisterClassExW, uintptr(unsafe.Pointer(&wc)))
		runtime.KeepAlive(&wc)
		runtime.KeepAlive(name)
		if atom == 0 {
			return failed("register the settings window class", lastErr)
		}
	}
	return nil
}

// createControl makes one window. Menus of child windows are their control ids.
func createControl(ex uintptr, class, title string, style uintptr, parent, id uintptr) (uintptr, error) {
	c, err := windows.UTF16PtrFromString(class)
	if err != nil {
		return 0, err
	}
	t, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return 0, err
	}
	// ABI: CreateWindowExW; see newHUDWindow. A NULL instance finds system classes.
	var inst uintptr
	if parent == 0 || class == settingsViewClass {
		var h windows.Handle
		if err := windows.GetModuleHandleEx(0, nil, &h); err != nil {
			return 0, fmt.Errorf("winhud: find the module: %w", err)
		}
		inst = uintptr(h)
	}
	hwnd, lastErr := call(procCreateWindowExW, ex, uintptr(unsafe.Pointer(c)), uintptr(unsafe.Pointer(t)),
		style, 0, 0, 0, 0, parent, id, inst, 0)
	runtime.KeepAlive(c)
	runtime.KeepAlive(t)
	if hwnd == 0 {
		return 0, failed("create a "+class+" control", lastErr)
	}
	return hwnd, nil
}

// create makes the hidden window and its controls. Settings thread.
func (w *settingsWindow) create() (err error) {
	if w.view.hwnd != 0 {
		return nil
	}
	if err := registerSettingsClasses(); err != nil {
		return err
	}
	hwnd, err := createControl(0, settingsClassName, copybook.Text(copybook.SettingsWindowTitle),
		wsOverlappedWindow|wsClipChildren, 0, 0)
	if err != nil {
		return err
	}
	w.view = settingsView{hwnd: hwnd, ctls: map[ctlID]uintptr{}, ids: map[uintptr]ctlID{},
		kinds: map[ctlID]ctlKind{}}
	settingsByHandleMu.Lock()
	settingsByHandle[hwnd] = w
	settingsByHandleMu.Unlock()
	defer func() {
		if err != nil {
			err = errors.Join(err, w.destroy())
		}
	}()
	if w.view.body, err = createControl(wsExControlParent, settingsViewClass, "",
		wsChild|wsVisible|wsClipChildren, hwnd, 1); err != nil {
		return err
	}
	settingsByHandleMu.Lock()
	settingsByHandle[w.view.body] = w
	settingsByHandleMu.Unlock()

	specs := creationOrder(settingsControls())
	firstRadio := map[ctlID]bool{}
	for _, g := range choiceGroups() {
		firstRadio[g.first] = true
	}
	previous := kindText
	for _, s := range specs {
		var ex uintptr
		class, style := "STATIC", uintptr(wsChild|wsVisible)
		switch s.kind {
		case kindText:
			style |= ssEditControl
			if s.text == "" || !strings.Contains(s.text, "&") {
				style |= ssNoPrefix
			}
		case kindHeading:
			style |= ssNoPrefix
		case kindButton:
			class, style = "BUTTON", style|wsTabStop
			if s.id == ctlSave {
				style |= bsDefPushButton
			}
		case kindRadio:
			class, style = "BUTTON", style|bsAutoRadio
			if firstRadio[s.id] {
				style |= wsGroup | wsTabStop
			}
		case kindCheck:
			class, style = "BUTTON", style|wsTabStop|bsAutoCheckBox|bsMultiline
		case kindEdit:
			class, ex, style = "EDIT", wsExClientEdge, style|wsTabStop|esAutoHScroll
		case kindMessage:
			class, style = "EDIT", style|esMultiline|esReadOnly|esAutoVScroll|wsTabStop
		case kindList:
			class, ex = "LISTBOX", wsExClientEdge
			style |= wsTabStop | wsVScroll | lbsNotify | lbsHasStrings | lbsNoIntegralHgt
		}
		// The control after a radio group ends it.
		if previous == kindRadio && s.kind != kindRadio {
			style |= wsGroup
		}
		previous = s.kind
		parent := w.view.body
		if s.id.header() {
			parent = hwnd
		}
		c, err := createControl(ex, class, s.text, style, parent, uintptr(s.id))
		if err != nil {
			return err
		}
		w.view.ctls[s.id], w.view.ids[c], w.view.kinds[s.id] = c, s.id, s.kind
	}
	cue(w.view.ctls[ctlSearch], copybook.Text(copybook.SettingsModelSearch))
	cue(w.view.ctls[ctlLanguage], copybook.Text(copybook.SettingsLanguagePlaceholder))
	return w.place()
}

// place gives a new window its size for its monitor's DPI, centred in the work area and no
// larger than it.
func (w *settingsWindow) place() error {
	hwnd := w.view.hwnd
	if err := w.setDPI(windowDPI(hwnd)); err != nil {
		return err
	}
	m, err := monitorOf(windows.HWND(hwnd))
	if err != nil {
		return err
	}
	ow, oh := outerSize(w.view.sc, w.view.sc.dev(setWidth), w.view.sc.dev(setHeight))
	ow, oh = min(ow, m.work.w()), min(oh, m.work.h())
	x, y := m.work.x0+(m.work.w()-ow)/2, m.work.y0+(m.work.h()-oh)/2
	if r, lastErr := call(procSetWindowPos, hwnd, 0, uintptr(x), uintptr(y), uintptr(ow), uintptr(oh),
		swpNoZOrder|swpNoActivate); r == 0 {
		return failed("place the settings window", lastErr)
	}
	return nil
}

func windowDPI(hwnd uintptr) int {
	r, _ := call(procGetDpiForWindow, hwnd)
	return int(r)
}

// outerSize is the window size for a client area at sc.
func outerSize(sc scale, w, h int) (int, int) {
	r := rect{0, 0, int32(w), int32(h)}
	if ok, _ := call(procAdjustWindowRectExDpi, uintptr(unsafe.Pointer(&r)), wsOverlappedWindow, 0, 0,
		uintptr(sc.dpi)); ok == 0 {
		return w, h
	}
	runtime.KeepAlive(&r)
	return int(r.right - r.left), int(r.bottom - r.top)
}

// setDPI makes the fonts for a DPI and gives them to every control.
func (w *settingsWindow) setDPI(dpi int) error {
	sc, err := newScale(min(max(dpi, minDPI), maxDPI))
	if err != nil {
		return err
	}
	face, err := windows.UTF16PtrFromString("Segoe UI")
	if err != nil {
		return err
	}
	font := func(points, weight int) (uintptr, error) {
		px := points * sc.dpi / 72
		h, lastErr := call(procCreateFontW, uintptr(-px), 0, 0, 0, uintptr(weight), 0, 0, 0,
			defaultCharset, outTTPrecis, clipDefaultPrecis, clearTypeQuality, ffDontCare,
			uintptr(unsafe.Pointer(face)))
		runtime.KeepAlive(face)
		if h == 0 {
			return 0, failed("create a settings font", lastErr)
		}
		return h, nil
	}
	body, err := font(fontPointsBody, fontWeightNormal)
	if err != nil {
		return err
	}
	title, err := font(fontPointsTitle, fontWeightTitle)
	if err != nil {
		call(procDeleteObject, body)
		return err
	}
	old := []uintptr{w.view.font, w.view.titleFont}
	w.view.sc, w.view.font, w.view.titleFont = sc, body, title
	for id, c := range w.view.ctls {
		f := body
		if w.view.kinds[id] == kindHeading {
			f = title
		}
		sendMsg(c, wmSetFont, f, 1)
	}
	for _, f := range old {
		if f != 0 {
			call(procDeleteObject, f)
		}
	}
	w.view.line = drawnSize(w.view.ctls[ctlSave], body, "Ag", 0, dtSingleLine).h
	w.view.item = w.view.line + sc.dev(4)
	sendMsg(w.view.ctls[ctlModels], lbSetItemHeight, 0, uintptr(w.view.item))
	return nil
}

type extent struct{ w, h int }

// drawnSize is the size text takes in font, wrapped to width unless flags say one line.
func drawnSize(hwnd, font uintptr, text string, width int, flags uintptr) extent {
	u, err := windows.UTF16FromString(strings.ReplaceAll(text, "\x00", " "))
	if err != nil {
		return extent{}
	}
	dc, _ := call(procGetDC, hwnd)
	if dc == 0 {
		return extent{}
	}
	defer call(procReleaseDC, hwnd, dc)
	old, _ := call(procSelectObject, dc, font)
	defer call(procSelectObject, dc, old)
	r := rect{right: int32(width)}
	// ABI: DrawTextW(HDC, LPCWSTR, int length, RECT*, UINT) with DT_CALCRECT only measures
	// into r; -1 reads to the NUL.
	call(procDrawTextW, dc, uintptr(unsafe.Pointer(&u[0])), ^uintptr(0),
		uintptr(unsafe.Pointer(&r)), dtCalcRect|flags)
	runtime.KeepAlive(u)
	runtime.KeepAlive(&r)
	return extent{int(r.right - r.left), int(r.bottom - r.top)}
}

// settingsMeasure measures the controls' current text.
type settingsMeasure struct{ v *settingsView }

func (m settingsMeasure) font(id ctlID) uintptr {
	if m.v.kinds[id] == kindHeading {
		return m.v.titleFont
	}
	return m.v.font
}

func (m settingsMeasure) height(id ctlID, width int) int {
	flags := uintptr(dtWordBreak | dtEditControl)
	switch {
	case m.v.kinds[id] == kindMessage:
		width = max(1, width-m.v.sc.dev(8)) // the edit's own margins
		flags |= dtNoPrefix
	case m.v.states[id].setText:
		flags |= dtNoPrefix
	}
	h := drawnSize(m.v.ctls[id], m.font(id), windowTextOf(m.v.ctls[id]), width, flags).h
	return max(h, m.v.line)
}

func (m settingsMeasure) width(id ctlID) int {
	return drawnSize(m.v.ctls[id], m.font(id), windowTextOf(m.v.ctls[id]), 0, dtSingleLine).w + 1
}

func sendMsg(hwnd, m, wp, lp uintptr) uintptr {
	r, _ := call(procSendMessageW, hwnd, m, wp, lp)
	return r
}

func sendString(hwnd, m, wp uintptr, s string) uintptr {
	p, err := windows.UTF16PtrFromString(strings.ReplaceAll(s, "\x00", " "))
	if err != nil {
		return 0
	}
	r, _ := call(procSendMessageW, hwnd, m, wp, uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)
	return r
}

func cue(hwnd uintptr, text string) { sendString(hwnd, emSetCueBanner, 1, text) }

func setText(hwnd uintptr, s string) {
	p, err := windows.UTF16PtrFromString(strings.ReplaceAll(s, "\x00", " "))
	if err != nil {
		return
	}
	call(procSetWindowTextW, hwnd, uintptr(unsafe.Pointer(p)))
	runtime.KeepAlive(p)
}

func windowTextOf(hwnd uintptr) string {
	n, _ := call(procGetWindowTextLenSW, hwnd)
	if n == 0 {
		return ""
	}
	buf := make([]uint16, int(n)+1)
	call(procGetWindowTextW, hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	runtime.KeepAlive(buf)
	return windows.UTF16ToString(buf)
}

func getFocus() uintptr {
	r, _ := call(procGetFocus)
	return r
}

func setFocus(hwnd uintptr) { call(procSetFocus, hwnd) }

func styleOf(hwnd uintptr) uint32 {
	r, _ := call(procGetWindowLongW, hwnd, uintptr(gwlStyleArg))
	return uint32(r)
}

func usable(hwnd uintptr) bool {
	on, _ := call(procIsWindowEnabled, hwnd)
	return on != 0 && styleOf(hwnd)&wsVisible != 0
}

// present opens the page on the model, makes the window on first use and asks the HUD to show
// it. Settings thread.
func (w *settingsWindow) present() {
	w.model.Open()
	if err := w.create(); err != nil {
		slog.Warn("winhud: open the settings window", "err", err)
		return
	}
	w.refresh()
	w.host.present(w.view.hwnd)
}

// activate brings the shown window forward. A guard holding it hidden leaves it alone.
func (w *settingsWindow) activate() {
	hwnd := w.view.hwnd
	if hwnd == 0 || w.host.guarded() || !windows.IsWindowVisible(windows.HWND(hwnd)) {
		return
	}
	if r, _ := call(procIsIconic, hwnd); r != 0 {
		call(procShowWindow, hwnd, swRestoreWindow)
	}
	// Windows may refuse the foreground to a background process; the taskbar then flashes.
	call(procSetForegroundWindow, hwnd)
}

// refresh sets every control from the model and lays the window out. Settings thread.
func (w *settingsWindow) refresh() {
	v := &w.view
	if v.hwnd == 0 || v.syncing {
		return
	}
	v.syncing = true
	defer func() { v.syncing = false }()
	view := w.model.View()
	v.states = settingsStates(view)
	for id, st := range v.states {
		c := v.ctls[id]
		if st.setText {
			text := st.text
			if v.kinds[id] == kindMessage {
				text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "\r\n")
			}
			if windowTextOf(c) != text {
				setText(c, text)
			}
		}
		show, enable := uintptr(swShowNA), uintptr(1)
		if st.hidden {
			show = swHide
		}
		if st.disabled {
			enable = 0
		}
		call(procShowWindow, c, show)
		call(procEnableWindow, c, enable)
		if k := v.kinds[id]; k == kindRadio || k == kindCheck {
			var on uintptr
			if st.checked {
				on = 1
			}
			sendMsg(c, bmSetCheck, on, 0)
		}
	}
	w.radioTabStops()
	w.syncList(modelsOf(view))
	w.relayout()
	w.keepFocus()
}

// radioTabStops makes Tab enter a group at its checked choice.
func (w *settingsWindow) radioTabStops() {
	for _, g := range choiceGroups() {
		stop := g.first
		for i := range g.options {
			if w.view.states[g.first+ctlID(i)].checked {
				stop = g.first + ctlID(i)
			}
		}
		for i := range g.options {
			id := g.first + ctlID(i)
			c := w.view.ctls[id]
			style := styleOf(c) &^ wsTabStop
			if id == stop {
				style |= wsTabStop
			}
			call(procSetWindowLongW, c, uintptr(gwlStyleArg), uintptr(style))
		}
	}
}

// syncList rebuilds the list only when its rows change, so a repaint keeps its scroll.
func (w *settingsWindow) syncList(next modelList) {
	list := w.view.ctls[ctlModels]
	if !w.view.list.sameRows(next) {
		sendMsg(list, wmSetRedraw, 0, 0)
		sendMsg(list, lbResetContent, 0, 0)
		for _, row := range next.rows {
			sendString(list, lbAddString, 0, row)
		}
		sendMsg(list, wmSetRedraw, 1, 0)
		call(procInvalidateRect, list, 0, 1)
	}
	w.view.list = next
	if int(int32(sendMsg(list, lbGetCurSel, 0, 0))) != next.selected {
		sendMsg(list, lbSetCurSel, uintptr(next.selected), 0)
	}
}

func clientSize(hwnd uintptr) extent {
	var r rect
	call(procGetClientRect, hwnd, uintptr(unsafe.Pointer(&r)))
	runtime.KeepAlive(&r)
	return extent{int(r.right), int(r.bottom)}
}

// relayout places every control for the window's size, scrolling the body when it is taller
// than the room under the header.
func (w *settingsWindow) relayout() {
	v := &w.view
	client := clientSize(v.hwnd)
	if client.w <= 0 || v.line == 0 {
		return
	}
	hidden := func(id ctlID) bool { return v.states[id].hidden }
	m := settingsMeasure{v}
	full := layoutSettings(client.w, v.sc, v.line, v.item, hidden, m)
	body := full
	v.viewH = max(0, client.h-full.top)
	if full.content > v.viewH {
		bar, _ := call(procGetSystemMetricsForDpi, smCxVScroll, uintptr(v.sc.dpi))
		body = layoutSettings(max(1, client.w-int(bar)), v.sc, v.line, v.item, hidden, m)
	}
	v.layout = settingsLayout{rects: map[ctlID]pxRect{}, top: full.top, content: body.content}
	var header []placement
	for id, r := range full.rects {
		if id.header() {
			v.layout.rects[id] = r
			header = append(header, placement{v.ctls[id], r})
		}
	}
	for id, r := range body.rects {
		if !id.header() {
			v.layout.rects[id] = r
		}
	}
	for _, id := range []ctlID{ctlFailure, ctlNotice} {
		if r, ok := full.rects[id]; ok {
			var on uintptr
			if m.height(id, r.w()) > r.h() {
				on = 1
			}
			call(procShowScrollBar, v.ctls[id], sbVert, on)
		}
	}
	header = append(header, placement{v.body, pxRect{0, full.top, client.w, full.top + v.viewH}})
	placeAll(v.hwnd, header)
	w.scrollBody(v.scroll)
}

func move(hwnd uintptr, r pxRect) {
	call(procSetWindowPos, hwnd, 0, uintptr(r.x0), uintptr(r.y0), uintptr(r.w()), uintptr(r.h()),
		swpNoZOrder|swpNoActivate)
}

// placement is one child window's new rectangle in its parent.
type placement struct {
	hwnd uintptr
	r    pxRect
}

// placeAll moves children of parent together and then repaints parent and every child. Moved
// one at a time, a control passing over a sibling paints on it (the controls don't clip
// siblings) and copied bits outlive the layout: stale text stays on screen until something
// else repaints it.
func placeAll(parent uintptr, ps []placement) {
	const flags = swpNoZOrder | swpNoActivate | swpNoCopyBits
	// ABI: BeginDeferWindowPos(int) returns an HDWP, NULL on failure; DeferWindowPos(HDWP,
	// HWND, HWND after, int x, int y, int cx, int cy, UINT flags) returns the HDWP to use next,
	// NULL after freeing it on failure; EndDeferWindowPos(HDWP) applies them all.
	dwp, _ := call(procBeginDeferWindowPos, uintptr(len(ps)))
	for i, p := range ps {
		if dwp == 0 {
			for _, q := range ps[i:] {
				call(procSetWindowPos, q.hwnd, 0, uintptr(q.r.x0), uintptr(q.r.y0), uintptr(q.r.w()), uintptr(q.r.h()), flags)
			}
			break
		}
		dwp, _ = call(procDeferWindowPos, dwp, p.hwnd, 0, uintptr(p.r.x0), uintptr(p.r.y0),
			uintptr(p.r.w()), uintptr(p.r.h()), flags)
	}
	if dwp != 0 {
		call(procEndDeferWindowPos, dwp)
	}
	// ABI: RedrawWindow(HWND, const RECT*, HRGN, UINT flags); NULLs mean the whole window.
	call(procRedrawWindow, parent, 0, 0, rdwInvalidate|rdwErase|rdwAllChildren)
}

// scrollBody puts the body at offset pos, as near as it allows.
func (w *settingsWindow) scrollBody(pos int) {
	v := &w.view
	v.scroll = scrollTo(pos, v.layout.content, v.viewH)
	si := scrollInfo{mask: sifAll &^ 0x0010, maximum: int32(max(0, v.layout.content-1)),
		page: uint32(v.viewH), position: int32(v.scroll)}
	si.size = uint32(unsafe.Sizeof(si))
	// ABI: SetScrollInfo(HWND, int bar, const SCROLLINFO*, BOOL redraw). A page covering the
	// range hides the bar.
	call(procSetScrollInfo, v.body, sbVert, uintptr(unsafe.Pointer(&si)), 1)
	runtime.KeepAlive(&si)
	var body []placement
	for id, r := range v.layout.rects {
		if !id.header() {
			r.y0, r.y1 = r.y0-v.scroll, r.y1-v.scroll
			body = append(body, placement{v.ctls[id], r})
		}
	}
	placeAll(v.body, body)
}

func (w *settingsWindow) wheel(delta int) {
	w.scrollBody(w.view.scroll - delta*3*w.view.line/120)
}

// revealFocus scrolls a control the keyboard moved to into view.
func (w *settingsWindow) revealFocus() {
	v := &w.view
	f := getFocus()
	if f == v.revealed {
		return
	}
	v.revealed = f
	id, ok := v.ids[f]
	if !ok || id.header() {
		return
	}
	if r, ok := v.layout.rects[id]; ok {
		if pos := reveal(v.scroll, v.viewH, r); pos != v.scroll {
			w.scrollBody(pos)
		}
	}
}

// keepFocus moves the focus off a control that was just disabled or hidden.
func (w *settingsWindow) keepFocus() {
	f := getFocus()
	if _, ok := w.view.ids[f]; !ok || usable(f) {
		return
	}
	next, _ := call(procGetNextDlgTabItem, w.view.hwnd, f, 0)
	if next == 0 || next == f {
		next = w.view.hwnd
	}
	w.focusOn(next)
	w.revealFocus()
}

func (w *settingsWindow) focusAgain() {
	v := &w.view
	if !windows.IsWindowVisible(windows.HWND(v.hwnd)) {
		return
	}
	w.restoreFocus()
}

// restoreFocus puts the focus back where it was, or on the first field.
func (w *settingsWindow) restoreFocus() {
	v := &w.view
	target := v.lastFocus
	if _, ok := v.ids[target]; !ok || !usable(target) {
		target, _ = call(procGetNextDlgTabItem, v.hwnd, 0, 0)
	}
	if target != 0 {
		w.focusOn(target)
	}
}

// focusOn moves the focus for the program. An unchecked auto radio notifies BN_CLICKED when it
// gets the focus, which is not a choice: command ignores what arrives here, and a radio whose
// group moved on hands the focus to the checked one, so Enter cannot bring the old one back.
func (w *settingsWindow) focusOn(hwnd uintptr) {
	v := &w.view
	for _, g := range choiceGroups() {
		if i := int(v.ids[hwnd] - g.first); i < 0 || i >= len(g.options) {
			continue
		}
		for j := range g.options {
			if id := g.first + ctlID(j); v.states[id].checked && usable(v.ctls[id]) {
				hwnd = v.ctls[id]
			}
		}
	}
	was := v.syncing
	v.syncing = true
	defer func() { v.syncing = was }()
	setFocus(hwnd)
}

// nextControl is WM_NEXTDLGCTL, which a multiline edit sends for Tab. DefDlgProc would handle
// it, but this is not a dialog. to is a control when isHandle, else nonzero to go backwards.
func (w *settingsWindow) nextControl(to uintptr, isHandle bool) {
	next := to
	if !isHandle {
		next, _ = call(procGetNextDlgTabItem, w.view.hwnd, getFocus(), min(to, 1))
	}
	if next != 0 {
		w.focusOn(next)
		w.revealFocus()
	}
}

// click is a button, radio or checkbox being used.
func (w *settingsWindow) click(id ctlID, checked bool) {
	settingsClick(w.model, id, checked)
	w.refresh()
}

// command handles WM_COMMAND from a control.
func (w *settingsWindow) command(id ctlID, code uint32, from uintptr) {
	v := &w.view
	if v.syncing || v.ctls[id] != from {
		return
	}
	switch k := v.kinds[id]; {
	case (k == kindButton || k == kindRadio || k == kindCheck) && code == bnClicked:
		w.click(id, sendMsg(from, bmGetCheck, 0, 0) == 1)
	case k == kindEdit && code == enChange:
		settingsText(w.model, id, windowTextOf(from))
		w.refresh()
	case k == kindList && code == lbnSelChange:
		if i := int(int32(sendMsg(from, lbGetCurSel, 0, 0))); i >= 0 && i < len(v.list.ids) {
			w.model.SetModel(v.list.ids[i])
			w.refresh()
		}
	}
}

func settingsWndProc(hwnd, m, wp, lp uintptr) uintptr {
	settingsByHandleMu.Lock()
	w := settingsByHandle[hwnd]
	settingsByHandleMu.Unlock()
	if w != nil {
		if r, ok := w.message(hwnd, uint32(m), wp, lp); ok {
			return r
		}
	}
	r, _ := call(procDefWindowProcW, hwnd, m, wp, lp)
	return r
}

// minMaxInfo is MINMAXINFO.
type minMaxInfo struct{ reserved, maxSize, maxPosition, minTrack, maxTrack point }

// pointerOf reads an LPARAM Windows documents as a pointer to its own memory.
func pointerOf(lp uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&lp)) }

// message handles the window's and the body's messages; ok false hands one on.
func (w *settingsWindow) message(hwnd uintptr, m uint32, wp, lp uintptr) (uintptr, bool) {
	v := &w.view
	if m == wmNCDestroy {
		settingsByHandleMu.Lock()
		delete(settingsByHandle, hwnd)
		settingsByHandleMu.Unlock()
		return 0, false
	}
	if m == wmCommand {
		if lp != 0 {
			w.command(ctlID(uint16(wp)), uint32(uint16(wp>>16)), lp)
		}
		return 0, true
	}
	if hwnd == v.body {
		if m == wmVScroll {
			w.scrollCommand(uint16(wp))
			return 0, true
		}
		return 0, false
	}
	switch m {
	case wmSettingsGuard:
		if w.guardVisible(wp == 1) {
			return 1, true
		}
		return 0, true
	case wmNextDlgCtl:
		w.nextControl(wp, uint16(lp) != 0)
		return 0, true
	case wmClose:
		w.host.dismiss()
		return 0, true
	case wmSysCommand:
		if c := wp & 0xFFF0; c == scKeyMenu || c == scMouseMenu {
			return 0, true // no system menu: see filter
		}
	case wmContextMenu:
		return 0, true
	case wmSize:
		w.relayout()
		return 0, true
	case wmGetMinMaxInfo:
		if v.line != 0 {
			info := (*minMaxInfo)(pointerOf(lp))
			mw, mh := outerSize(v.sc, v.sc.dev(setMinWidth), v.sc.dev(setMinHeight))
			if mon, err := monitorOf(windows.HWND(hwnd)); err == nil {
				mw, mh = min(mw, mon.work.w()), min(mh, mon.work.h())
			}
			info.minTrack = point{int32(mw), int32(mh)}
			return 0, true
		}
	case wmDPIChanged:
		to := pxRectOf(*(*rect)(pointerOf(lp)))
		if err := w.setDPI(int(uint16(wp))); err != nil {
			slog.Warn("winhud: settings window DPI", "err", err)
		}
		move(hwnd, to)
		w.relayout()
		return 0, true
	case wmActivate:
		if uint16(wp) == 0 {
			if ownsFocus(hwnd) {
				v.lastFocus = getFocus()
			}
		} else {
			w.focusAgain()
		}
		return 0, true
	case wmSetFocus:
		w.focusAgain()
		return 0, true
	}
	return 0, false
}

// scrollCommand is the body's scroll bar being used.
func (w *settingsWindow) scrollCommand(code uint16) {
	v := &w.view
	pos := v.scroll
	switch code {
	case 0: // SB_LINEUP
		pos -= v.line
	case 1:
		pos += v.line
	case 2: // SB_PAGEUP
		pos -= v.viewH
	case 3:
		pos += v.viewH
	case 4, 5: // SB_THUMBPOSITION, SB_THUMBTRACK
		si := scrollInfo{mask: 0x0010}
		si.size = uint32(unsafe.Sizeof(si))
		call(procGetScrollInfo, v.body, sbVert, uintptr(unsafe.Pointer(&si)))
		runtime.KeepAlive(&si)
		pos = int(si.tracked)
	case 6:
		pos = 0
	case 7:
		pos = v.layout.content
	default:
		return
	}
	w.scrollBody(pos)
}

// destroy destroys the window and frees its fonts. Settings thread.
func (w *settingsWindow) destroy() error {
	v := w.view
	if v.hwnd == 0 {
		return nil
	}
	w.view = settingsView{}
	var errs []error
	if r, lastErr := call(procDestroyWindow, v.hwnd); r == 0 {
		errs = append(errs, failed("destroy the settings window", lastErr))
	}
	settingsByHandleMu.Lock()
	delete(settingsByHandle, v.hwnd)
	delete(settingsByHandle, v.body)
	settingsByHandleMu.Unlock()
	for _, f := range []uintptr{v.font, v.titleFont} {
		if f != 0 {
			call(procDeleteObject, f)
		}
	}
	return errors.Join(errs...)
}
