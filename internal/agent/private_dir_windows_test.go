package agent

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// testLocalAppData is a fixture LOCALAPPDATA. t.TempDir lives under the user's TEMP, whose ACL
// may be broad; the root is trusted as LOCALAPPDATA is, and everything fazai makes below it must
// still come out private.
func testLocalAppData(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

// testPrivateRootEnv is the environment entry that makes newPrivateDir use an isolated test
// root: LOCALAPPDATA here, XDG_RUNTIME_DIR on Linux.
func testPrivateRootEnv(t *testing.T) string {
	t.Helper()
	_, entry := testPrivateRoot(t)
	return entry
}

// testPrivateRoot returns an isolated fixture LOCALAPPDATA and the environment entry naming it.
func testPrivateRoot(t *testing.T) (string, string) {
	t.Helper()
	lad := testLocalAppData(t)
	return lad, "LOCALAPPDATA=" + lad
}

// mkdirFixturePrivate creates a fixture folder (a user's Codex home, say) with a protected
// DACL granting only the user, as a real profile folder effectively is; files written inside
// inherit it even though the test's TEMP parent may be broad.
func mkdirFixturePrivate(t *testing.T, path string) {
	t.Helper()
	if _, err := winsys.MkdirPrivate(filepath.Dir(path), filepath.Base(path)); err != nil {
		t.Fatal(err)
	}
}

// writeFixtureExe writes a stand-in name.exe that resolves as a program. It is never started:
// tests that run a fake agent use the process helpers instead.
func writeFixtureExe(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name+".exe")
	if err := os.WriteFile(p, []byte("MZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// fixturePlatformEnv points the Windows profile at the fixture home, so nothing falls back to
// the real USERPROFILE.
func fixturePlatformEnv(home string) []string {
	return []string{"USERPROFILE=" + home}
}

func testUserSID(t *testing.T) string {
	t.Helper()
	sid, err := winsys.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	return sid.String()
}

// setTestDACL replaces path's DACL with the protected DACL in sddl ("D:P(...)").
func setTestDACL(t *testing.T, path, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
	runtime.KeepAlive(sd)
	if err != nil {
		t.Fatalf("set DACL of %s: %v", path, err)
	}
}

// broadenTestDACL grants Everyone read access next to the user, so winsys no longer sees the
// object as private.
func broadenTestDACL(t *testing.T, path string) {
	t.Helper()
	st, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	inherit := ""
	if st.IsDir() {
		inherit = "OICI"
	}
	setTestDACL(t, path, "D:P(A;"+inherit+";FA;;;"+testUserSID(t)+")(A;"+inherit+";FR;;;WD)")
}

func testDACLString(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return sd.String()
}

func TestNewPrivateDirWindowsCreatesFreshPrivateTree(t *testing.T) {
	lad := testLocalAppData(t)
	env := []string{"localappdata=" + lad} // Windows names are case-insensitive
	d, err := newPrivateDir(env, "fazai-test-")
	if err != nil {
		t.Fatalf("newPrivateDir: %v", err)
	}
	t.Cleanup(func() { _ = d.remove() })
	parent := filepath.Join(lad, "fazai", "private")
	if !strings.EqualFold(filepath.Dir(d.root), parent) || !strings.HasPrefix(filepath.Base(d.root), "fazai-test-") {
		t.Fatalf("root = %s, want a fazai-test-* child of %s", d.root, parent)
	}
	for _, p := range []string{filepath.Join(lad, "fazai"), parent, d.root} {
		if err := winsys.VerifyPrivate(p); err != nil {
			t.Fatalf("%s is not private: %v", p, err)
		}
	}

	other, err := newPrivateDir(env, "fazai-test-")
	if err != nil {
		t.Fatalf("second newPrivateDir: %v", err)
	}
	t.Cleanup(func() { _ = other.remove() })
	if strings.EqualFold(other.root, d.root) {
		t.Fatalf("two runs share root %s", d.root)
	}

	cwd, err := d.mkdir("cwd")
	if err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := winsys.VerifyPrivate(cwd); err != nil {
		t.Fatalf("cwd not private: %v", err)
	}
	entries, err := os.ReadDir(cwd)
	if err != nil || len(entries) != 0 {
		t.Fatalf("cwd entries = %v, %v; want empty", entries, err)
	}
	if _, err := d.mkdir("cwd"); err == nil {
		t.Fatal("mkdir reused an existing directory")
	}
	for _, bad := range []string{"", ".", "..", `a\b`, "a/b", "c:", "CON", "nul.txt", "x\x00"} {
		if _, err := d.mkdir(bad); err == nil {
			t.Errorf("mkdir(%q) succeeded", bad)
		}
	}

	if err := os.WriteFile(filepath.Join(cwd, "child-file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.remove(); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Lstat(d.root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("root still present after remove: %v", err)
	}
	if err := d.remove(); err != nil {
		t.Fatalf("second remove: %v", err)
	}
}

func TestNewPrivateDirWindowsRejectsUnsafeRootsBeforeIO(t *testing.T) {
	for _, root := range []string{
		`relative\appdata`,
		`\rooted\no-drive`,
		`\\server\share\appdata`,
		`\\?\C:\appdata`,
		`\\.\C:\appdata`,
		"C:",
		`C:\`,
		`C:relative`,
		`C:\Users\.\x`,
		`C:\Users\..\x`,
		`C:\Users\\x`,
		`C:\Users\x\.`,
		`C:\Users\con\x`,
		`C:\Users\x:stream`,
		`C:\Users\x.`,
		"C:\\Users\\x\x00y",
	} {
		// Pure check only: these literal paths must never reach this machine's file system.
		if got, err := trustedLocalRoot(root); err == nil {
			t.Errorf("trustedLocalRoot(%q) = %q, want refused", root, got)
		}
	}
	for _, ok := range []string{`C:\Users\u\AppData\Local`, `c:/Users/u/AppData/Local/`, `D:\x y\é`} {
		if _, err := trustedLocalRoot(ok); err != nil {
			t.Errorf("trustedLocalRoot(%q) = %v, want accepted", ok, err)
		}
	}
	got, err := privateBaseRoot([]string{`LocalAppData=C:\Users\u\AppData\Local\`})
	if err != nil || got != `C:\Users\u\AppData\Local` {
		t.Errorf("privateBaseRoot = %q, %v", got, err)
	}
	if _, err := privateBaseRoot([]string{`LOCALAPPDATA=C:\Users\u\..\v`}); err == nil {
		t.Error("privateBaseRoot accepted a dot-dot element")
	}
	// An explicitly set but unsafe LOCALAPPDATA fails closed instead of falling back.
	if got, err := privateBaseRoot([]string{`LOCALAPPDATA=relative\x`}); err == nil {
		t.Fatalf("relative LOCALAPPDATA accepted as %q", got)
	}
	for _, prefix := range []string{".", "..", `a\b`, "a/b", "a:b", "a*b", "CON"} {
		if d, err := newPrivateDirIn([]string{testLocalAppData(t)}, prefix); err == nil {
			_ = d.remove()
			t.Errorf("prefix %q accepted", prefix)
		}
	}
}

func TestNewPrivateDirWindowsRejectsBroadParent(t *testing.T) {
	lad := testLocalAppData(t)
	if _, err := winsys.MkdirPrivate(lad, "fazai", "private"); err != nil {
		t.Fatal(err)
	}
	broadenTestDACL(t, filepath.Join(lad, "fazai", "private"))
	if d, err := newPrivateDirIn([]string{lad}, "fazai-test-"); err == nil {
		_ = d.remove()
		t.Fatal("a private tree was made under a parent others can read")
	}
	entries, err := os.ReadDir(filepath.Join(lad, "fazai", "private"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("broad parent gained entries %v, %v", entries, err)
	}
}

func TestPrivateDirWindowsRemoveRefusesTamperedRoot(t *testing.T) {
	d, err := newPrivateDirIn([]string{testLocalAppData(t)}, "fazai-test-")
	if err != nil {
		t.Fatal(err)
	}
	broadenTestDACL(t, d.root)
	t.Cleanup(func() {
		setTestDACL(t, d.root, "D:P(A;OICI;FA;;;"+testUserSID(t)+")")
		_ = os.RemoveAll(d.root)
	})
	if err := d.remove(); err == nil {
		t.Fatal("remove deleted a root that is no longer private")
	}
	if _, err := os.Lstat(d.root); err != nil {
		t.Fatalf("tampered root was touched: %v", err)
	}
	if _, err := d.mkdir("cwd"); err == nil {
		t.Fatal("mkdir used a root that is no longer private")
	}
}

func TestPrivateDirWindowsRemoveOfVanishedRoot(t *testing.T) {
	d, err := newPrivateDirIn([]string{testLocalAppData(t)}, "fazai-test-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(d.root); err != nil {
		t.Fatal(err)
	}
	if err := d.remove(); err != nil {
		t.Fatalf("remove of a vanished root = %v, want nil", err)
	}
}

// holdTestDir opens dir as a process's working directory is held: without delete sharing.
func holdTestDir(t *testing.T, dir string) (release func()) {
	t.Helper()
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.FILE_LIST_DIRECTORY, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() {
		if err := windows.CloseHandle(h); err != nil {
			t.Errorf("release %s: %v", dir, err)
		}
	})
	t.Cleanup(release)
	return release
}

func TestPrivateDirWindowsRemoveWaitsForHeldRoot(t *testing.T) {
	d, err := newPrivateDirIn([]string{testLocalAppData(t)}, "fazai-test-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.root, "left"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	release := holdTestDir(t, d.root)
	timer := time.AfterFunc(100*time.Millisecond, release)
	t.Cleanup(func() { timer.Stop() })
	if err := d.remove(); err != nil {
		t.Fatalf("remove = %v, want the root removed once released", err)
	}
	if _, err := os.Lstat(d.root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("root survived remove: %v", err)
	}
}

func TestPrivateDirWindowsRemoveReportsHeldRoot(t *testing.T) {
	d, err := newPrivateDirIn([]string{testLocalAppData(t)}, "fazai-test-")
	if err != nil {
		t.Fatal(err)
	}
	release := holdTestDir(t, d.root)
	if err := d.remove(); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("remove of a held root = %v, want a sharing violation", err)
	}
	release()
	if err := d.remove(); err != nil {
		t.Fatalf("remove after release = %v", err)
	}
}

// A directory that took the root's place is never deleted, even when it is itself private,
// whether it was swapped in before the first removal or after a failed one.
func TestPrivateDirWindowsRemoveRefusesReplacedRoot(t *testing.T) {
	for _, name := range []string{"before first remove", "after failed remove"} {
		t.Run(name, func(t *testing.T) {
			d, err := newPrivateDirIn([]string{testLocalAppData(t)}, "fazai-test-")
			if err != nil {
				t.Fatal(err)
			}
			if name == "after failed remove" {
				release := holdTestDir(t, d.root)
				if err := d.remove(); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
					t.Fatalf("remove of a held root = %v, want a sharing violation", err)
				}
				release()
			}
			// Renamed, not removed: both directories exist, so their identities must differ.
			if err := os.Rename(d.root, d.root+"-old"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(d.root, 0o700); err != nil {
				t.Fatal(err)
			}
			keep := filepath.Join(d.root, "keep")
			if err := os.WriteFile(keep, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			for range 2 { // a refusal must not adopt the newcomer
				if err := d.remove(); err == nil || !strings.Contains(err.Error(), "took its place") {
					t.Fatalf("remove of a replaced root = %v, want refused", err)
				}
			}
			if _, err := os.Lstat(keep); err != nil {
				t.Fatalf("replacement was touched: %v", err)
			}
		})
	}
}

func TestReadDirIDWindows(t *testing.T) {
	base := t.TempDir()
	a, b := filepath.Join(base, "a"), filepath.Join(base, "b")
	for _, dir := range []string{a, b} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	idA, err := readDirID(a)
	if err != nil {
		t.Fatal(err)
	}
	idB, err := readDirID(b)
	if err != nil {
		t.Fatal(err)
	}
	if idA == idB {
		t.Fatalf("two directories share identity %v", idA)
	}
	moved := filepath.Join(base, "moved")
	if err := os.Rename(a, moved); err != nil {
		t.Fatal(err)
	}
	if id, err := readDirID(moved); err != nil || id != idA {
		t.Fatalf("identity after a rename = %v, %v; want %v", id, err, idA)
	}
	if _, err := readDirID(a); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing directory = %v, want not exist", err)
	}
	if _, err := readDirID("x\x00y"); err == nil {
		t.Fatal("path with NUL accepted")
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readDirID(file); err == nil {
		t.Fatal("a file was identified as a directory")
	}
	t.Run("link", func(t *testing.T) {
		link := filepath.Join(base, "link")
		if err := os.Symlink(b, link); errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
			t.Skip("this account can't create symlinks")
		} else if err != nil {
			t.Fatal(err)
		}
		if _, err := readDirID(link); err == nil {
			t.Fatal("a link was identified as its target")
		}
	})
}

// Only the root itself is retried: a held subdirectory is reported as it is.
func TestPrivateDirWindowsRemoveDoesNotRetryHeldChild(t *testing.T) {
	d, err := newPrivateDirIn([]string{testLocalAppData(t)}, "fazai-test-")
	if err != nil {
		t.Fatal(err)
	}
	cwd, err := d.mkdir("cwd")
	if err != nil {
		t.Fatal(err)
	}
	release := holdTestDir(t, cwd)
	err = d.remove()
	if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || d.rootHeld(err) {
		t.Fatalf("remove with a held child = %v, want the child's sharing violation", err)
	}
	release()
	if err := d.remove(); err != nil {
		t.Fatalf("remove after release = %v", err)
	}
}

func TestPrivateTreeWindows(t *testing.T) {
	tree, err := NewPrivateTree([]string{"LOCALAPPDATA=" + testLocalAppData(t)}, "fazai-health-")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := tree.Mkdir("codex")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(filepath.Dir(dir), tree.Root()) {
		t.Fatalf("Mkdir = %s, want a child of %s", dir, tree.Root())
	}
	if err := tree.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tree.Root()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("tree survived Remove: %v", err)
	}
}

func TestEnvValueWindowsIsCaseInsensitive(t *testing.T) {
	env := []string{`Path=C:\one`, `PATH=C:\two`, `path=C:\three`, `=C:=C:\`, "OTHER=x"}
	if got := envValue(env, "PATH"); got != `C:\three` {
		t.Fatalf("envValue(PATH) = %q, want the last spelling's value", got)
	}
	if got := envValue(env, "Other"); got != "x" {
		t.Fatalf("envValue(Other) = %q", got)
	}
}

func TestEnvSetWindowsFoldsCase(t *testing.T) {
	e := newEnvSet([]string{`userprofile=C:\real`, `Temp=C:\real\tmp`}, nil)
	e.setProfileDirs(`C:\p\home`, `C:\p\config`, `C:\p\data`, `C:\p\tmp`)
	got := strings.Join(e.list(), "|")
	want := strings.Join([]string{
		`APPDATA=C:\p\config`, `LOCALAPPDATA=C:\p\data`, `TEMP=C:\p\tmp`, `TMP=C:\p\tmp`, `USERPROFILE=C:\p\home`,
	}, "|")
	if got != want {
		t.Fatalf("env = %q, want %q", got, want)
	}
}

func TestCodexIsolatedEnvWindowsPointsProfileAtPrivateTree(t *testing.T) {
	root := `C:\fixture\fazai-codex-test`
	env := CodexIsolatedEnv([]string{`Path=C:\Windows`, `UserProfile=C:\Users\real`, `CODEX_HOME=C:\Users\real\.codex`}, root)
	seen := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if _, dup := seen[strings.ToUpper(k)]; dup {
			t.Fatalf("duplicate variable %s in %q", k, env)
		}
		seen[strings.ToUpper(k)] = v
		if strings.Contains(v, `C:\Users\real`) {
			t.Fatalf("%s still points at the real profile: %q", k, v)
		}
	}
	for k, dir := range map[string]string{
		"USERPROFILE": "home", "APPDATA": "config", "LOCALAPPDATA": "data", "TEMP": "tmp", "TMP": "tmp", "CODEX_HOME": "codex",
	} {
		if seen[k] != filepath.Join(root, dir) {
			t.Errorf("%s = %q, want %q", k, seen[k], filepath.Join(root, dir))
		}
	}
}
