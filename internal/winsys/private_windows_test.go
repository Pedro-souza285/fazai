package winsys

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Every test here works in t.TempDir fixtures: nothing outside them is created, read or changed.

// fileAllAccess is FILE_ALL_ACCESS, the mask the SDDL right "FA" stores.
const fileAllAccess = 0x1f01ff

func userSID(t *testing.T) string {
	t.Helper()
	sid, err := CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	return sid.String()
}

// securityOf reads an object's owner and DACL without following a reparse point.
func securityOf(t *testing.T, path string) securityView {
	t.Helper()
	h, err := openAny(path, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, allShare)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	v, _, err := readSecurity(h)
	if err != nil {
		t.Fatalf("read security of %s: %v", path, err)
	}
	return v
}

func sddlOf(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return sd.String()
}

// setDACL replaces path's DACL with the protected DACL in sddl ("D:P(...)").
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

// assertOnlyUser checks the exact descriptor fazai creates: protected, one full-access ACE.
func assertOnlyUser(t *testing.T, path, user string, flags uint8) {
	t.Helper()
	v := securityOf(t, path)
	if !strings.EqualFold(v.Owner, user) {
		t.Errorf("%s owner = %s, want %s", path, v.Owner, user)
	}
	if !v.Protected || !v.DACLPresent || len(v.ACEs) != 1 {
		t.Fatalf("%s DACL = %+v, want one protected ACE", path, v)
	}
	if e := v.ACEs[0]; e.Type != aceTypeAllowed || !strings.EqualFold(e.SID, user) || e.Flags != flags || e.Mask != fileAllAccess {
		t.Errorf("%s ACE = %+v, want full access for %s with flags %#x", path, e, user, flags)
	}
}

func assertNoTemp(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".fazai-") {
			t.Errorf("temporary file %s left in %s", e.Name(), dir)
		}
	}
}

