package agent

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

// codexAuthWinFixture is a user Codex home with a private dummy login and a private session
// home, both under private fixture children of the test's temp folder.
type codexAuthWinFixture struct {
	srcHome, src string
	priv         *privateDir
	codexHome    string
	lad          string
}

func newCodexAuthWinFixture(t *testing.T) *codexAuthWinFixture {
	t.Helper()
	base := t.TempDir()
	srcHome, err := winsys.MkdirPrivate(base, "user", ".codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := winsys.WritePrivateFile(srcHome, "auth.json", testAuthOriginal); err != nil {
		t.Fatal(err)
	}
	lad := filepath.Join(base, "lad")
	if err := os.Mkdir(lad, 0o700); err != nil {
		t.Fatal(err)
	}
	priv, err := newPrivateDirIn([]string{lad}, "fazai-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = priv.remove() })
	codexHome, err := priv.mkdir("codex")
	if err != nil {
		t.Fatal(err)
	}
	return &codexAuthWinFixture{srcHome: srcHome, src: filepath.Join(srcHome, "auth.json"), priv: priv, codexHome: codexHome, lad: lad}
}

func (f *codexAuthWinFixture) copyPath() string { return filepath.Join(f.codexHome, "auth.json") }

func (f *codexAuthWinFixture) link(t *testing.T) *CodexLogin {
	t.Helper()
	login, err := LinkCodexLogin([]string{"CODEX_HOME=" + f.srcHome}, f.codexHome)
	if err != nil {
		t.Fatalf("LinkCodexLogin: %v", err)
	}
	return login
}

func requireFileBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s = %q, want %q", path, got, want)
	}
}

func TestCodexLoginWindowsCopiesPrivately(t *testing.T) {
	f := newCodexAuthWinFixture(t)
	login := f.link(t)
	requireFileBytes(t, f.copyPath(), testAuthOriginal)
	if err := winsys.VerifyPrivate(f.copyPath()); err != nil {
		t.Fatalf("private copy is not private: %v", err)
	}
	if st, err := os.Lstat(f.copyPath()); err != nil || !st.Mode().IsRegular() {
		t.Fatalf("private copy = %v, %v; want a regular file", st, err)
	}
	if err := login.Finish(); err != nil {
		t.Fatal(err)
	}
}

func TestCodexLoginWindowsUnchangedWritesNothing(t *testing.T) {
	f := newCodexAuthWinFixture(t)
	before, err := os.Stat(f.src)
	if err != nil {
		t.Fatal(err)
	}
	login := f.link(t)
	if err := login.Finish(); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	after, err := os.Stat(f.src)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("an unchanged login replaced the user's file")
	}
	requireFileBytes(t, f.src, testAuthOriginal)
}

func TestCodexLoginWindowsWritesBackRefreshKeepingACL(t *testing.T) {
	f := newCodexAuthWinFixture(t)
	// A private but non-default DACL: user, SYSTEM and Administrators. It must survive.
	setTestDACL(t, f.src, "D:P(A;;FA;;;"+testUserSID(t)+")(A;;FA;;;SY)(A;;FA;;;BA)")
	daclBefore := testDACLString(t, f.src)
	login := f.link(t)
	// Codex rotates the refresh token in its private copy.
	if err := winsys.WritePrivateFile(f.codexHome, "auth.json", testAuthRefresh); err != nil {
		t.Fatal(err)
	}
	if err := login.Finish(); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	requireFileBytes(t, f.src, testAuthRefresh)
	if got := testDACLString(t, f.src); got != daclBefore {
		t.Fatalf("source DACL = %s, want %s", got, daclBefore)
	}
	if err := login.Finish(); err != nil {
		t.Fatalf("second Finish: %v", err)
	}
	requireFileBytes(t, f.src, testAuthRefresh)
}

