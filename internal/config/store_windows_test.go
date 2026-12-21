package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/winsys"
	"golang.org/x/sys/windows"
)

// Every test here works below t.TempDir. The temp root itself may carry broad ACLs inherited
// from the drive (GOTMPDIR=C:\fazai\gotmp, say), so it is never judged: controlled fixtures live
// in a private child made by winsys.MkdirPrivate.

// fixture returns a private directory under the test's temp dir.
func fixture(t *testing.T) string {
	t.Helper()
	dir, err := winsys.MkdirPrivate(t.TempDir(), "fx")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func fixtureStore(t *testing.T) *Store {
	t.Helper()
	root := fixture(t)
	st, err := New(Dirs{Config: filepath.Join(root, "cfg"), State: filepath.Join(root, "state")})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// share replaces path's DACL with a protected one that also lets Everyone read, the way a
// file copied from elsewhere or a loosened folder would look.
func share(t *testing.T, path string, dir bool) {
	t.Helper()
	user := userSID(t)
	inherit := ""
	if dir {
		inherit = "OICI"
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;" + inherit + ";FA;;;" + user + ")(A;" + inherit + ";FR;;;WD)")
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
		t.Fatalf("share %s: %v", path, err)
	}
}

func TestWindowsDefaultDirs(t *testing.T) {
	appData, localAppData := t.TempDir(), t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("APPDATA", appData)
	t.Setenv("LOCALAPPDATA", localAppData)
	st, err := New(Dirs{})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(appData, "fazai", settingsFile); st.SettingsPath() != want {
		t.Fatalf("settings at %s, want %s (roaming profile)", st.SettingsPath(), want)
	}
	if want := filepath.Join(localAppData, "fazai", historyDirName); st.HistoryDir() != want {
		t.Fatalf("history at %s, want %s (local profile)", st.HistoryDir(), want)
	}

	// An absolute XDG variable still wins; a relative one is ignored.
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("XDG_STATE_HOME", `relative\state`)
	st, err = New(Dirs{})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(xdg, "fazai", settingsFile); st.SettingsPath() != want {
		t.Fatalf("settings at %s, want %s", st.SettingsPath(), want)
	}
	if want := filepath.Join(localAppData, "fazai", historyDirName); st.HistoryDir() != want {
		t.Fatalf("history at %s, want %s", st.HistoryDir(), want)
	}

	// Explicit dirs need no profile at all.
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("APPDATA", "")
	t.Setenv("LOCALAPPDATA", "")
	if _, err := New(Dirs{Config: t.TempDir(), State: t.TempDir()}); err != nil {
		t.Fatalf("explicit dirs must not need the profile: %v", err)
	}
	for _, tc := range []struct{ name, appData, localAppData string }{
		{"no APPDATA", "", localAppData},
		{"relative APPDATA", `AppData\Roaming`, localAppData},
		{"drive-relative APPDATA", `C:AppData`, localAppData},
		{"no LOCALAPPDATA", appData, ""},
		{"relative LOCALAPPDATA", appData, `.\Local`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("APPDATA", tc.appData)
			t.Setenv("LOCALAPPDATA", tc.localAppData)
			if _, err := New(Dirs{}); err == nil {
				t.Fatal("an unset or relative profile folder must be refused")
			}
		})
	}
}

func TestWindowsSaveCreatesPrivateChain(t *testing.T) {
	// The store dirs and a missing parent sit below a temp root that is never judged; every
	// directory fazai creates, the missing parent included, is private from creation.
	root := t.TempDir()
	cfg := filepath.Join(root, "missing", "cfg")
	state := filepath.Join(root, "missing2", "state")
	st, err := New(Dirs{Config: cfg, State: state})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSettings(core.DefaultSettings()); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveConversation(sampleConv()); err != nil {
		t.Fatal(err)
	}
	assertPrivate(t, st.SettingsPath(), cfg, filepath.Dir(cfg))
	assertPrivate(t, st.conversationPath("conv-1"), st.HistoryDir(), state, filepath.Dir(state))
	if _, err := st.LoadSettings(); err != nil {
		t.Fatal(err)
	}
	assertNoTemp(t, cfg)
}

