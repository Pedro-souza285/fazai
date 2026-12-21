//go:build linux

package orchestrator

// The constructor dispatch through a missing executable runs the real agent constructors, which
// on Linux need a tmpfs runtime dir (OpenCode and Codex keep credentials off disk) and report
// fork/exec errors; the Windows equivalent lives in select_dispatch_windows_test.go.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
)

func dispatchMemoryRoot(t *testing.T) string {
	t.Helper()
	for _, candidate := range []string{os.Getenv("XDG_RUNTIME_DIR"), "/dev/shm"} {
		if candidate == "" || !filepath.IsAbs(candidate) {
			continue
		}
		var fs unix.Statfs_t
		if err := unix.Statfs(candidate, &fs); err != nil {
			continue
		}
		if fs.Type != unix.TMPFS_MAGIC && fs.Type != unix.RAMFS_MAGIC {
			continue
		}
		root, err := os.MkdirTemp(candidate, "fazai-dispatch-test-")
		if err != nil {
			continue
		}
		if err := os.Chmod(root, 0o700); err != nil {
			_ = os.RemoveAll(root)
			continue
		}
		t.Cleanup(func() { _ = os.RemoveAll(root) })
		return root
	}
	t.Skip("no tmpfs/ramfs directory is available for constructor dispatch tests")
	return ""
}

func dispatchMissingExecutableOptions(t *testing.T, kind core.AgentKind, name string) (agent.Options, string) {
	t.Helper()
	root := t.TempDir()
	executable := filepath.Join(root, "missing-"+name)
	home := filepath.Join(root, "home")
	bin := filepath.Join(root, "bin")
	codexHome := filepath.Join(root, "codex-home")
	dataHome := filepath.Join(root, "xdg-data")
	for _, dir := range []string{home, bin, codexHome, filepath.Join(dataHome, "opencode")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sourceDB := filepath.Join(dataHome, "opencode", "opencode.db")
	if err := os.WriteFile(sourceDB, []byte("dispatch fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := dispatchFailureOptions(kind, executable)
	opts.Env = []string{
		"PATH=" + bin,
		"HOME=" + home,
		"USER=fake",
		"LANG=C.UTF-8",
		"XDG_RUNTIME_DIR=" + dispatchMemoryRoot(t),
		"XDG_DATA_HOME=" + dataHome,
		"CODEX_HOME=" + codexHome,
		"OPENCODE_DB=" + sourceDB,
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
			if tc.kind == core.AgentOpenCode {
				want := "check opencode version for model catalog: opencode model catalog: start " + executable + ": fork/exec " + executable + ":"
				if err == nil || !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), "no such file or directory") ||
					strings.Contains(err.Error(), opts.SessionCapability) {
					t.Fatalf("err = %v, want OpenCode catalog preflight missing-executable failure with the absolute path and no capability, prefix %q", err, want)
				}
				return
			}
			if tc.kind == core.AgentCodex {
				want := "agent: Codex version probe did not complete. Run fazai doctor to check the installation."
				if err == nil || err.Error() != want {
					t.Fatalf("err = %v, want Codex's redacted doctor-hint preflight failure %q", err, want)
				}
				return
			}
			want := "start Claude: fork/exec " + executable + ":"
			if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "no such file or directory") {
				t.Fatalf("err = %v, want the selected constructor's missing executable failure containing %q", err, want)
			}
		})
	}
}
