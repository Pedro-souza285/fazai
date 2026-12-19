package health

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

type execCall struct {
	exe      string
	args     []string
	env      []string
	dir      string
	dirSeen  bool
	dirEmpty bool
}

type fakeCapture struct {
	calls []execCall
	fn    func(ctx context.Context, exe string, args []string, env []string, dir string) ([]byte, []byte, error)
}

func (f *fakeCapture) run(ctx context.Context, exe string, args, env []string, dir string) ([]byte, []byte, error) {
	c := execCall{
		exe: exe, args: append([]string(nil), args...),
		env: append([]string(nil), env...), dir: dir,
	}
	if ents, err := os.ReadDir(dir); err == nil {
		c.dirSeen, c.dirEmpty = true, len(ents) == 0
	}
	f.calls = append(f.calls, c)
	if f.fn != nil {
		return f.fn(ctx, exe, args, env, dir)
	}
	return nil, nil, nil
}

func envHas(env []string, key, value string) bool {
	return slices.Contains(env, key+"="+value)
}

func envContainsKey(env []string, key string) bool {
	return envValue(env, key) != "" || slices.ContainsFunc(env, func(kv string) bool {
		return strings.HasPrefix(kv, key+"=")
	})
}

func TestAgentProbeDispatchAndUnknownKind(t *testing.T) {
	for _, kind := range []core.AgentKind{"", core.AgentClaude, core.AgentCodex, core.AgentOpenCode} {
		p := AgentProbe(kind)
		if len(p.Checks) != 1 || p.Checks[0] != Claude || p.Run == nil {
			t.Fatalf("kind %q: probe %+v", kind, p)
		}
	}
	r := AgentProbe("bogus").Run(context.Background())[0]
	if r.Status != Failed || !r.Required || r.Check != Claude || r.Summary != "Unknown agent" || r.Detail != "bogus" {
		t.Fatalf("%+v", r)
	}
	hostile := AgentProbe(core.AgentKind("bad\nkind sk-ant-secret-value")).Run(context.Background())[0]
	if strings.ContainsAny(hostile.Detail, "\n\x1b") || strings.Contains(hostile.Detail, "sk-ant-secret-value") {
		t.Fatalf("unknown kind wasn't sanitized: %+v", hostile)
	}
}

func TestResultLabelIsSanitizedByChecker(t *testing.T) {
	p := Probe{Checks: []Check{Claude}, Run: func(context.Context) []Result {
		return []Result{{Check: Claude, Label: "Codex\x1b[31m\nCLI", Required: true, Status: OK, Summary: "fine"}}
	}}
	r := (&Checker{Probes: []Probe{p}}).Run(context.Background()).Results[0]
	if r.Label != "Codex CLI" || strings.ContainsAny(r.Label, "\n\x1b") {
		t.Fatalf("label not sanitized: %q", r.Label)
	}
}

func TestResultTitleFallsBackToCheckTitle(t *testing.T) {
	if got := (Result{Check: Claude}).Title(); got != "Claude Code" {
		t.Fatalf("got %q", got)
	}
	if got := (Result{Check: Claude, Label: "Codex CLI"}).Title(); got != "Codex CLI" {
		t.Fatalf("got %q", got)
	}
}

// A late OK result rebuilt by the Checker must keep the selected-agent label.
func TestCheckerLateOKKeepsResultLabel(t *testing.T) {
	p := Probe{Checks: []Check{Claude}, Run: func(ctx context.Context) []Result {
		<-ctx.Done()
		return []Result{{Check: Claude, Label: "Codex CLI", Required: true, Status: OK, Summary: "fine"}}
	}}
	ck := &Checker{Probes: []Probe{p}, PerProbe: 10 * time.Millisecond, Total: time.Second}
	r := ck.Run(context.Background()).Results[0]
	if r.Status != Failed || r.Label != "Codex CLI" || !strings.Contains(r.Summary, "Codex CLI") {
		t.Fatalf("%+v", r)
	}
}