func TestCodexLoginWindowsUserEditWins(t *testing.T) {
	logs := captureCodexAuthLog(t)
	f := newCodexAuthWinFixture(t)
	login := f.link(t)
	if err := winsys.WritePrivateFile(f.srcHome, "auth.json", testAuthUserEdit); err != nil {
		t.Fatal(err)
	}
	if err := winsys.WritePrivateFile(f.codexHome, "auth.json", testAuthRefresh); err != nil {
		t.Fatal(err)
	}
	if err := login.Finish(); err != nil {
		t.Fatalf("Finish = %v, want nil: the user's edit wins", err)
	}
	requireFileBytes(t, f.src, testAuthUserEdit)
	if len(*logs) != 1 {
		t.Fatalf("log lines = %q, want one conflict line", *logs)
	}
	requireNoLoginData(t, "conflict log", (*logs)[0])
}

func TestCodexLoginWindowsReplacementFailure(t *testing.T) {
	f := newCodexAuthWinFixture(t)
	login := f.link(t)
	if err := winsys.WritePrivateFile(f.codexHome, "auth.json", testAuthRefresh); err != nil {
		t.Fatal(err)
	}
	// The user's file became readable by everyone after the copy: winsys refuses to replace a
	// file that isn't private, and the file must be left exactly as it is.
	broadenTestDACL(t, f.src)
	err := login.Finish()
	if err == nil || !strings.Contains(err.Error(), "couldn't save the refreshed Codex login") {
		t.Fatalf("Finish = %v, want a save failure", err)
	}
	requireNoLoginData(t, "error", err.Error())
	requireFileBytes(t, f.src, testAuthOriginal)
}

func TestCodexLoginWindowsMissingOrCorruptCopy(t *testing.T) {
	for name, mutate := range map[string]func(f *codexAuthWinFixture) error{
		"missing": func(f *codexAuthWinFixture) error { return os.Remove(f.copyPath()) },
		"corrupt": func(f *codexAuthWinFixture) error {
			return winsys.WritePrivateFile(f.codexHome, "auth.json", []byte(`{"tokens":`))
		},
		"empty": func(f *codexAuthWinFixture) error { return winsys.WritePrivateFile(f.codexHome, "auth.json", nil) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newCodexAuthWinFixture(t)
			login := f.link(t)
			if err := mutate(f); err != nil {
				t.Fatal(err)
			}
			err := login.Finish()
			if err == nil || !strings.Contains(err.Error(), "your Codex login file was left unchanged") {
				t.Fatalf("Finish = %v, want a clear refusal", err)
			}
			requireNoLoginData(t, "error", err.Error())
			requireFileBytes(t, f.src, testAuthOriginal)
		})
	}
}

func TestCodexLoginWindowsRefusesUnsafeSource(t *testing.T) {
	t.Run("readable by others", func(t *testing.T) {
		f := newCodexAuthWinFixture(t)
		broadenTestDACL(t, f.src)
		if _, err := LinkCodexLogin([]string{"CODEX_HOME=" + f.srcHome}, f.codexHome); err == nil {
			t.Fatal("a login readable by other accounts was copied")
		}
		if _, err := os.Lstat(f.copyPath()); !os.IsNotExist(err) {
			t.Fatalf("private copy exists after a refusal: %v", err)
		}
	})
	t.Run("not a JSON object", func(t *testing.T) {
		f := newCodexAuthWinFixture(t)
		if err := winsys.WritePrivateFile(f.srcHome, "auth.json", []byte(`["dummy-refresh-original"]`)); err != nil {
			t.Fatal(err)
		}
		_, err := LinkCodexLogin([]string{"CODEX_HOME=" + f.srcHome}, f.codexHome)
		if err == nil {
			t.Fatal("an invalid login was copied")
		}
		requireNoLoginData(t, "error", err.Error())
		if _, err := os.Lstat(f.copyPath()); !os.IsNotExist(err) {
			t.Fatalf("private copy exists after a refusal: %v", err)
		}
	})
	t.Run("too large", func(t *testing.T) {
		f := newCodexAuthWinFixture(t)
		big := append(append([]byte(`{"a":"`), bytes.Repeat([]byte("x"), codexAuthMaxBytes)...), `"}`...)
		if err := winsys.WritePrivateFile(f.srcHome, "auth.json", big); err != nil {
			t.Fatal(err)
		}
		if _, err := LinkCodexLogin([]string{"CODEX_HOME=" + f.srcHome}, f.codexHome); err == nil {
			t.Fatal("an oversized login was copied")
		}
	})
}

