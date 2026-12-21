package browser

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// These run installWindows with the real private-file writer below a temporary root and the fake
// registry: nothing reaches HKCU or the real LocalAppData.

func writeWindowsTestExe(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("MZ"), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func assertRootEmpty(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read root: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("root was written: %v", entries)
	}
}

func TestInstallWindowsWritesPrivateManifestAndKeys(t *testing.T) {
	root := t.TempDir()
	exe := writeWindowsTestExe(t, t.TempDir(), "fazai.exe")
	reg := newFakeRegistry()

	got, err := installWindows(root, exe, "all", writeLocalManifest, reg)
	if err != nil {
		t.Fatalf("installWindows: %v", err)
	}
	manifestPath := filepath.Join(root, "fazai", "browser", HostName+".json")
	want := []string{manifestPath, `HKCU\` + testKeyChrome, `HKCU\` + testKeyChromium, `HKCU\` + testKeyEdge}
	if !slices.Equal(got, want) {
		t.Fatalf("installed = %q, want %q", got, want)
	}
	if err := winsys.VerifyPrivate(manifestPath); err != nil {
		t.Errorf("manifest is not private: %v", err)
	}
	if _, err := winsys.VerifyPrivateDir(root, "fazai", "browser"); err != nil {
		t.Errorf("manifest directory is not private: %v", err)
	}
	first, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest installHostManifest
	if err := json.Unmarshal(first, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Path != resolved || !filepath.IsAbs(manifest.Path) {
		t.Errorf("manifest path = %q, want the absolute executable %q", manifest.Path, resolved)
	}
	for _, key := range []string{testKeyChrome, testKeyChromium, testKeyEdge} {
		if v := reg.values[key]; v.value != manifestPath || v.typ != regSZ {
			t.Errorf("%s = %+v", key, v)
		}
	}

	again, err := installWindows(root, exe, "all", writeLocalManifest, reg)
	if err != nil || !slices.Equal(again, want) {
		t.Fatalf("repeat install = %q, %v", again, err)
	}
	second, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(second) != string(first) || len(reg.values) != 3 {
		t.Errorf("repeat install changed the manifest or added values (%d)", len(reg.values))
	}
	entries, err := os.ReadDir(filepath.Dir(manifestPath))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("manifest directory holds %d entries, want only the manifest", len(entries))
	}
}

func TestInstallWindowsPartialRegistryFailure(t *testing.T) {
	root := t.TempDir()
	exe := writeWindowsTestExe(t, t.TempDir(), "fazai.exe")
	reg := newFakeRegistry()
	reg.failSet[testKeyEdge] = errors.New("access is denied")

	got, err := installWindows(root, exe, "all", writeLocalManifest, reg)
	if err == nil || !strings.Contains(err.Error(), "Edge") {
		t.Fatalf("err = %v, want the Edge key failure", err)
	}
	manifestPath := filepath.Join(root, "fazai", "browser", HostName+".json")
	if want := []string{manifestPath, `HKCU\` + testKeyChrome, `HKCU\` + testKeyChromium}; !slices.Equal(got, want) {
		t.Errorf("reported = %q, want %q", got, want)
	}
}

func TestInstallWindowsRefusesBeforeWriting(t *testing.T) {
	exeDir := t.TempDir()
	good := writeWindowsTestExe(t, exeDir, "fazai.exe")
	notExe := writeWindowsTestExe(t, exeDir, "fazai.cmd")
	dirExe := filepath.Join(exeDir, "dir.exe")
	if err := os.Mkdir(dirExe, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, root, exe, browser, want string
	}{
		{"unknown browser", "", good, "firefox", "not one of"},
		{"relative exe", "", `bin\fazai.exe`, "chrome", "local drive"},
		{"device exe", "", `\\?\` + good, "chrome", "local drive"},
		{"missing exe", "", filepath.Join(exeDir, "missing.exe"), "chrome", "resolve executable"},
		{"directory exe", "", dirExe, "chrome", "not a regular file"},
		{"cmd shim", "", notExe, "chrome", "not a .exe"},
		{"percent", "", filepath.Join(exeDir, "%TEMP%", "fazai.exe"), "chrome", "cmd.exe"},
		{"bang", "", filepath.Join(exeDir, "!x!", "fazai.exe"), "chrome", "cmd.exe"},
		{"ampersand", "", filepath.Join(exeDir, "a&b", "fazai.exe"), "chrome", "cmd.exe"},
		{"dotdot exe", "", exeDir + `\..\` + filepath.Base(exeDir) + `\fazai.exe`, "chrome", ".. element"},
		{"doubled separator exe", "", exeDir + `\\fazai.exe`, "chrome", "empty element"},
		{"forward slash exe", "", exeDir + `/fazai.exe`, "chrome", "forward slash"},
		{"device then dotdot exe", "", exeDir + `\NUL\..\fazai.exe`, "chrome", "executable"},
		{"relative root", `rel\root`, good, "chrome", "local drive"},
		{"drive root", `C:\`, good, "chrome", "drive root"},
		{"dotdot root", exeDir + `\..`, good, "chrome", ".. element"},
		{"doubled separator root", exeDir + `\\x`, good, "chrome", "empty element"},
		{"UNC root", `\\server\share`, good, "chrome", "local drive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.root != "" {
				root = tc.root
			}
			// The fake writer keeps a regressed guard from writing anywhere, C:\ or a share
			// included: the refusal must come before any manifest write is even attempted.
			reg := newFakeRegistry()
			m := &fakeManifests{}
			got, err := installWindows(root, tc.exe, tc.browser, m.write, reg)
			if err == nil || !strings.Contains(err.Error(), tc.want) || got != nil {
				t.Fatalf("installWindows = %q, %v; want an error containing %q", got, err, tc.want)
			}
			if m.calls != 0 {
				t.Errorf("manifest writer called %d times", m.calls)
			}
			if len(reg.sets) != 0 {
				t.Errorf("registry written: %q", reg.sets)
			}
			if tc.root == "" {
				assertRootEmpty(t, root)
			}
		})
	}
}

// A link whose own path is clean but whose target is not is judged by the target: the browser
// runs what the manifest names, and the manifest names the resolved file.
func TestInstallWindowsChecksResolvedExecutable(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "a!b")
	if err := os.Mkdir(bad, 0o700); err != nil {
		t.Fatal(err)
	}
	target := writeWindowsTestExe(t, bad, "fazai.exe")
	link := filepath.Join(t.TempDir(), "fazai.exe")
	if err := os.Symlink(target, link); err != nil {
		if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
			t.Skipf("creating a symlink needs Developer Mode or SeCreateSymbolicLinkPrivilege: %v", err)
		}
		t.Fatalf("symlink: %v", err)
	}
	root := t.TempDir()
	reg := newFakeRegistry()
	if _, err := installWindows(root, link, "chrome", writeLocalManifest, reg); err == nil || !strings.Contains(err.Error(), "cmd.exe") {
		t.Fatalf("err = %v, want the resolved path refused", err)
	}
	assertRootEmpty(t, root)
}

func TestInstallBrowsersWindows(t *testing.T) {
	if got := InstallBrowsers(); !slices.Equal(got, []string{"chrome", "chromium", "edge", "brave", "helium"}) {
		t.Errorf("InstallBrowsers() = %q", got)
	}
}
