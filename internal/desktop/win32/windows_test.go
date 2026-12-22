package win32

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// fakeWindows is a window system in memory.
type fakeWindows struct {
	wins      map[uintptr]windowInfo
	order     []uintptr
	fg        uintptr
	output    string
	allowFg   bool // setForeground succeeds
	calls     []string
	onInfo    func()
	listErr   error
	restoreEr error
}

func (f *fakeWindows) list() ([]windowInfo, error) {
	f.calls = append(f.calls, "list")
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []windowInfo
	for _, h := range f.order {
		out = append(out, f.wins[h])
	}
	return out, nil
}

func (f *fakeWindows) info(h uintptr) (windowInfo, error) {
	f.calls = append(f.calls, "info")
	if f.onInfo != nil {
		f.onInfo()
	}
	w, ok := f.wins[h]
	if !ok {
		return windowInfo{}, errors.New("not a window")
	}
	return w, nil
}

func (f *fakeWindows) foreground() uintptr { return f.fg }

func (f *fakeWindows) restore(h uintptr) error {
	f.calls = append(f.calls, "restore")
	if f.restoreEr != nil {
		return f.restoreEr
	}
	w := f.wins[h]
	w.minimized = false
	f.wins[h] = w
	return nil
}

func (f *fakeWindows) setForeground(h uintptr) {
	f.calls = append(f.calls, "setForeground")
	if f.allowFg {
		f.fg = h
	}
}

func (f *fakeWindows) focusedOutput() (string, error) { return f.output, nil }

func listedWindow(h uintptr, title string) windowInfo {
	return windowInfo{hwnd: h, visible: true, title: title, pid: 42, appID: "notepad", output: "\\\\.\\DISPLAY1",
		bounds: desktop.Rect{X: 10, Y: 20, W: 300, H: 200}}
}

func newFakeWindows(ws ...windowInfo) *fakeWindows {
	f := &fakeWindows{wins: map[uintptr]windowInfo{}}
	for _, w := range ws {
		f.wins[w.hwnd] = w
		f.order = append(f.order, w.hwnd)
	}
	return f
}

func TestParseID(t *testing.T) {
	if h, err := parseID("win32:1a2b"); err != nil || h != 0x1a2b {
		t.Fatalf("parseID = %#x, %v", h, err)
	}
	for _, bad := range []string{
		"1a2b", "win32:", "win32:zz", "win32:0", "niri:5", "win32:01a2b", "win32:1A2B", "win32:+1a",
		"win32:-1", "win32:1a2b ", " win32:1a2b", "win32:0x1a", "win32:1ffffffffffffffff", "WIN32:1a",
	} {
		if _, err := parseID(bad); err == nil {
			t.Errorf("parseID(%q) accepted", bad)
		}
	}
	for _, h := range []uintptr{1, 0x10010, 0x7fffffff} {
		if got, err := Handle(formatID(h)); err != nil || got != h {
			t.Errorf("Handle(formatID(%#x)) = %#x, %v", h, got, err)
		}
	}
}