// codexLaunchWinOptions adds dummy (never run) codex.exe and fazai.exe files.
func codexLaunchWinOptions(t *testing.T, f *codexAuthWinFixture) Options {
	t.Helper()
	bin, err := winsys.MkdirPrivate(t.TempDir(), "bin")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"codex.exe", "fazai.exe"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("MZ"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return Options{
		Kind:              core.AgentCodex,
		MCPExecutable:     filepath.Join(bin, "fazai.exe"),
		Socket:            `C:\fixture\fazai.sock`,
		SessionCapability: "dummy-capability",
		Env:               []string{"Path=" + bin, "LOCALAPPDATA=" + f.lad, "CODEX_HOME=" + f.srcHome},
	}
}

func TestPrepareCodexLaunchWindowsWritesBackThenRemovesTree(t *testing.T) {
	f := newCodexAuthWinFixture(t)
	spec, err := prepareCodexLaunch(codexLaunchWinOptions(t, f))
	if err != nil {
		t.Fatalf("prepareCodexLaunch: %v", err)
	}
	if !strings.EqualFold(filepath.Base(spec.exe), "codex.exe") || len(spec.lead) != 0 {
		t.Fatalf("exe = %s, lead = %q", spec.exe, spec.lead)
	}
	env := map[string]string{}
	for _, kv := range spec.env {
		k, v, _ := strings.Cut(kv, "=")
		env[strings.ToUpper(k)] = v
	}
	codexHome := env["CODEX_HOME"]
	root := filepath.Dir(codexHome)
	if !strings.HasPrefix(strings.ToLower(root), strings.ToLower(filepath.Join(f.lad, "fazai", "private"))) {
		t.Fatalf("CODEX_HOME %s is not under the private parent", codexHome)
	}
	for _, p := range []string{root, spec.cwd, codexHome, filepath.Join(codexHome, "config.toml"), filepath.Join(codexHome, "auth.json")} {
		if err := winsys.VerifyPrivate(p); err != nil {
			t.Fatalf("%s is not private: %v", p, err)
		}
	}
	if entries, err := os.ReadDir(spec.cwd); err != nil || len(entries) != 0 {
		t.Fatalf("cwd entries = %v, %v; want empty", entries, err)
	}
	if err := winsys.WritePrivateFile(codexHome, "auth.json", testAuthRefresh); err != nil {
		t.Fatal(err)
	}
	if err := spec.cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	requireFileBytes(t, f.src, testAuthRefresh)
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("private tree survived cleanup: %v", err)
	}
	if err := spec.cleanup(); err != nil {
		t.Fatalf("second cleanup: %v", err)
	}
}

func TestPrepareCodexLaunchWindowsCleanupReportsWriteBackFailure(t *testing.T) {
	f := newCodexAuthWinFixture(t)
	spec, err := prepareCodexLaunch(codexLaunchWinOptions(t, f))
	if err != nil {
		t.Fatalf("prepareCodexLaunch: %v", err)
	}
	codexHome := ""
	for _, kv := range spec.env {
		if k, v, _ := strings.Cut(kv, "="); strings.EqualFold(k, "CODEX_HOME") {
			codexHome = v
		}
	}
	if err := winsys.WritePrivateFile(codexHome, "auth.json", testAuthRefresh); err != nil {
		t.Fatal(err)
	}
	broadenTestDACL(t, f.src)
	err = spec.cleanup()
	if err == nil || !strings.Contains(err.Error(), "couldn't save the refreshed Codex login") {
		t.Fatalf("cleanup = %v, want the write-back failure", err)
	}
	// The private tree is still removed: a failed write-back never keeps private state around.
	if _, err := os.Lstat(filepath.Dir(codexHome)); !os.IsNotExist(err) {
		t.Fatalf("private tree survived a failed write-back: %v", err)
	}
}