func TestWindowsRefusesNonLocalRootsBeforeTouchingDisk(t *testing.T) {
	// Every case names a spot under a fresh temp dir; the refusal comes from the path alone,
	// so nothing may appear there. UNC roots are covered by TestWindowsCheckLocalPath, which
	// never touches the network.
	tmp := t.TempDir()
	for _, dir := range []string{
		`\\?\` + filepath.Join(tmp, "cfg"),
		`\\.\` + filepath.Join(tmp, "cfg"),
		filepath.Join(tmp, "CON", "cfg"),
		filepath.Join(tmp, "cfg."),
		filepath.Join(tmp, "cfg:stream"),
	} {
		t.Run(dir, func(t *testing.T) {
			st := &Store{configDir: dir, stateDir: dir}
			if err := st.SaveSettings(core.DefaultSettings()); err == nil {
				t.Fatal("save must refuse a non-local or non-plain path")
			}
			if err := st.SaveConversation(sampleConv()); err == nil {
				t.Fatal("history save must refuse a non-local or non-plain path")
			}
		})
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("a refused save created %v", entries)
	}
}

func TestWindowsSharedSettingsRefused(t *testing.T) {
	st := fixtureStore(t)
	saved := core.DefaultSettings()
	saved.Model = "opus"
	if err := st.SaveSettings(saved); err != nil {
		t.Fatal(err)
	}
	share(t, st.SettingsPath(), false)
	got, err := st.LoadSettings()
	if !errors.Is(err, winsys.ErrNotPrivate) {
		t.Fatalf("want ErrNotPrivate, got %v", err)
	}
	if got != core.DefaultSettings() {
		t.Fatalf("a refused file must yield defaults, got %+v", got)
	}
	// A save replaces the shared file with a private one in the private dir.
	if err := st.SaveSettings(saved); err != nil {
		t.Fatal(err)
	}
	if got, err := st.LoadSettings(); err != nil || got != saved {
		t.Fatalf("after save: got %+v err %v", got, err)
	}
	assertPrivate(t, st.SettingsPath())
}

func TestWindowsSharedConfigDirRefused(t *testing.T) {
	st := fixtureStore(t)
	if err := st.SaveSettings(core.DefaultSettings()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(st.SettingsPath())
	if err != nil {
		t.Fatal(err)
	}
	share(t, filepath.Dir(st.SettingsPath()), true)
	if _, err := st.LoadSettings(); !errors.Is(err, winsys.ErrNotPrivate) {
		t.Fatalf("load: want ErrNotPrivate, got %v", err)
	}
	changed := core.DefaultSettings()
	changed.Model = "changed"
	if err := st.SaveSettings(changed); !errors.Is(err, winsys.ErrNotPrivate) {
		t.Fatalf("save: want ErrNotPrivate, got %v", err)
	}
	after, err := os.ReadFile(st.SettingsPath())
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("a save into a shared dir must not change the file")
	}
}

func TestWindowsSharedHistoryFile(t *testing.T) {
	st := fixtureStore(t)
	for _, id := range []string{"keep", "shared"} {
		if err := st.SaveConversation(core.Conversation{ID: id, Started: t0, Updated: t0}); err != nil {
			t.Fatal(err)
		}
	}
	shared := st.conversationPath("shared")
	share(t, shared, false)

	infos, err := st.ListConversations()
	if !errors.Is(err, winsys.ErrNotPrivate) || !strings.Contains(err.Error(), "shared.json") {
		t.Fatalf("list must report the shared file, got %v", err)
	}
	if len(infos) != 1 || infos[0].ID != "keep" {
		t.Fatalf("the private entry must survive: %+v", infos)
	}
	if _, err := st.LoadConversation("shared"); !errors.Is(err, winsys.ErrNotPrivate) {
		t.Fatalf("load: want ErrNotPrivate, got %v", err)
	}
	if err := st.DeleteConversation("shared"); !errors.Is(err, winsys.ErrNotPrivate) {
		t.Fatalf("delete: want ErrNotPrivate, got %v", err)
	}
	if _, err := os.Lstat(shared); err != nil {
		t.Fatalf("a refused delete must leave the file: %v", err)
	}
	if err := st.DeleteConversation("keep"); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsSharedHistoryDir(t *testing.T) {
	st := fixtureStore(t)
	if err := st.SaveConversation(sampleConv()); err != nil {
		t.Fatal(err)
	}
	share(t, st.HistoryDir(), true)
	if infos, err := st.ListConversations(); !errors.Is(err, winsys.ErrNotPrivate) || infos != nil {
		t.Fatalf("list: got %v err %v, want ErrNotPrivate and nothing", infos, err)
	}
	if _, err := st.LoadConversation("conv-1"); !errors.Is(err, winsys.ErrNotPrivate) {
		t.Fatalf("load: want ErrNotPrivate, got %v", err)
	}
	if err := st.SaveConversation(sampleConv()); !errors.Is(err, winsys.ErrNotPrivate) {
		t.Fatalf("save: want ErrNotPrivate, got %v", err)
	}
	if err := st.DeleteConversation("conv-1"); !errors.Is(err, winsys.ErrNotPrivate) {
		t.Fatalf("delete: want ErrNotPrivate, got %v", err)
	}
	if _, err := os.Lstat(st.conversationPath("conv-1")); err != nil {
		t.Fatalf("a refused delete must leave the file: %v", err)
	}
}

func TestWindowsSharedStateDirRefused(t *testing.T) {
	// The state dir above history is part of the verified chain, not a trusted root.
	st := fixtureStore(t)
	if err := st.SaveConversation(sampleConv()); err != nil {
		t.Fatal(err)
	}
	share(t, filepath.Dir(st.HistoryDir()), true)
	if _, err := st.LoadConversation("conv-1"); !errors.Is(err, winsys.ErrNotPrivate) {
		t.Fatalf("load: want ErrNotPrivate, got %v", err)
	}
	if _, err := st.ListConversations(); !errors.Is(err, winsys.ErrNotPrivate) {
		t.Fatalf("list: want ErrNotPrivate, got %v", err)
	}
}

func TestWindowsDeviceNameIDs(t *testing.T) {
	// These ids are path-safe by the portable rule, but Win32 maps the names to devices: every
	// operation must refuse them without opening anything.
	st := fixtureStore(t)
	if err := st.SaveConversation(sampleConv()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"CON", "nul", "Aux", "COM1", "lpt9"} {
		if err := st.SaveConversation(core.Conversation{ID: id}); err == nil {
			t.Fatalf("save id %q must fail", id)
		}
		if _, err := st.LoadConversation(id); err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("load id %q: want a refusal, got %v", id, err)
		}
		if err := st.DeleteConversation(id); err == nil {
			t.Fatalf("delete id %q must fail", id)
		}
	}
	entries, err := os.ReadDir(st.HistoryDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "conv-1.json" {
		t.Fatalf("history dir must hold only conv-1.json, got %v", entries)
	}
}

func TestWindowsListScreensNamesBeforeOpening(t *testing.T) {
	st := fixtureStore(t)
	if err := st.SaveConversation(sampleConv()); err != nil {
		t.Fatal(err)
	}
	// A private file whose name is not a path-safe id is reported by name, unread.
	writeHistFile(t, st, "a.b.json", `{"format": 1, "id": "a.b"}`)
	infos, err := st.ListConversations()
	if err == nil || !strings.Contains(err.Error(), "is not a conversation file") {
		t.Fatalf("want the bad name reported, got %v", err)
	}
	if len(infos) != 1 || infos[0].ID != "conv-1" {
		t.Fatalf("valid entries must survive: %+v", infos)
	}
}

func TestWindowsSymlinkedStateDirRefused(t *testing.T) {
	root := fixture(t)
	target, err := winsys.MkdirPrivate(root, "elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "state")
	symlink(t, target, state)
	st, err := New(Dirs{Config: filepath.Join(root, "cfg"), State: state})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveConversation(sampleConv()); !errors.Is(err, winsys.ErrReparse) || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("save: want a reparse refusal, got %v", err)
	}
	if _, err := os.Lstat(filepath.Join(target, historyDirName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("nothing may be created through the link: %v", err)
	}
	if _, err := st.ListConversations(); !errors.Is(err, winsys.ErrReparse) {
		t.Fatalf("list: want a reparse refusal, got %v", err)
	}
	if err := st.DeleteConversation("conv-1"); !errors.Is(err, winsys.ErrReparse) {
		t.Fatalf("delete: want a reparse refusal, got %v", err)
	}
}

func TestWindowsCheckLocalPath(t *testing.T) {
	for _, ok := range []string{`C:\Users\me\AppData\Roaming\fazai`, `d:\x`, `C:\`} {
		if err := checkLocalPath(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		``, `relative\x`, `\rooted`, `C:drive-relative`, `\\server\share\x`, `\\?\C:\x`, `\\.\pipe\x`,
		`C:\a\NUL`, `C:\a\com1.txt`, `C:\a\LPT²`, `C:\a\b.`, `C:\a\b `, `C:\a\b:ads`, `C:\a\b*`, "C:\\a\\b\x01",
	} {
		if err := checkLocalPath(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}
