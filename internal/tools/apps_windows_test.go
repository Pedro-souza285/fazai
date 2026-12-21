package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestWinLaunchAppProgram(t *testing.T) {
	f := useFakeWinOS(t)
	w := newWinRig(t, false)
	// The name keeps its case; matching it is the file system's business (the fake's is exact).
	want := `C:\Windows\System32\Notepad.exe`
	f.files[want] = true
	p := w.prepare(t, "launch_app", `{"app":"Notepad.EXE","label":"the editor"}`)
	if !p.Mutates || !p.RequiresTakeover || p.MandatoryApproval || p.Consequential {
		t.Fatalf("flags %+v", p)
	}
	// Prepare looks the name up but starts nothing.
	if opens, _, _ := f.calls(); len(opens) != 0 {
		t.Fatalf("Prepare opened %v", opens)
	}
	if p.Step.Title != "Launching “the editor”" || !strings.Contains(p.Step.Detail, "launch program "+want) {
		t.Fatalf("step %+v", p.Step)
	}
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if resText(t, res) != "Launched Notepad." {
		t.Fatalf("result %q", resText(t, res))
	}
	opens, _, _ := f.calls()
	if len(opens) != 1 || opens[0] != [2]string{want, w.dir} {
		t.Fatalf("opens %q", opens)
	}
}

func TestWinLaunchAppAppPathsAndStore(t *testing.T) {
	f := useFakeWinOS(t)
	w := newWinRig(t, false)
	w.run(t, "launch_app", `{"app":"msedge"}`)
	p := w.prepare(t, "launch_app", `{"app":" `+fakeCalcID+` "}`)
	if p.Step.Title != "Launching “"+fakeCalcID+"”" || !strings.Contains(p.Step.Detail, "launch Store app "+fakeCalcID) {
		t.Fatalf("step %+v", p.Step)
	}
	res, err := p.Run(context.Background())
	if err != nil || resText(t, res) != "Launched "+fakeCalcID+"." {
		t.Fatalf("%v %v", res, err)
	}
	opens, _, _ := f.calls()
	want := [][2]string{{fakeEdge, w.dir}, {`shell:AppsFolder\` + fakeCalcID, w.dir}}
	if len(opens) != 2 || opens[0] != want[0] || opens[1] != want[1] {
		t.Fatalf("opens %q", opens)
	}
}

func TestWinLaunchAppRejects(t *testing.T) {
	f := useFakeWinOS(t)
	w := newWinRig(t, false)
	for _, app := range []string{
		"", "-x", "/c", `C:\Windows\System32\cmd.exe`, `..\notepad`, "notepad.", "nul", "x.bat", "x.lnk",
		"shell:AppsFolder", "https://example.com", "%COMSPEC%", "a&b", `a"b`, "nоtepad", "notepad!",
	} {
		w.prepareErr(t, "launch_app", jsonArgs(t, map[string]any{"app": app}))
	}
	w.prepareErr(t, "launch_app", `{}`)
	w.prepareErr(t, "launch_app", `{"app":5}`)
	w.prepareErr(t, "launch_app", `{"app":"notepad","args":["/A"]}`)
	// Not installed anywhere trusted: refused at Prepare, after looking.
	err := w.prepareErr(t, "launch_app", `{"app":"nothere"}`)
	if !errors.Is(err, errLaunchNotFound) {
		t.Fatalf("err %v", err)
	}
	if opens, _, _ := f.calls(); len(opens) != 0 {
		t.Fatalf("opened %v", opens)
	}
}

// A name that resolves to another file at Run than the one the user approved runs nothing.
func TestWinLaunchAppStaleResolution(t *testing.T) {
	f := useFakeWinOS(t)
	w := newWinRig(t, false)
	p := w.prepare(t, "launch_app", `{"app":"notepad"}`)
	f.apps["notepad.exe"] = []string{`C:\Users\u\Downloads\notepad.exe`}
	f.files[`C:\Users\u\Downloads\notepad.exe`] = true
	_, err := p.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "now resolves to") || !strings.Contains(err.Error(), "nothing was started") {
		t.Fatalf("err %v", err)
	}
	delete(f.apps, "notepad.exe")
	f.files[fakeNotepad] = false
	if _, err := p.Run(context.Background()); !errors.Is(err, errLaunchNotFound) {
		t.Fatalf("removed program: %v", err)
	}
	if opens, _, _ := f.calls(); len(opens) != 0 {
		t.Fatalf("opened %v", opens)
	}
}