func TestPrepareCodexLaunchWindowsMissingExecutableUsesDoctorHint(t *testing.T) {
	f := newCodexAuthWinFixture(t)
	for name, exe := range map[string]string{
		"not on PATH":   "",
		"explicit path": filepath.Join(t.TempDir(), "codex.exe"),
	} {
		t.Run(name, func(t *testing.T) {
			opts := codexLaunchWinOptions(t, f)
			opts.Env = []string{"Path=" + t.TempDir(), "LOCALAPPDATA=" + f.lad, "CODEX_HOME=" + f.srcHome}
			opts.Executable = exe
			_, err := prepareCodexLaunch(opts)
			want := "agent: Codex version probe did not complete. Run fazai doctor to check the installation."
			if err == nil || err.Error() != want {
				t.Fatalf("prepareCodexLaunch = %v, want %q", err, want)
			}
		})
	}
	// Health keeps the resolver's own wrapped error.
	if _, err := ResolveCodexCommand("", []string{"Path=" + t.TempDir()}); !errors.Is(err, fs.ErrNotExist) || strings.Contains(err.Error(), "Run fazai doctor") {
		t.Fatalf("ResolveCodexCommand = %v, want a wrapped not-exist error", err)
	}
	// A present but unsupported program keeps its own diagnostic.
	odd := filepath.Join(t.TempDir(), "codex.bat")
	if err := os.WriteFile(odd, []byte("@echo off"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := codexLaunchWinOptions(t, f)
	opts.Executable = odd
	if _, err := prepareCodexLaunch(opts); err == nil || strings.Contains(err.Error(), "Run fazai doctor") {
		t.Fatalf("unsupported program = %v, want the resolver's diagnostic", err)
	}
}

func TestCodexAuthSourceWindowsRejectsUnsafeHomesBeforeDisk(t *testing.T) {
	for _, env := range [][]string{
		{`CODEX_HOME=relative\codex`},
		{`CODEX_HOME=\\server\share\codex`},
		{`CODEX_HOME=\\?\C:\codex`},
		{`CODEX_HOME=C:\Users\..\codex`},
		{`USERPROFILE=\\server\share\user`},
		{`UserProfile=relative`},
	} {
		_, err := CodexAuthSource(env)
		if err == nil || errors.Is(err, ErrCodexNotLoggedIn) || !strings.Contains(err.Error(), "isn't a usable local folder path") {
			t.Errorf("CodexAuthSource(%q) = %v, want the path refused", env, err)
		}
	}
}

// A Codex home reached through a reparse point is refused. The junction case needs no privilege,
// so it always runs; the symlink case runs only where the account may create symlinks.
func TestCodexAuthSourceWindowsRefusesLinkedHome(t *testing.T) {
	t.Run("junction", func(t *testing.T) {
		f := newCodexAuthWinFixture(t)
		linked := filepath.Join(t.TempDir(), "linked-codex")
		openCodeJunctionForTest(t, linked, f.srcHome)
		requireLinkedCodexHomeRefused(t, f, linked)
	})
	t.Run("symlink", func(t *testing.T) {
		f := newCodexAuthWinFixture(t)
		linked := filepath.Join(t.TempDir(), "linked-codex")
		if err := os.Symlink(f.srcHome, linked); err != nil {
			if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
				t.Skipf("this account may not create symlinks: %v", err)
			}
			t.Fatalf("create directory symlink: %v", err)
		}
		requireLinkedCodexHomeRefused(t, f, linked)
	})
}

// requireLinkedCodexHomeRefused checks that both the lookup and the copy-in refuse linked as a
// Codex home with the plain-folder check, that the link's target is left exactly as it was, and,
// as a positive control, that the same unlinked home is accepted and copied.
func requireLinkedCodexHomeRefused(t *testing.T, f *codexAuthWinFixture, linked string) {
	t.Helper()
	const refusal = "is not a plain folder"
	daclBefore := testDACLString(t, f.src)
	// The link really resolves to the user's home: a refusal is about the link, not a dead path.
	if !sameFileForTest(t, filepath.Join(linked, "auth.json"), f.src) {
		t.Fatalf("%s does not lead to %s", linked, f.src)
	}

	_, err := CodexAuthSource([]string{"CODEX_HOME=" + linked})
	if err == nil || errors.Is(err, ErrCodexNotLoggedIn) || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("CodexAuthSource through a linked home = %v, want %q", err, refusal)
	}
	requireNoLoginData(t, "lookup error", err.Error())
	_, err = linkCodexLoginFrom(filepath.Join(linked, "auth.json"), f.codexHome)
	if err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("copy-in through a linked home = %v, want %q", err, refusal)
	}
	requireNoLoginData(t, "copy-in error", err.Error())
	if _, err := os.Lstat(f.copyPath()); !os.IsNotExist(err) {
		t.Fatalf("private copy exists after a refusal: %v", err)
	}

	// The target is untouched: still a plain folder holding only the original login, same DACL.
	st, err := os.Lstat(f.srcHome)
	if err != nil || !st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		t.Fatalf("target home = %v, %v; want a plain folder", st, err)
	}
	entries, err := os.ReadDir(f.srcHome)
	if err != nil || len(entries) != 1 || entries[0].Name() != "auth.json" {
		t.Fatalf("target home entries = %v, %v; want only auth.json", entries, err)
	}
	requireFileBytes(t, f.src, testAuthOriginal)
	if got := testDACLString(t, f.src); got != daclBefore {
		t.Fatalf("target DACL = %s, want %s", got, daclBefore)
	}

	// Positive control: the same home, unlinked, is found and copied.
	src, err := CodexAuthSource([]string{"CODEX_HOME=" + f.srcHome})
	if err != nil || !strings.EqualFold(src, f.src) {
		t.Fatalf("CodexAuthSource(unlinked) = %q, %v; want %s", src, err, f.src)
	}
	login, err := linkCodexLoginFrom(src, f.codexHome)
	if err != nil {
		t.Fatalf("copy-in from the unlinked home: %v", err)
	}
	requireFileBytes(t, f.copyPath(), testAuthOriginal)
	if err := login.Finish(); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	requireFileBytes(t, f.src, testAuthOriginal)
}