func TestABILayout(t *testing.T) {
	var oa, offRoot, offName, rename uintptr
	switch runtime.GOARCH {
	case "amd64", "arm64":
		oa, offRoot, offName, rename = 48, 8, 20, 24
	case "386", "arm":
		oa, offRoot, offName, rename = 24, 4, 12, 16
	default:
		t.Skipf("no documented layout for %s", runtime.GOARCH)
	}
	checks := []struct {
		name      string
		got, want uintptr
	}{
		{"ACE_HEADER", unsafe.Sizeof(windows.ACE_HEADER{}), 4},
		{"ACCESS_ALLOWED_ACE", unsafe.Sizeof(windows.ACCESS_ALLOWED_ACE{}), 12},
		{"ACCESS_ALLOWED_ACE.SidStart", unsafe.Offsetof(windows.ACCESS_ALLOWED_ACE{}.SidStart), aceSIDOffset},
		{"ACL", unsafe.Sizeof(windows.ACL{}), 8},
		{"OBJECT_ATTRIBUTES", unsafe.Sizeof(windows.OBJECT_ATTRIBUTES{}), oa},
		{"FILE_RENAME_INFORMATION.RootDirectory", unsafe.Offsetof(fileRenameInformation{}.RootDirectory), offRoot},
		{"FILE_RENAME_INFORMATION.FileName", unsafe.Offsetof(fileRenameInformation{}.FileName), offName},
		{"FILE_RENAME_INFORMATION", unsafe.Sizeof(fileRenameInformation{}), rename},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestMkdirPrivateCreatesProtectedChain(t *testing.T) {
	user := userSID(t)
	root := t.TempDir()
	rootSDDL := sddlOf(t, root)
	got, err := MkdirPrivate(root, "fazai", "codex")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "fazai", "codex"); got != want {
		t.Fatalf("MkdirPrivate = %q, want %q", got, want)
	}
	inherit := uint8(windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE)
	assertOnlyUser(t, filepath.Join(root, "fazai"), user, inherit)
	assertOnlyUser(t, got, user, inherit)
	if after := sddlOf(t, root); after != rootSDDL {
		t.Errorf("root DACL changed from %s to %s", rootSDDL, after)
	}
	// A file a child process writes inside inherits the private ACE.
	child := filepath.Join(got, "auth.json")
	if err := os.WriteFile(child, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyPrivate(child); err != nil {
		t.Errorf("inherited child: %v", err)
	}
	if again, err := MkdirPrivate(root, "fazai", "codex"); err != nil || again != got {
		t.Errorf("second MkdirPrivate = %q, %v", again, err)
	}
	if _, err := VerifyPrivateDir(root, "fazai", "codex"); err != nil {
		t.Errorf("VerifyPrivateDir = %v", err)
	}
}

func TestVerifyPrivateDirCreatesNothing(t *testing.T) {
	root := t.TempDir()
	if _, err := VerifyPrivateDir(root, "missing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("VerifyPrivateDir(missing) = %v, want not exist", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("VerifyPrivateDir created the directory: %v", err)
	}
}

func TestMkdirPrivateRejectsBroadExistingDir(t *testing.T) {
	user := userSID(t)
	root := t.TempDir()
	broad := filepath.Join(root, "fazai")
	if err := os.Mkdir(broad, 0o700); err != nil {
		t.Fatal(err)
	}
	setDACL(t, broad, "D:P(A;OICI;FA;;;"+user+")(A;OICI;FR;;;WD)")
	before := sddlOf(t, broad)
	if _, err := MkdirPrivate(root, "fazai", "codex"); !errors.Is(err, ErrNotPrivate) {
		t.Fatalf("MkdirPrivate under a broad directory = %v, want ErrNotPrivate", err)
	}
	if after := sddlOf(t, broad); after != before {
		t.Errorf("existing DACL changed from %s to %s", before, after)
	}
	if _, err := os.Lstat(filepath.Join(broad, "codex")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("created below a broad directory: %v", err)
	}
}

func TestMkdirPrivateRejectsForeignOwnerView(t *testing.T) {
	// A foreign owner cannot be set without privileges; the owner rule itself is covered by
	// TestCheckPrivate. Here the live decode must report the real owner for that rule.
	root := t.TempDir()
	dir, err := MkdirPrivate(root, "d")
	if err != nil {
		t.Fatal(err)
	}
	if v := securityOf(t, dir); !strings.EqualFold(v.Owner, userSID(t)) {
		t.Fatalf("owner = %s, want the current user", v.Owner)
	}
}

func TestMkdirPrivateRejectsFileElement(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "fazai")
	if err := os.WriteFile(file, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := MkdirPrivate(root, "fazai"); err == nil {
		t.Fatal("MkdirPrivate over a file succeeded")
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "keep" {
		t.Errorf("file changed: %q, %v", b, err)
	}
}

func TestMkdirPrivateRejectsReparse(t *testing.T) {
	for _, l := range dirLinks {
		t.Run(l.name, func(t *testing.T) {
			root := t.TempDir()
			elsewhere := t.TempDir()
			seedTarget(t, elsewhere)
			linkPath := filepath.Join(root, "fazai")
			l.make(t, linkPath, elsewhere)
			if _, err := MkdirPrivate(root, "fazai", "codex"); !errors.Is(err, ErrReparse) {
				t.Errorf("MkdirPrivate through a link = %v, want ErrReparse", err)
			}
			if _, err := VerifyPrivateDir(root, "fazai", "codex"); !errors.Is(err, ErrReparse) {
				t.Errorf("VerifyPrivateDir through a link = %v, want ErrReparse", err)
			}
			if _, err := MkdirPrivate(linkPath, "codex"); !errors.Is(err, ErrReparse) {
				t.Errorf("MkdirPrivate with a link root = %v, want ErrReparse", err)
			}
			if err := VerifyPrivate(linkPath); !errors.Is(err, ErrReparse) {
				t.Errorf("VerifyPrivate(link) = %v, want ErrReparse", err)
			}
			// Nothing was created, changed or removed through the link.
			assertTargetIntact(t, elsewhere)
		})
	}
}

func TestRejectsUntrustedPaths(t *testing.T) {
	root := t.TempDir()
	roots := []string{"", `relative\dir`, `\no\drive`, `C:relative`, `\\server\share\x`,
		`\\?\` + root, `\\.\` + root, root + `:stream`, root + `\NUL`, root + `\COM` + "\u00b9", root + `\trail.`}
	for _, r := range roots {
		if _, err := MkdirPrivate(r, "x"); err == nil {
			t.Errorf("MkdirPrivate(%q) succeeded", r)
		}
		if err := VerifyPrivate(r); err == nil {
			t.Errorf("VerifyPrivate(%q) succeeded", r)
		}
	}
	for _, name := range []string{"..", `a\b`, "a/b", "a:b", "NUL", "lpt\u00b3", "x."} {
		if _, err := MkdirPrivate(root, name); err == nil {
			t.Errorf("MkdirPrivate(root, %q) succeeded", name)
		}
	}
	if _, err := MkdirPrivate(root); err == nil {
		t.Error("MkdirPrivate with no elements succeeded")
	}
}

func TestCreatePrivateFile(t *testing.T) {
	user := userSID(t)
	dir, err := MkdirPrivate(t.TempDir(), "p")
	if err != nil {
		t.Fatal(err)
	}
	f, err := CreatePrivateFile(dir, "secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("token"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	assertOnlyUser(t, filepath.Join(dir, "secret"), user, 0)
	if _, err := CreatePrivateFile(dir, "secret"); !errors.Is(err, os.ErrExist) {
		t.Errorf("second CreatePrivateFile = %v, want exist", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "secret")); string(b) != "token" {
		t.Errorf("existing file changed to %q", b)
	}

	broad := t.TempDir()
	setDACL(t, broad, "D:P(A;OICI;FA;;;"+user+")(A;OICI;FA;;;BU)")
	if _, err := CreatePrivateFile(broad, "secret"); !errors.Is(err, ErrNotPrivate) {
		t.Errorf("CreatePrivateFile in a broad directory = %v, want ErrNotPrivate", err)
	}
	if _, err := os.Lstat(filepath.Join(broad, "secret")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("created in a broad directory: %v", err)
	}
}

func TestWritePrivateFile(t *testing.T) {
	user := userSID(t)
	dir, err := MkdirPrivate(t.TempDir(), "p")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "settings.json")
	for _, content := range []string{"first", "second, longer"} {
		if err := WritePrivateFile(dir, "settings.json", []byte(content)); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != content {
			t.Fatalf("content = %q, %v, want %q", b, err, content)
		}
	}
	// The rename keeps the temporary file's own protected DACL.
	assertOnlyUser(t, path, user, 0)
	assertNoTemp(t, dir)
	// The rename works while a reader holds the old file open with delete sharing.
	r, err := openAny(path, windows.GENERIC_READ, allShare)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(r)
	if err := WritePrivateFile(dir, "settings.json", []byte("third")); err != nil {
		t.Fatalf("replace with an open reader: %v", err)
	}
	if err := WritePrivateFile(dir, "a:b", nil); err == nil {
		t.Error("WritePrivateFile accepted a stream name")
	}
	assertNoTemp(t, dir)
}

// setDACLHandle replaces the DACL of an open handle with the protected DACL in sddl. Access was
// checked when h was opened, so it works even after the DACL stops granting it.
func setDACLHandle(h windows.Handle, sddl string) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	err = windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
	runtime.KeepAlive(sd)
	return err
}

// tokenPrivilegesCap bounds the TOKEN_PRIVILEGES request; a token has a few dozen privileges at
// most, 12 bytes each.
const tokenPrivilegesCap = 64 << 10

// backupPrivilegeEnabled reports whether the process token has SeBackupPrivilege enabled, which
// with FILE_FLAG_BACKUP_SEMANTICS grants READ_CONTROL regardless of the DACL.
//
// TOKEN_PRIVILEGES on the wire: a little-endian ULONG PrivilegeCount, then PrivilegeCount
// LUID_AND_ATTRIBUTES of 12 bytes each (LUID LowPart uint32, HighPart int32; Attributes uint32),
// packed at 4-byte alignment on every architecture. It is decoded from bytes, without unsafe.
func backupPrivilegeEnabled(t *testing.T) bool {
	t.Helper()
	const entrySize = 12
	if size := binary.Size(windows.LUIDAndAttributes{}); size != entrySize {
		t.Fatalf("LUID_AND_ATTRIBUTES encodes as %d bytes, want %d", size, entrySize)
	}
	tok, err := windows.OpenCurrentProcessToken()
	if err != nil {
		t.Fatal(err)
	}
	defer tok.Close()
	name, err := windows.UTF16PtrFromString("SeBackupPrivilege")
	if err != nil {
		t.Fatal(err)
	}
	var luid windows.LUID
	if err := windows.LookupPrivilegeValue(nil, name, &luid); err != nil {
		t.Fatal(err)
	}
	var need uint32
	err = windows.GetTokenInformation(tok, windows.TokenPrivileges, nil, 0, &need)
	if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) || need < 4 || need > tokenPrivilegesCap {
		t.Fatalf("size token privileges: %d bytes, %v", need, err)
	}
	buf := make([]byte, need)
	var n uint32
	if err := windows.GetTokenInformation(tok, windows.TokenPrivileges, &buf[0], uint32(len(buf)), &n); err != nil {
		t.Fatal(err)
	}
	if n < 4 || n > need {
		t.Fatalf("token privileges returned %d bytes for a %d-byte buffer", n, len(buf))
	}
	buf = buf[:n]
	count := binary.LittleEndian.Uint32(buf)
	if count > (n-4)/entrySize {
		t.Fatalf("token privileges claim %d entries in %d bytes", count, n)
	}
	enabled := false
	for i := uint32(0); i < count; i++ {
		var p windows.LUIDAndAttributes
		off := 4 + i*entrySize
		if _, err := binary.Decode(buf[off:off+entrySize], binary.LittleEndian, &p); err != nil {
			t.Fatalf("decode privilege %d: %v", i, err)
		}
		if p.Luid == luid && p.Attributes&windows.SE_PRIVILEGE_ENABLED != 0 {
			enabled = true
		}
	}
	return enabled
}

func TestVerifyPrivateDenied(t *testing.T) {
	user := userSID(t)
	dir, err := MkdirPrivate(t.TempDir(), "p")
	if err != nil {
		t.Fatal(err)
	}
	// Owned by the current user, private from creation.
	f, err := CreatePrivateFile(dir, "locked")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "locked")
	// The cleanup handle is opened before the DACL is restricted, so it keeps WRITE_DAC and
	// READ_CONTROL to restore a usable DACL for t.TempDir's removal. The handle is closed even
	// when the restore fails.
	h, err := openAny(file, windows.WRITE_DAC|windows.READ_CONTROL, allShare)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer windows.CloseHandle(h)
		if err := setDACLHandle(h, "D:P(A;;FA;;;"+user+")"); err != nil {
			t.Errorf("restore the fixture DACL: %v", err)
		}
	})
	// Deny READ_CONTROL to the user's SID and to OWNER RIGHTS (S-1-3-4), which replaces the
	// owner's implicit READ_CONTROL and WRITE_DAC; the user's ACE grants the rest.
	if err := setDACLHandle(h, "D:P(D;;RC;;;"+user+")(D;;RC;;;S-1-3-4)(A;;FA;;;"+user+")"); err != nil {
		t.Fatalf("restrict the fixture DACL: %v", err)
	}

	// Check the fixture independently, with the same open VerifyPrivate makes. Only an enabled
	// backup privilege, confirmed from the token, may explain an open that succeeds.
	probe, err := openAny(file, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, allShare)
	if err == nil {
		windows.CloseHandle(probe)
		if backupPrivilegeEnabled(t) {
			t.Skip("SeBackupPrivilege is enabled: backup semantics read the DACL despite the deny")
		}
		t.Fatal("the fixture DACL does not deny READ_CONTROL to this token")
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("probe open = %v, want access denied", err)
	}
	if _, err := windows.GetNamedSecurityInfo(file, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("reading the fixture DACL = %v, want access denied", err)
	}

	err = VerifyPrivate(file)
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("VerifyPrivate(unreadable DACL) = %v, want permission denied", err)
	}
	if errors.Is(err, ErrNotPrivate) || errors.Is(err, ErrReparse) {
		t.Fatalf("VerifyPrivate(unreadable DACL) = %v, want only the access error", err)
	}
}

// TestCreateAddsAccessItNeeds: a handle opened for writing only must still pass the kind check
// (FILE_READ_ATTRIBUTES) and the DACL check (READ_CONTROL). Before the fix every temporary file
// failed with "file information: Access is denied".
func TestCreateAddsAccessItNeeds(t *testing.T) {
	user := userSID(t)
	dir, err := MkdirPrivate(t.TempDir(), "p")
	if err != nil {
		t.Fatal(err)
	}
	d, _, err := openPrivateDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(d.h)
	for _, tc := range []struct {
		name   string
		access uint32
	}{
		{"write-data", windows.FILE_WRITE_DATA},
		{"generic-write", windows.GENERIC_WRITE},
		{"temp", tempAccess},
	} {
		f, err := d.create(tc.name, user, tc.access, 0)
		if err != nil {
			t.Fatalf("create with %s access: %v", tc.name, err)
		}
		if _, err := f.Write([]byte("x")); err != nil {
			t.Errorf("write with %s access: %v", tc.name, err)
		}
		if err := discard(f); err != nil {
			t.Errorf("discard with %s access: %v", tc.name, err)
		}
		if _, err := os.Lstat(filepath.Join(dir, tc.name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s file left after discard: %v", tc.name, err)
		}
	}
	existing := filepath.Join(dir, "existing")
	if err := os.WriteFile(existing, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := ntCreate(d.h, "existing", windows.FILE_WRITE_DATA, allShare, windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, nil)
	if err != nil {
		t.Fatalf("open an existing file for writing only: %v", err)
	}
	windows.CloseHandle(h)
	assertNoTemp(t, dir)
}

func TestReadFileNoFollow(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(file, []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int64{5, 6, math.MaxInt64} {
		if b, err := ReadFileNoFollow(file, limit); err != nil || string(b) != "12345" {
			t.Errorf("ReadFileNoFollow(limit %d) = %q, %v", limit, b, err)
		}
	}
	if _, err := ReadFileNoFollow(file, 4); err == nil {
		t.Error("ReadFileNoFollow ignored the limit")
	}
	if _, err := ReadFileNoFollow(file, -1); err == nil {
		t.Error("ReadFileNoFollow accepted a negative limit")
	}
	if _, err := ReadFileNoFollow(dir, 100); err == nil {
		t.Error("ReadFileNoFollow read a directory")
	}
	if _, err := ReadFileNoFollow(filepath.Join(dir, "missing"), 100); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ReadFileNoFollow(missing) = %v, want not exist", err)
	}
	if err := os.Symlink(file, filepath.Join(dir, "link")); err == nil {
		if _, err := ReadFileNoFollow(filepath.Join(dir, "link"), 100); !errors.Is(err, ErrReparse) {
			t.Errorf("ReadFileNoFollow(symlink) = %v, want ErrReparse", err)
		}
	}
}

// aceShape describes a DACL for test logs without leaking account SIDs: each ACE's type, flags
// and mask, with its SID shown only as "user", "SY", "BA" or "other".
func aceShape(v securityView, user string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "protected=%v present=%v %d ACEs", v.Protected, v.DACLPresent, len(v.ACEs))
	for _, e := range v.ACEs {
		who := "other"
		switch {
		case strings.EqualFold(e.SID, sidLocalSystem):
			who = "SY"
		case strings.EqualFold(e.SID, sidAdministrators):
			who = "BA"
		case strings.EqualFold(e.SID, user):
			who = "user"
		}
		fmt.Fprintf(&b, " [type=%#x flags=%#x mask=%#x %s]", e.Type, e.Flags, e.Mask, who)
	}
	return b.String()
}

// replaceFixture makes target with content in a fresh directory that is private and user-only
// with inheritable ACEs, as the profile folder of a CLI's credentials is, so the target's DACL is
// inherited and private whatever the machine's temp folder allows.
func replaceFixture(t *testing.T, content string) (string, string) {
	t.Helper()
	dir, err := MkdirPrivate(t.TempDir(), "src")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, target
}

func assertContent(t *testing.T, path, want string) {
	t.Helper()
	if b, err := os.ReadFile(path); err != nil || string(b) != want {
		t.Errorf("%s = %q, %v, want %q", path, b, err, want)
	}
}

func TestReplaceFileKeepACLProtected(t *testing.T) {
	user := userSID(t)
	dir, target := replaceFixture(t, "old")
	setDACL(t, target, "D:P(A;;FA;;;"+user+")(A;;FA;;;SY)")
	before := securityOf(t, target)
	var seen string
	err := ReplaceFileKeepACL(target, []byte("new"), 1<<10, func(cur []byte) error {
		seen = string(cur)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen != "old" {
		t.Errorf("check saw %q, want old", seen)
	}
	assertContent(t, target, "new")
	if after := securityOf(t, target); !sameDACL(after, before) {
		t.Errorf("DACL changed from %+v to %+v", before, after)
	}
	assertNoTemp(t, dir)
}

func TestReplaceFileKeepACLInherited(t *testing.T) {
	// The default case: a profile file whose DACL is inherited from its folder.
	user := userSID(t)
	dir, target := replaceFixture(t, "old")
	before := securityOf(t, target)
	if before.Protected || len(before.ACEs) != 1 || before.ACEs[0].Flags != windows.INHERITED_ACE ||
		!strings.EqualFold(before.ACEs[0].SID, user) {
		t.Fatalf("fixture DACL = %+v, want one ACE for the user inherited from the private folder", before)
	}
	if err := ReplaceFileKeepACL(target, []byte("new"), 1<<10, func([]byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	assertContent(t, target, "new")
	if after := securityOf(t, target); !sameDACL(after, before) {
		t.Errorf("DACL changed from %+v to %+v", before, after)
	}
	assertNoTemp(t, dir)
}

func TestReplaceFileKeepACLRefusals(t *testing.T) {
	user := userSID(t)
	veto := errors.New("source changed")
	tests := []struct {
		name  string
		setup func(t *testing.T, target string)
		limit int64
		check func([]byte) error
		want  error
	}{
		{"nil check", nil, 1 << 10, nil, nil},
		{"veto", nil, 1 << 10, func([]byte) error { return veto }, veto},
		{"over limit", nil, 2, func([]byte) error { return nil }, nil},
		{"broad target", func(t *testing.T, target string) {
			setDACL(t, target, "D:P(A;;FA;;;"+user+")(A;;FR;;;WD)")
		}, 1 << 10, func([]byte) error { return nil }, ErrNotPrivate},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, target := replaceFixture(t, "old")
			if tt.setup != nil {
				tt.setup(t, target)
			}
			before := sddlOf(t, target)
			err := ReplaceFileKeepACL(target, []byte("new"), tt.limit, tt.check)
			if err == nil || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Fatalf("ReplaceFileKeepACL = %v, want %v", err, tt.want)
			}
			assertContent(t, target, "old")
			if after := sddlOf(t, target); after != before {
				t.Errorf("DACL changed from %s to %s", before, after)
			}
			assertNoTemp(t, dir)
		})
	}
}

func TestReplaceFileKeepACLRejectsReparse(t *testing.T) {
	accept := func([]byte) error { return nil }
	t.Run("file symlink", func(t *testing.T) {
		dir, target := replaceFixture(t, "old")
		linkPath := filepath.Join(dir, "link.json")
		symlink(t, linkPath, target)
		if err := ReplaceFileKeepACL(linkPath, []byte("new"), 1<<10, accept); !errors.Is(err, ErrReparse) {
			t.Errorf("ReplaceFileKeepACL(symlink) = %v, want ErrReparse", err)
		}
		assertContent(t, target, "old")
		assertEntries(t, dir, "auth.json", "link.json")
	})
	// A link in place of the target's directory is refused too.
	for _, l := range dirLinks {
		t.Run("directory "+l.name, func(t *testing.T) {
			dir, target := replaceFixture(t, "old")
			before := sddlOf(t, target)
			linkDir := filepath.Join(t.TempDir(), "d")
			l.make(t, linkDir, dir)
			if err := ReplaceFileKeepACL(filepath.Join(linkDir, "auth.json"), []byte("new"), 1<<10, accept); !errors.Is(err, ErrReparse) {
				t.Errorf("ReplaceFileKeepACL through a directory link = %v, want ErrReparse", err)
			}
			assertContent(t, target, "old")
			if after := sddlOf(t, target); after != before {
				t.Errorf("DACL changed from %s to %s", before, after)
			}
			assertEntries(t, dir, "auth.json")
		})
	}
}

// renameOver replaces to with from by handle, as another writer's atomic save would.
func renameOver(t *testing.T, from, to string) {
	t.Helper()
	h, err := openAny(from, windows.DELETE|windows.SYNCHRONIZE, allShare)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	dh, err := openAny(filepath.Dir(to), dirAccess, allShare)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(dh)
	if err := renameAt(h, dh, filepath.Base(to)); err != nil {
		t.Fatalf("rename %s over %s: %v", from, to, err)
	}
}

func TestReplaceFileKeepACLConflicts(t *testing.T) {
	user := userSID(t)
	t.Run("writes in place are blocked", func(t *testing.T) {
		dir, target := replaceFixture(t, "old")
		err := ReplaceFileKeepACL(target, []byte("new"), 1<<10, func([]byte) error {
			if err := os.WriteFile(target, []byte("theirs"), 0o600); err == nil {
				t.Error("a writer opened the target during the check")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		assertContent(t, target, "new")
		assertNoTemp(t, dir)
	})
	t.Run("replaced by another file", func(t *testing.T) {
		dir, target := replaceFixture(t, "old")
		other := filepath.Join(dir, "other.json")
		if err := os.WriteFile(other, []byte("refreshed elsewhere"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := ReplaceFileKeepACL(target, []byte("new"), 1<<10, func([]byte) error {
			renameOver(t, other, target)
			return nil
		})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("ReplaceFileKeepACL = %v, want ErrConflict", err)
		}
		assertContent(t, target, "refreshed elsewhere")
		assertNoTemp(t, dir)
	})
	t.Run("replaced by identical bytes", func(t *testing.T) {
		// Same content, different file: identity alone must catch it.
		dir, target := replaceFixture(t, "old")
		other := filepath.Join(dir, "other.json")
		if err := os.WriteFile(other, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := ReplaceFileKeepACL(target, []byte("new"), 1<<10, func([]byte) error {
			renameOver(t, other, target)
			return nil
		})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("ReplaceFileKeepACL = %v, want ErrConflict", err)
		}
		assertContent(t, target, "old")
		assertNoTemp(t, dir)
	})
	t.Run("DACL changed", func(t *testing.T) {
		// The change must grant a trusted SID distinct from the user: adding SYSTEM when the
		// test runs as SYSTEM is folded into the existing grant and changes nothing.
		other := sidLocalSystem
		if strings.EqualFold(user, sidLocalSystem) {
			other = sidAdministrators
		}
		dir, target := replaceFixture(t, "old")
		setDACL(t, target, "D:P(A;;FA;;;"+user+")")
		before := securityOf(t, target)
		t.Logf("before: %s", aceShape(before, user))

		// Diagnostic only: the previous fixture's change (SY added for the user), on a scratch
		// file, shows whether it was normalized away for this token.
		scratch := filepath.Join(dir, "scratch")
		if err := os.WriteFile(scratch, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		setDACL(t, scratch, "D:P(A;;FA;;;"+user+")(A;;FA;;;SY)")
		old := securityOf(t, scratch)
		t.Logf("previous fixture change: %s, identical to before: %v", aceShape(old, user), sameDACL(old, before))
		if err := os.Remove(scratch); err != nil {
			t.Fatal(err)
		}

		var changed securityView
		err := ReplaceFileKeepACL(target, []byte("new"), 1<<10, func([]byte) error {
			setDACL(t, target, "D:P(A;;FA;;;"+user+")(A;;FA;;;"+other+")")
			changed = securityOf(t, target)
			return nil
		})
		t.Logf("changed: %s", aceShape(changed, user))
		if sameDACL(changed, before) || len(changed.ACEs) != 2 {
			t.Fatalf("the fixture change left the DACL as it was: %s", aceShape(changed, user))
		}
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("ReplaceFileKeepACL = %v, want ErrConflict", err)
		}
		if after := securityOf(t, target); !sameDACL(after, changed) {
			t.Errorf("DACL after the conflict = %s, want the concurrent change %s", aceShape(after, user), aceShape(changed, user))
		}
		assertContent(t, target, "old")
		assertNoTemp(t, dir)
	})
	t.Run("removed", func(t *testing.T) {
		dir, target := replaceFixture(t, "old")
		err := ReplaceFileKeepACL(target, []byte("new"), 1<<10, func([]byte) error {
			// Delete sharing lets the target be deleted (POSIX semantics on current Windows).
			if err := os.Remove(target); err != nil {
				t.Errorf("delete the open target: %v", err)
			}
			return nil
		})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("ReplaceFileKeepACL = %v, want ErrConflict", err)
		}
		if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("target recreated: %v", err)
		}
		assertNoTemp(t, dir)
	})
}

func TestDiscardReportsFailure(t *testing.T) {
	dir, err := MkdirPrivate(t.TempDir(), "p")
	if err != nil {
		t.Fatal(err)
	}
	// A handle without DELETE access cannot mark the file for deletion: discard must say so.
	path := filepath.Join(dir, "kept")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := discard(f); err == nil {
		t.Fatal("discard without DELETE access reported success")
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("file gone after a failed discard: %v", err)
	}
	// With DELETE access the file goes.
	g, err := CreatePrivateFile(dir, "gone")
	if err != nil {
		t.Fatal(err)
	}
	if err := discard(g); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "gone")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("discarded file still exists: %v", err)
	}
}

// The SID readers agree with the known fields of a SID held in Go memory, where x/sys's own
// accessors abort a race build.
func TestSIDReaders(t *testing.T) {
	for _, c := range []struct {
		sid  string
		auth windows.SidIdentifierAuthority
		sub  []uint32
	}{
		{"S-1-5-21-1-2-3-1001", windows.SECURITY_NT_AUTHORITY, []uint32{21, 1, 2, 3, 1001}},
		{"S-1-5-18", windows.SECURITY_NT_AUTHORITY, []uint32{18}},
		{"S-1-1-0", windows.SECURITY_WORLD_SID_AUTHORITY, []uint32{0}},
	} {
		sid, err := windows.StringToSid(c.sid)
		if err != nil {
			t.Fatal(err)
		}
		if n := sidSubAuthorityCount(sid); int(n) != len(c.sub) {
			t.Errorf("%s: %d sub-authorities, want %d", c.sid, n, len(c.sub))
		}
		if a := sidAuthority(sid); a != c.auth {
			t.Errorf("%s: authority %v, want %v", c.sid, a, c.auth)
		}
		if sub := sidSubAuthorities(sid); !slices.Equal(sub, c.sub) {
			t.Errorf("%s: sub-authorities %v, want %v", c.sid, sub, c.sub)
		}
	}
}

// aceSID bounds every SID read by the ACE's own size and rejects a malformed SID before
// formatting it, on an ACE held in Go memory: the race build's checkptr sees each read.
func TestACESIDRejectsMalformedSIDs(t *testing.T) {
	type sidBytes struct {
		rev, count byte
		auth       [6]byte
		subs       []uint32
	}
	nt := [6]byte{0, 0, 0, 0, 0, 5}
	for _, c := range []struct {
		name    string
		aceSize uint16
		sid     sidBytes
		want    string // the SID string, or a fragment of the error
		ok      bool
	}{
		{"local system", 20, sidBytes{1, 1, nt, []uint32{18}}, "S-1-5-18", true},
		{"padded", 24, sidBytes{1, 1, nt, []uint32{18}}, "S-1-5-18", true},
		{"account", 36, sidBytes{1, 5, nt, []uint32{21, 1, 2, 3, 1001}}, "S-1-5-21-1-2-3-1001", true},
		{"no room for the header", 15, sidBytes{1, 1, nt, []uint32{18}}, "too short for a SID", false},
		{"empty ACE", 0, sidBytes{1, 1, nt, []uint32{18}}, "too short for a SID", false},
		{"count past the ACE", 20, sidBytes{1, 2, nt, []uint32{21, 1}}, "too short for its 16-byte SID", false},
		{"count past the maximum", 128, sidBytes{1, 16, nt, make([]uint32, 16)}, "more than 15", false},
		{"count 255", 128, sidBytes{1, 255, nt, nil}, "more than 15", false},
		{"revision 2", 20, sidBytes{2, 1, nt, []uint32{18}}, "invalid SID", false},
		{"revision 0", 20, sidBytes{0, 1, nt, []uint32{18}}, "invalid SID", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			// Word-aligned like an ACL, and larger than every AceSize above, so the only bound on
			// a read is the one aceSID applies.
			words := new([64]uint32)
			buf := unsafe.Slice((*byte)(unsafe.Pointer(words)), len(words)*4)
			binary.LittleEndian.PutUint16(buf[2:], c.aceSize)
			buf[8], buf[9] = c.sid.rev, c.sid.count
			copy(buf[10:16], c.sid.auth[:])
			for i, s := range c.sid.subs {
				binary.LittleEndian.PutUint32(buf[16+4*i:], s)
			}
			// Filler where a read past AceSize would land: a parsed SID would show it.
			for i := 16 + 4*len(c.sid.subs); i < len(buf); i++ {
				buf[i] = 0xee
			}
			got, err := aceSID((*windows.ACCESS_ALLOWED_ACE)(unsafe.Pointer(words)), 7)
			runtime.KeepAlive(words)
			if c.ok {
				if err != nil || got != c.want {
					t.Fatalf("aceSID = %q, %v, want %q", got, err, c.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "ACE 7") {
				t.Fatalf("aceSID = %q, %v, want an ACE 7 error containing %q", got, err, c.want)
			}
		})
	}
}