func TestPreparePrivateDirFailsClosedWithoutVerifiedBase(t *testing.T) {
	if dir, err := preparePrivateDirIn(nil); err == nil || dir != "" || !strings.Contains(err.Error(), "no verified tmpfs/ramfs") {
		t.Fatalf("no candidates: dir=%q err=%v", dir, err)
	}
	if dir, err := preparePrivateDirIn([]string{filepath.Join(t.TempDir(), "missing")}); err == nil || dir != "" || !strings.Contains(err.Error(), "no verified tmpfs/ramfs") {
		t.Fatalf("missing base: dir=%q err=%v", dir, err)
	}
	if dir, err := preparePrivateDirIn([]string{"relative/dir"}); err == nil || dir != "" || !strings.Contains(err.Error(), "not an absolute path") {
		t.Fatalf("relative base: dir=%q err=%v", dir, err)
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if dir, err := preparePrivateDirIn([]string{file}); err == nil || dir != "" || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("file base: dir=%q err=%v", dir, err)
	}
	realDir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}
	if dir, err := preparePrivateDirIn([]string{link}); err == nil || dir != "" || !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("symlink base: dir=%q err=%v", dir, err)
	}
	unsafe := t.TempDir()
	if err := os.Chmod(unsafe, 0o777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unsafe, 0o700) })
	if dir, err := preparePrivateDirIn([]string{unsafe}); err == nil || dir != "" || !strings.Contains(err.Error(), "shared writable directory without sticky bit") {
		t.Fatalf("unsafe base: dir=%q err=%v", dir, err)
	}
}

func TestPreparePrivateDirKeepsInjectedMkdirTemp(t *testing.T) {
	dir, err := preparePrivateDir([]string{filepath.Join(t.TempDir(), "missing")}, func(string, string) (string, error) {
		return t.TempDir(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer removePrivateDir(dir)
	if !filepath.IsAbs(dir) {
		t.Fatalf("injected dir not absolute: %q", dir)
	}
}

func TestParseVersion(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"codex-cli 0.177.4\n", "0.177.4", true},
		{"2.5.0\n", "2.5.0", true},
		{"v2.5.0\n", "2.5.0", true},
		{"opencode 2.5.0-beta.1\n", "2.5.0-beta.1", true},
		{"2.2.6.1\n", "2.2.6.1", true},
		{"no version here\n", "", false},
		{"\n", "", false},
		{"\x1b[31m0.1.0\x1b[0m\n", "", false},
	}
	for _, c := range cases {
		got, ok := parseVersion([]byte(c.in))
		if ok != c.ok || got != c.want {
			t.Errorf("%q: got %q,%v want %q,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestVersionAtLeast(t *testing.T) {
	cases := []struct {
		v    string
		want bool
	}{
		{"2.2.6", true},
		{"2.2.5", false},
		{"2.10.0", true},
		{"2.5.0", true},
		{"2.2", false},
		{"2.2.6-beta", false},
		{"2.2.7-beta", false},
		{"2.2.7+meta", false},
		{"2.2.6.1", false},
		{"2.2.6+build", false},
		{"1.99.99", false},
		{"bogus", false},
		{"", false},
	}
	for _, c := range cases {
		if got := versionAtLeast(c.v, [3]int{2, 2, 6}); got != c.want {
			t.Errorf("%q: got %v want %v", c.v, got, c.want)
		}
	}
}

func writeNamedScript(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// runCapture is the shared runner for Codex/OpenCode: both streams are captured, both are
// bounded, stderr is not discarded, exit status is reported with output, and output past the cap
// is never trusted.
func TestRunCaptureStreamsAndExitStatus(t *testing.T) {
	script := writeNamedScript(t, "agent", `echo "out=$FAZAI_TEST_ONLY"; echo "err-secret" >&2; exit 3`)
	dir := t.TempDir()
	out, errOut, err := runCapture(context.Background(), script, nil,
		[]string{"FAZAI_TEST_ONLY=1", "PATH=/usr/bin:/bin"}, dir)
	var ee *ExitStatusError
	if !errors.As(err, &ee) || ee.Code != 3 {
		t.Fatalf("err %v", err)
	}
	if strings.TrimSpace(string(out)) != "out=1" || strings.TrimSpace(string(errOut)) != "err-secret" {
		t.Fatalf("out=%q errOut=%q", out, errOut)
	}
}

func TestRunCaptureBoundsStderr(t *testing.T) {
	fixture := filepath.Join(t.TempDir(), "big.txt")
	if err := os.WriteFile(fixture, []byte(strings.Repeat("y", 3*maxCapture)), 0o600); err != nil {
		t.Fatal(err)
	}
	script := writeNamedScript(t, "agent", `echo ok; cat `+fixture+` >&2`)
	out, errOut, err := runCapture(context.Background(), script, nil,
		[]string{"PATH=/usr/bin:/bin"}, t.TempDir())
	if !errors.Is(err, ErrOutputIncomplete) {
		t.Fatalf("err %v, want ErrOutputIncomplete", err)
	}
	if len(errOut) != maxCapture || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("out=%q errOut len=%d", out, len(errOut))
	}
}

func TestRunCaptureStopsAtDeadline(t *testing.T) {
	script := writeNamedScript(t, "agent", `exec sleep 30`)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err := runCapture(ctx, script, nil, []string{"PATH=/usr/bin:/bin"}, t.TempDir())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want deadline", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
}