func TestWinLaunchResetBeforeAndDuringRun(t *testing.T) {
	f := useFakeWinOS(t)
	w := newWinRig(t, false)
	p := w.prepare(t, "launch_app", `{"app":"notepad"}`)
	w.reg.Reset()
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "reset") {
		t.Fatalf("err %v", err)
	}
	// A reset (takeover, new conversation) while the slow lookup runs still stops the launch.
	p = w.prepare(t, "launch_app", `{"app":"notepad"}`)
	f.onQuery = w.reg.Reset
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "reset") {
		t.Fatalf("err %v", err)
	}
	f.onQuery = nil
	p = w.prepare(t, "open_url", `{"url":"https://example.com"}`)
	w.reg.Reset()
	if _, err := p.Run(context.Background()); err == nil {
		t.Fatal("want a reset error")
	}
	if opens, _, _ := f.calls(); len(opens) != 0 {
		t.Fatalf("opened %v", opens)
	}
}

func TestWinOpenURL(t *testing.T) {
	for _, u := range []string{"https://example.com/a?b=c&d=e#frag", "HTTP://Example.com/ünï/%22x%22", "  https://例え.jp/  "} {
		f := useFakeWinOS(t)
		w := newWinRig(t, false)
		p := w.prepare(t, "open_url", jsonArgs(t, map[string]any{"url": u}))
		want := strings.TrimSpace(u)
		if !p.Mutates || !p.RequiresTakeover || !strings.Contains(p.Step.Detail, "open "+want) {
			t.Fatalf("%q: %+v", u, p)
		}
		res, err := p.Run(context.Background())
		if err != nil || resText(t, res) != "Opened "+want+" in the default browser." {
			t.Fatalf("%q: %v %v", u, res, err)
		}
		if opens, _, _ := f.calls(); len(opens) != 1 || opens[0] != [2]string{want, w.dir} {
			t.Fatalf("%q: opens %q", u, opens)
		}
	}
}

func TestWinOpenURLRejects(t *testing.T) {
	f := useFakeWinOS(t)
	w := newWinRig(t, false)
	for _, u := range append(append([]string(nil), badURLs...),
		`https://example.com/"--incognito`, `https://example.com/a\b`, "https://example.com/a|b", `https://ex"x.example/`) {
		w.prepareErr(t, "open_url", jsonArgs(t, map[string]any{"url": u}))
	}
	w.prepareErr(t, "open_url", `{"url":"https://a.b","browser":"x"}`)
	if opens, _, _ := f.calls(); len(opens) != 0 {
		t.Fatalf("opened %v", opens)
	}
}

func TestWinShellFailure(t *testing.T) {
	f := useFakeWinOS(t)
	w := newWinRig(t, false)
	f.open = func(context.Context, string, string) error {
		return errors.New("ShellExecute: The system cannot find the file specified.")
	}
	_, err := w.prepare(t, "open_url", `{"url":"https://example.com"}`).Run(context.Background())
	if err == nil || !strings.HasPrefix(err.Error(), "tools: open_url: ShellExecute") || !strings.HasSuffix(err.Error(), "; check that a default browser is configured") {
		t.Fatalf("err %v", err)
	}
	_, err = w.prepare(t, "launch_app", `{"app":"notepad"}`).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "tools: launch_app: ShellExecute") || !strings.Contains(err.Error(), "check that notepad is installed") {
		t.Fatalf("err %v", err)
	}
}

// What a cancel during ShellExecute reports depends on whether the shell acted: never "nothing
// happened" when it may have.
func TestWinShellCancel(t *testing.T) {
	cases := []struct {
		name string
		open func(ctx context.Context, release <-chan struct{}) error
		want string // in the error; "" means the bare cancel
	}{
		{"saw the cancel", func(ctx context.Context, _ <-chan struct{}) error { <-ctx.Done(); return ctx.Err() }, ""},
		{"opened anyway", func(ctx context.Context, _ <-chan struct{}) error { <-ctx.Done(); return nil }, "the page had already been opened"},
		{"still running", func(_ context.Context, release <-chan struct{}) error { <-release; return nil }, "the page may still open"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := useFakeWinOS(t)
			w := newWinRig(t, false)
			release, _ := newRelease(t)
			started := make(chan struct{})
			f.open = func(ctx context.Context, _, _ string) error {
				close(started)
				return c.open(ctx, release)
			}
			p := w.prepare(t, "open_url", `{"url":"https://example.com"}`)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { _, err := p.Run(ctx); done <- err }()
			waitClosed(t, started, "the call starting")
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("err %v", err)
				}
				if c.want == "" && err != context.Canceled {
					t.Fatalf("err %q, want the bare cancel", err)
				}
				if c.want != "" && !strings.Contains(err.Error(), c.want) {
					t.Fatalf("err %q, want %q", err, c.want)
				}
			case <-time.After(testWait):
				t.Fatal("Run did not return after cancel")
			}
		})
	}
}
