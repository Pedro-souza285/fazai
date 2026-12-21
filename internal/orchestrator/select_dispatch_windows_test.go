package orchestrator

// The Windows twin of select_dispatch_linux_test.go: each selected constructor runs for real
// against a missing executable inside a private profile fixture (USERPROFILE, LOCALAPPDATA,
// APPDATA, CODEX_HOME with a protected dummy auth.json), and must fail at the launch of that
// executable, not earlier on the fixture.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

func dispatchMissingExecutableOptions(t *testing.T, kind core.AgentKind, name string) (agent.Options, string) {
	t.Helper()
	root, err := winsys.MkdirPrivate(t.TempDir(), "p")
	if err != nil {
		t.Fatal(err)
	}
	dir := func(elem ...string) string {
		t.Helper()
		path, err := winsys.MkdirPrivate(root, elem...)
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	profile := dir("home")
	local := dir("home", "AppData", "Local")
	roaming := dir("home", "AppData", "Roaming")
	temp := dir("home", "AppData", "Local", "Temp")
	bin := dir("bin")
	codexHome := dir("codex-home")
	dataHome := dir("xdg-data", "opencode")
	if err := winsys.WritePrivateFile(codexHome, "auth.json", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := winsys.WritePrivateFile(dataHome, "opencode.db", []byte("dispatch fixture")); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(bin, "missing-"+name+".exe")
	opts := dispatchFailureOptions(kind, executable)
	opts.Socket = filepath.Join(root, "run", "f.sock")
	opts.Env = []string{
		"PATH=" + bin,
		"SystemRoot=" + os.Getenv("SystemRoot"),
		"USERPROFILE=" + profile,
		"USERNAME=fake",
		"LOCALAPPDATA=" + local,
		"APPDATA=" + roaming,
		"TEMP=" + temp,
		"TMP=" + temp,
		"XDG_DATA_HOME=" + filepath.Dir(dataHome),
		"CODEX_HOME=" + codexHome,
		"OPENCODE_DB=" + filepath.Join(dataHome, "opencode.db"),
	}
	return opts, executable
}

func TestStartAgentDispatchUsesSelectedConstructor(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind core.AgentKind
		cli  string
	}{
		{"empty alias normalizes to claude", "", "claude"},
		{"claude", core.AgentClaude, "claude"},
		{"codex", core.AgentCodex, "codex"},
		{"opencode", core.AgentOpenCode, "opencode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, executable := dispatchMissingExecutableOptions(t, tc.kind, tc.cli)
			sess, err := StartAgent(context.Background(), opts)
			if sess != nil {
				t.Fatalf("session interface is non-nil (%T); constructor failure returned a typed nil or process", sess)
			}
			if err == nil {
				t.Fatal("StartAgent with a missing executable succeeded")
			}
			if strings.Contains(err.Error(), opts.SessionCapability) {
				t.Fatalf("err = %v leaks the session capability", err)
			}
			if tc.kind == core.AgentCodex {
				want := "agent: Codex version probe did not complete. Run fazai doctor to check the installation."
				if err.Error() != want {
					t.Fatalf("err = %v, want Codex's redacted doctor-hint preflight failure %q", err, want)
				}
				return
			}
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("err = %v, want it to wrap the missing executable's os.ErrNotExist", err)
			}
			want := "agent: resolve agent " + executable + ":"
			if tc.kind == core.AgentOpenCode {
				want = "opencode model catalog: "
			}
			if !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), executable) {
				t.Fatalf("err = %v, want the selected constructor's missing executable failure containing %q and %q", err, want, executable)
			}
		})
	}
}
