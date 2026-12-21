package config

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/winsys"
	"golang.org/x/sys/windows"
)

// tooLargeText is the phrase an oversized file's load error carries on this platform.
const tooLargeText = "larger than"

// mkfifo skips: Windows has no FIFOs in the file system, so the case cannot arise there.
func mkfifo(t *testing.T, _ string) {
	t.Helper()
	t.Skip("Windows has no FIFOs in the file system")
}

// symlink creates a symlink, skipping the test only where the account lacks the privilege
// (no Developer Mode or SeCreateSymbolicLinkPrivilege); any other failure fails the test.
func symlink(t *testing.T, target, link string) {
	t.Helper()
	err := os.Symlink(target, link)
	if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
		t.Skipf("cannot create a symlink: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// posixOnly skips a test whose expectations are POSIX paths, modes or environment; the
// Windows behavior has tests of its own in store_windows_test.go.
func posixOnly(t *testing.T) {
	t.Helper()
	t.Skip("POSIX-specific expectations")
}

func userSID(t *testing.T) string {
	t.Helper()
	sid, err := winsys.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	return sid.String()
}

// splitSDDL splits an owner+DACL SDDL string into owner, DACL control flags and ACEs.
func splitSDDL(t *testing.T, sddl string) (owner, flags, aces string) {
	t.Helper()
	rest, ok := strings.CutPrefix(sddl, "O:")
	owner, dacl, ok2 := strings.Cut(rest, "D:")
	if !ok || !ok2 {
		t.Fatalf("unexpected descriptor %s", sddl)
	}
	i := strings.IndexByte(dacl, '(')
	if i < 0 {
		return owner, dacl, ""
	}
	return owner, dacl[:i], dacl[i:]
}

// assertPrivate checks the descriptor fazai gives what it creates: owned by the user, a
// protected DACL with exactly one full-access ACE for the user (inheritable on dirs). The
// expected descriptor goes through the same SDDL conversion as the actual one, so SID
// aliases (SY when the tests run as LocalSystem, BA) compare equal; the DACL control flags
// besides P (AI, AR) depend on how the object was created and are not judged.
func assertPrivate(t *testing.T, file string, dirs ...string) {
	t.Helper()
	user := userSID(t)
	check := func(path, inherit string) {
		t.Helper()
		if err := winsys.VerifyPrivate(path); err != nil {
			t.Fatalf("%s is not private: %v", path, err)
		}
		want, err := windows.SecurityDescriptorFromString("O:" + user + "D:P(A;" + inherit + ";FA;;;" + user + ")")
		if err != nil {
			t.Fatal(err)
		}
		got, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
			windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		gotOwner, gotFlags, gotACEs := splitSDDL(t, got.String())
		wantOwner, _, wantACEs := splitSDDL(t, want.String())
		if gotOwner != wantOwner || !strings.Contains(gotFlags, "P") || gotACEs != wantACEs {
			t.Fatalf("%s descriptor %s, want owner %s, a protected DACL and only %s", path, got.String(), wantOwner, wantACEs)
		}
	}
	check(file, "")
	for _, dir := range dirs {
		check(dir, "OICI")
	}
}