func sameFileForTest(t *testing.T, a, b string) bool {
	t.Helper()
	sa, err := os.Stat(a)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := os.Stat(b)
	if err != nil {
		t.Fatal(err)
	}
	return os.SameFile(sa, sb)
}

func TestCodexLoginWindowsRemovedSourceIsNotRecreated(t *testing.T) {
	logs := captureCodexAuthLog(t)
	f := newCodexAuthWinFixture(t)
	login := f.link(t)
	if err := winsys.WritePrivateFile(f.codexHome, "auth.json", testAuthRefresh); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.src); err != nil {
		t.Fatal(err)
	}
	if err := login.Finish(); err != nil {
		t.Fatalf("Finish = %v, want nil: the user removed their login", err)
	}
	if _, err := os.Lstat(f.src); !os.IsNotExist(err) {
		t.Fatalf("removed login was recreated: %v", err)
	}
	if len(*logs) != 1 {
		t.Fatalf("log lines = %q, want one line", *logs)
	}
	requireNoLoginData(t, "log", (*logs)[0])
}

// A copy (or private Codex home) that other accounts could write must never become the user's
// login: Finish refuses it and the source keeps its original bytes.
func TestCodexLoginWindowsRefusesCopyThatIsNoLongerPrivate(t *testing.T) {
	for _, name := range []string{"copy", "home"} {
		t.Run(name, func(t *testing.T) {
			f := newCodexAuthWinFixture(t)
			login := f.link(t)
			if err := winsys.WritePrivateFile(f.codexHome, "auth.json", testAuthRefresh); err != nil {
				t.Fatal(err)
			}
			target := f.copyPath()
			if name == "home" {
				target = f.codexHome
			}
			broadenTestDACL(t, target)
			t.Cleanup(func() {
				user := testUserSID(t)
				setTestDACL(t, f.codexHome, "D:P(A;OICI;FA;;;"+user+")")
				setTestDACL(t, f.copyPath(), "D:P(A;;FA;;;"+user+")")
			})
			err := login.Finish()
			if err == nil || !strings.Contains(err.Error(), "your Codex login file was left unchanged") {
				t.Fatalf("Finish = %v, want the copy refused", err)
			}
			requireNoLoginData(t, "error", err.Error())
			requireFileBytes(t, f.src, testAuthOriginal)
		})
	}
}