func TestSwitchableIsTheAltTabRule(t *testing.T) {
	base := listedWindow(1, "Doc")
	cases := []struct {
		name string
		edit func(*windowInfo)
		want bool
	}{
		{"plain", func(*windowInfo) {}, true},
		{"hidden", func(w *windowInfo) { w.visible = false }, false},
		{"cloaked", func(w *windowInfo) { w.cloaked = true }, false},
		{"untitled", func(w *windowInfo) { w.title = "" }, false},
		{"desktop", func(w *windowInfo) { w.shell = true }, false},
		{"owned", func(w *windowInfo) { w.owned = true }, false},
		{"owned app window", func(w *windowInfo) { w.owned, w.appWindow = true, true }, true},
		{"tool window", func(w *windowInfo) { w.toolWindow = true }, false},
		{"no activate", func(w *windowInfo) { w.noActivate = true }, false},
		{"hidden app window", func(w *windowInfo) { w.appWindow, w.visible = true, false }, false},
	}
	for _, c := range cases {
		w := base
		c.edit(&w)
		if got := switchable(w); got != c.want {
			t.Errorf("%s: switchable = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestListShowsSwitchableWindows(t *testing.T) {
	mini := listedWindow(3, "Minimized")
	mini.minimized = true
	tool := listedWindow(4, "Palette")
	tool.toolWindow = true
	f := newFakeWindows(listedWindow(1, "Editor"), listedWindow(2, "Browser"), mini, tool)
	f.fg = 2
	ws, err := (&Windows{sys: f}).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ws) != 3 {
		t.Fatalf("listed %+v", ws)
	}
	if ws[0].ID != "win32:1" || ws[0].Title != "Editor" || ws[0].PID != 42 || ws[0].AppID != "notepad" || ws[0].Focused {
		t.Errorf("first window %+v", ws[0])
	}
	if !ws[1].Focused {
		t.Errorf("foreground window not focused: %+v", ws[1])
	}
	if !ws[2].Bounds.Empty() {
		t.Errorf("minimized window has bounds %+v", ws[2].Bounds)
	}
	fw, ok, err := (&Windows{sys: f}).Focused(context.Background())
	if err != nil || !ok || fw.ID != "win32:2" {
		t.Errorf("Focused = %+v %v %v", fw, ok, err)
	}
	f.fg = 4 // a tool window has the foreground: nothing List shows is focused
	if _, ok, err := (&Windows{sys: f}).Focused(context.Background()); ok || err != nil {
		t.Errorf("Focused with a tool window in front = %v, %v", ok, err)
	}
}

func TestListPIDNeverNegative(t *testing.T) {
	w := listedWindow(1, "Odd")
	w.pid = 0xFFFFFFFF
	ws, err := (&Windows{sys: newFakeWindows(w)}).List(context.Background())
	if err != nil || len(ws) != 1 {
		t.Fatalf("%+v %v", ws, err)
	}
	if ws[0].PID < 0 {
		t.Errorf("PID %d", ws[0].PID)
	}
}

func TestFocusRestoresAndBringsToFront(t *testing.T) {
	w := listedWindow(7, "Mail")
	w.minimized = true
	f := newFakeWindows(w)
	f.allowFg = true
	if err := (&Windows{sys: f}).Focus(context.Background(), "win32:7"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.calls, []string{"info", "restore", "setForeground"}) {
		t.Errorf("calls %v", f.calls)
	}
}

func TestFocusNudgesBeforeAsking(t *testing.T) {
	f := newFakeWindows(listedWindow(7, "Mail"))
	f.allowFg = true
	fi := newFakeInput()
	if err := (&Windows{sys: f, input: testInput(fi)}).Focus(context.Background(), "win32:7"); err != nil {
		t.Fatal(err)
	}
	all := fi.all()
	if len(all) != 1 || all[0].flags != mouseeventfMove || all[0].dx != 0 || all[0].dy != 0 {
		t.Errorf("nudge %+v, want one empty relative move", all)
	}
}

func TestFocusRefusedIsAnError(t *testing.T) {
	f := newFakeWindows(listedWindow(7, "Mail"))
	if err := (&Windows{sys: f}).Focus(context.Background(), "win32:7"); err == nil {
		t.Error("refused focus reported success")
	}
	if !slices.Equal(f.calls, []string{"info", "setForeground"}) {
		t.Errorf("calls %v", f.calls)
	}
}

func TestFocusRejectsStaleAndHiddenTargets(t *testing.T) {
	hidden := listedWindow(8, "Hidden")
	hidden.visible = false
	f := newFakeWindows(listedWindow(7, "Mail"), hidden)
	f.allowFg = true
	w := &Windows{sys: f}
	for _, id := range []string{"win32:9", "win32:8", "win32:07", "niri:7"} {
		if err := w.Focus(context.Background(), id); err == nil {
			t.Errorf("Focus(%q) accepted", id)
		}
	}
	if slices.Contains(f.calls, "setForeground") || slices.Contains(f.calls, "restore") {
		t.Errorf("acted on a bad target: %v", f.calls)
	}
}

func TestFocusedOutput(t *testing.T) {
	f := newFakeWindows()
	f.output = "\\\\.\\DISPLAY2"
	if o, err := (&Windows{sys: f}).FocusedOutput(context.Background()); err != nil || o != f.output {
		t.Errorf("FocusedOutput = %q, %v", o, err)
	}
}

func TestRegressionFocusCancelledDuringInfoHasNoSideEffects(t *testing.T) {
	w := listedWindow(7, "Mail")
	w.minimized = true
	f := newFakeWindows(w)
	f.allowFg = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onInfo = cancel
	fi := newFakeInput()
	err := (&Windows{sys: f, input: testInput(fi)}).Focus(ctx, "win32:7")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err %v, want canceled", err)
	}
	if !slices.Equal(f.calls, []string{"info"}) || len(fi.batches) != 0 {
		t.Errorf("after cancel: calls %v, input %v", f.calls, fi.batches)
	}
}

func TestRegressionFocusCancelledDuringNudgeHasNoSideEffects(t *testing.T) {
	f := newFakeWindows(listedWindow(7, "Mail"))
	f.allowFg = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fi := newFakeInput()
	fi.onSend = func([]inputEvent) { cancel() }
	err := (&Windows{sys: f, input: testInput(fi)}).Focus(ctx, "win32:7")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err %v, want canceled", err)
	}
	if slices.Contains(f.calls, "setForeground") || slices.Contains(f.calls, "restore") {
		t.Errorf("focused after cancel: %v", f.calls)
	}
}

// fazai's own settings window is never listed or focused, so the agent cannot change its own
// permissions.
func TestFazaiSettingsWindowIsOutOfReach(t *testing.T) {
	own := windowInfo{hwnd: 7, visible: true, title: "fazai settings", appWindow: true, own: true}
	if switchable(own) {
		t.Fatal("fazai's settings window is switchable")
	}
}
