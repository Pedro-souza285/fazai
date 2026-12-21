package hexapi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/winsys"
	"golang.org/x/sys/windows"
)

// Every fixture lives below t.TempDir; nothing here opens a network path or the real Hex
// folder. Discovery puts no ACL requirement on Hex's own file, so fixtures need none either.

func TestWindowsDefaultDiscoveryPath(t *testing.T) {
	appData := t.TempDir()
	t.Setenv("APPDATA", appData)
	t.Setenv("HEX_APPLICATION_SUPPORT_DIR", "")
	got, err := DefaultDiscoveryPath()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(appData, "hex", "local-api.json"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	support := t.TempDir()
	t.Setenv("HEX_APPLICATION_SUPPORT_DIR", support)
	if got, err = DefaultDiscoveryPath(); err != nil || got != filepath.Join(support, "local-api.json") {
		t.Fatalf("support dir override: got %q err %v", got, err)
	}

	for _, rel := range []string{`relative\hex`, `.\hex`, `C:hex`} {
		t.Setenv("HEX_APPLICATION_SUPPORT_DIR", rel)
		if got, err = DefaultDiscoveryPath(); err != nil || got != filepath.Join(appData, "hex", "local-api.json") {
			t.Fatalf("relative override %q must be ignored: got %q err %v", rel, got, err)
		}
	}

	t.Setenv("HEX_APPLICATION_SUPPORT_DIR", "")
	for _, bad := range []string{"", `AppData\Roaming`} {
		t.Setenv("APPDATA", bad)
		if _, err := DefaultDiscoveryPath(); err == nil {
			t.Fatalf("APPDATA %q must be refused", bad)
		}
	}
}

func TestWindowsDiscoveryRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	secret := "sym-secret-token"
	target := writeDiscoveryFile(t, dir, `{"port":18082,"token":"`+secret+`","apiVersion":1}`)
	link := filepath.Join(dir, "link-api.json")
	err := os.Symlink(target, link)
	if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
		t.Skipf("cannot create a symlink: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	_, err = New(Options{DiscoveryPath: link, DisableAutoStart: true}).Discover(context.Background())
	if !errors.Is(err, ErrInvalidDiscovery) {
		t.Fatalf("want ErrInvalidDiscovery for a symlink, got %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked the token: %v", err)
	}
}

func TestWindowsDiscoveryInvalidPaths(t *testing.T) {
	dir := t.TempDir()
	// None of these is opened: a UNC share never reaches the network.
	for _, tc := range []struct{ name, path string }{
		{"directory", dir},
		{"UNC share", `\\fazai-test.invalid\share\local-api.json`},
		{"device path", `\\.\pipe\local-api.json`},
		{"device name", filepath.Join(dir, "CON")},
		{"stream", filepath.Join(dir, "local-api.json:alt")},
		{"relative", `hex\local-api.json`},
		{"drive-relative", `C:local-api.json`},
	} {
		name, path := tc.name, tc.path
		t.Run(name, func(t *testing.T) {
			_, err := New(Options{DiscoveryPath: path, DisableAutoStart: true}).Discover(context.Background())
			if !errors.Is(err, ErrInvalidDiscovery) {
				t.Fatalf("want ErrInvalidDiscovery for %s, got %v", path, err)
			}
		})
	}
}

func TestWindowsDiscoveryOversizedAndMissing(t *testing.T) {
	path := writeDiscoveryFile(t, t.TempDir(), strings.Repeat(" ", maxDiscoveryBytes+1))
	if _, err := New(Options{DiscoveryPath: path, DisableAutoStart: true}).Discover(context.Background()); !errors.Is(err, ErrInvalidDiscovery) {
		t.Fatalf("oversized: want ErrInvalidDiscovery, got %v", err)
	}
	// Exactly at the limit is read (and then fails only as JSON).
	path = writeDiscoveryFile(t, t.TempDir(), strings.Repeat(" ", maxDiscoveryBytes))
	_, err := New(Options{DiscoveryPath: path, DisableAutoStart: true}).Discover(context.Background())
	if !errors.Is(err, ErrInvalidDiscovery) || !strings.Contains(err.Error(), "parse") {
		t.Fatalf("at the limit: want a parse error, got %v", err)
	}
	missing := filepath.Join(t.TempDir(), "gone", "local-api.json")
	if _, err := New(Options{DiscoveryPath: missing, DisableAutoStart: true}).Discover(context.Background()); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("missing dir: want ErrNotRunning, got %v", err)
	}
}

func TestWindowsDiscoveryAccessDeniedIsNotInvalid(t *testing.T) {
	// A file the user cannot read is an access problem, not a malformed file, and the error
	// carries no token: the bytes were never read.
	secret := "denied-secret-token"
	path := writeDiscoveryFile(t, t.TempDir(), `{"port":18083,"token":"`+secret+`","apiVersion":1}`)
	sid, err := winsys.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	user := sid.String()
	// Deny only FILE_READ_DATA (0x1) so the temp dir can still be cleaned up.
	setDACL(t, path, "D:P(D;;0x1;;;"+user+")(A;;FA;;;"+user+")")
	t.Cleanup(func() { setDACL(t, path, "D:P(A;;FA;;;"+user+")") })

	_, err = New(Options{DiscoveryPath: path, DisableAutoStart: true}).Discover(context.Background())
	if err == nil || errors.Is(err, ErrInvalidDiscovery) || errors.Is(err, ErrNotRunning) {
		t.Fatalf("want a plain read error, got %v", err)
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("want a permission error, got %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked the token: %v", err)
	}
}

func setDACL(t *testing.T, path, sddl string) {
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
