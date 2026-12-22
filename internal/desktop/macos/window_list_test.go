package macos

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/ax"
)

// fakeFocuser records what it is asked and asks confirm once, like the real one at the end.
type fakeFocuser struct {
	asked []ax.Window
	err   error
}

func (f *fakeFocuser) Focus(_ context.Context, w ax.Window, confirm func() (bool, error)) error {
	f.asked = append(f.asked, w)
	if f.err != nil {
		return f.err
	}
	ok, err := confirm()
	if err == nil && !ok {
		err = errors.New("not in front")
	}
	return err
}

func ids(ws []desktop.Window) []string {
	var out []string
	for _, w := range ws {
		out = append(out, w.ID)
	}
	return out
}

func TestList(t *testing.T) {
	f := mac()
	r := desktop.Rect{X: 100, Y: 100, W: 400, H: 300}
	menu := window(20, 100, "Menu", r)
	menu.layer = 101
	clear := window(21, 100, "Clear", r)
	clear.alpha = 0
	tiny := window(22, 100, "Tiny", desktop.Rect{W: 10, H: 10})
	other := window(23, 78, "fazai settings", r) // another fazai
	agent := window(24, 300, "Agent", r)
	f.apps[300] = appInfo{kind: appProhibited}
	untracked := window(25, 301, "", r)
	off := func(id uint32, pid int, title string, b desktop.Rect) windowRecord {
		w := window(id, pid, title, b)
		w.onScreen = false
		return w
	}
	f.apps[302] = appInfo{path: "/usr/bin/tool", kind: appAccessory}
	f.recs = append(f.recs, menu, clear, tiny, other, agent, untracked,
		off(30, 100, "minimized.txt", r), off(31, 100, "", r), off(32, 302, "Helper", r), off(33, 100, "Small", desktop.Rect{W: 50, H: 50}))
	_, w, _ := rig(t, f)
	ws, err := w.List(ctxBG)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(ws); !slices.Equal(got, []string{"mac:1", "mac:2", "mac:25", "mac:30"}) {
		t.Fatalf("%v", got)
	}
	if e := ws[0]; e.AppID != "com.example.editor" || e.Title != "notes.txt" || e.PID != 100 || e.Output != panelName || e.Focused || e.Bounds.Empty() {
		t.Fatalf("%+v", e)
	}
	if b := ws[1]; !b.Focused || b.Output != monitorName {
		t.Fatalf("%+v", b)
	}
	if u := ws[2]; u.AppID != "owner" {
		t.Fatalf("%+v", u)
	}
	if m := ws[3]; !m.Bounds.Empty() || m.Output != "" || m.Focused {
		t.Fatalf("a window that is not on screen has a place: %+v", m)
	}
}

func TestFocused(t *testing.T) {
	f := mac()
	_, w, _ := rig(t, f)
	win, ok, err := w.Focused(ctxBG)
	if err != nil || !ok || win.ID != "mac:2" {
		t.Fatalf("%+v %v %v", win, ok, err)
	}
	if o, err := w.FocusedOutput(ctxBG); o != monitorName || err != nil {
		t.Fatalf("%q %v", o, err)
	}
	// fazai in front, an application without windows, or nobody known: no guess.
	for _, front := range []int{ownPID, 78, 999, 0} {
		f.facts.front = front
		if win, ok, err := w.Focused(ctxBG); ok || err != nil {
			t.Fatalf("front %d: %+v %v", front, win, err)
		}
	}
	f.recsErr = errBoom
	if _, _, err := w.Focused(ctxBG); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
}

func TestFocus(t *testing.T) {
	f := mac()
	_, w, ff := rig(t, f)
	if err := w.Focus(ctxBG, "mac:1"); err != nil {
		t.Fatal(err)
	}
	want := ax.Window{PID: 100, Title: "notes.txt", Bounds: f.recs[1].bounds}
	if len(ff.asked) != 1 || ff.asked[0] != want {
		t.Fatalf("%+v", ff.asked)
	}
	f.recs[1].onScreen = false
	if err := w.Focus(ctxBG, "mac:1"); err == nil {
		t.Fatal("reported a window that is not on screen")
	}
	f.recs[1].onScreen = true
	if want.Hidden = true; len(ff.asked) != 2 || ff.asked[1] != want {
		t.Fatalf("%+v", ff.asked)
	}
	// A window behind another of the same application is not in front; under its own sheet it is.
	behind := window(3, 100, "behind", desktop.Rect{X: 400, Y: 400, W: 700, H: 400})
	sheet := window(4, 100, "", desktop.Rect{X: 500, Y: 420, W: 200, H: 100})
	f.recs = append(f.recs, behind)
	if err := w.Focus(ctxBG, "mac:3"); err == nil {
		t.Fatal("reported a window that stayed behind")
	}
	f.recs = []windowRecord{sheet, behind}
	if err := w.Focus(ctxBG, "mac:3"); err != nil {
		t.Fatal(err)
	}
}

func TestFocusRefused(t *testing.T) {
	for name, c := range map[string]struct {
		id     string
		change func(f *fakeSystem)
		want   error
	}{
		"own window":    {id: "mac:9"},
		"gone":          {id: "mac:404"},
		"malformed":     {id: "mac:01"},
		"zero":          {id: "mac:0"},
		"too large":     {id: "mac:4294967296"},
		"other system":  {id: "win32:1"},
		"locked":        {id: "mac:1", change: func(f *fakeSystem) { f.state.locked = true }, want: ErrLocked},
		"no permission": {id: "mac:1", change: func(f *fakeSystem) { f.allowed.Accessibility = false }, want: ErrAccessibility},
		"list fails":    {id: "mac:1", change: func(f *fakeSystem) { f.recsErr = errBoom }, want: errBoom},
	} {
		f := mac()
		if c.change != nil {
			c.change(f)
		}
		_, w, ff := rig(t, f)
		if err := w.Focus(ctxBG, c.id); err == nil || (c.want != nil && !errors.Is(err, c.want)) {
			t.Errorf("%s: %v", name, err)
		}
		if len(ff.asked) != 0 {
			t.Errorf("%s: went on to focus", name)
		}
	}
	f := mac()
	_, w, ff := rig(t, f)
	ff.err = errBoom
	if err := w.Focus(ctxBG, "mac:1"); !errors.Is(err, errBoom) {
		t.Error(err)
	}
}

func TestOwnWindows(t *testing.T) {
	own := ownID{pid: 1, path: "/opt/fazai", bundle: "io.example.fazai"}
	for _, c := range []struct {
		pid int
		a   appInfo
		own bool
	}{
		{1, appInfo{}, true}, {2, appInfo{path: "/opt/fazai"}, true}, {2, appInfo{bundle: "io.example.fazai"}, true},
		{2, appInfo{path: "/Applications/fazai.app/Contents/MacOS/Fazai"}, true},
		{2, appInfo{path: "/usr/bin/other", bundle: "com.example"}, false}, {2, appInfo{}, false},
	} {
		if own.is(c.pid, c.a) != c.own {
			t.Errorf("%+v", c)
		}
	}
	if (ownID{pid: 1}).is(2, appInfo{}) {
		t.Error("unknown applications taken for fazai")
	}
}
