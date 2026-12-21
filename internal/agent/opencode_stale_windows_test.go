package agent

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// newStaleOpenCodeRootForTest makes a session root exactly as a launch does, locks it, then
// releases the lock without removing the tree: what a crashed daemon leaves behind.
func newStaleOpenCodeRootForTest(t *testing.T, local string) string {
	t.Helper()
	priv, err := newPrivateDirIn([]string{local}, openCodeSessionMemoryPrefix)
	if err != nil {
		t.Fatal(err)
	}
	release, err := lockOpenCodeSession(priv)
	if err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"cwd", filepath.Join("data-home", "opencode", "nested")} {
		if err := os.MkdirAll(filepath.Join(priv.root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{filepath.Join("data-home", "opencode", "opencode.db"), filepath.Join("data-home", "opencode", "nested", "x")} {
		if err := os.WriteFile(filepath.Join(priv.root, file), []byte("private-login-db"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return priv.root
}

// renameStaleRootForTest gives a released stale root a fixed name, so NTFS's sorted listing
// order is known.
func renameStaleRootForTest(t *testing.T, root, suffix string) string {
	t.Helper()
	renamed := filepath.Join(filepath.Dir(root), openCodeSessionMemoryPrefix+suffix)
	if err := os.Rename(root, renamed); err != nil {
		t.Fatal(err)
	}
	return renamed
}

func requireExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("%s is gone: %v", path, err)
	}
}

func requireGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s still exists (%v)", path, err)
	}
}

// Directory junctions need no privilege, so every account (CI included) gets real reparse
// fixtures; they are made with typed DeviceIoControl calls, never cmd.exe. A mount-point
// REPARSE_DATA_BUFFER (ntifs.h), little-endian, built as bytes:
//
//	0   ULONG   ReparseTag             IO_REPARSE_TAG_MOUNT_POINT
//	4   USHORT  ReparseDataLength      bytes after the 8-byte header
//	6   USHORT  Reserved               0
//	8   USHORT  SubstituteNameOffset   bytes into PathBuffer
//	10  USHORT  SubstituteNameLength   bytes, terminator excluded
//	12  USHORT  PrintNameOffset        bytes into PathBuffer
//	14  USHORT  PrintNameLength        bytes, terminator excluded
//	16  WCHAR   PathBuffer[]           substitute name, NUL, print name, NUL
const (
	openCodeReparseHeaderSize    = 8
	openCodeMountPointHeaderSize = 16
	openCodeNTPrefix             = `\??\`
)

func openCodeEncodeMountPoint(target string) ([]byte, error) {
	if strings.ContainsRune(target, 0) || !filepath.IsAbs(target) || len(filepath.VolumeName(target)) != 2 {
		return nil, fmt.Errorf("junction target %q is not an absolute drive path", target)
	}
	sub := utf16.Encode([]rune(openCodeNTPrefix + target))
	prn := utf16.Encode([]rune(target))
	subBytes, printBytes := 2*len(sub), 2*len(prn)
	total := openCodeMountPointHeaderSize + subBytes + 2 + printBytes + 2
	if total > windows.MAXIMUM_REPARSE_DATA_BUFFER_SIZE {
		return nil, fmt.Errorf("junction target %q is too long", target)
	}
	b := make([]byte, total)
	le := binary.LittleEndian
	le.PutUint32(b[0:], windows.IO_REPARSE_TAG_MOUNT_POINT)
	le.PutUint16(b[4:], uint16(total-openCodeReparseHeaderSize))
	le.PutUint16(b[8:], 0)
	le.PutUint16(b[10:], uint16(subBytes))
	le.PutUint16(b[12:], uint16(subBytes+2))
	le.PutUint16(b[14:], uint16(printBytes))
	for i, c := range sub {
		le.PutUint16(b[openCodeMountPointHeaderSize+2*i:], c)
	}
	for i, c := range prn {
		le.PutUint16(b[openCodeMountPointHeaderSize+subBytes+2+2*i:], c)
	}
	return b, nil
}

// openCodeOpenLinkForTest opens path itself for writing its reparse data, never its target.
func openCodeOpenLinkForTest(path string) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(p, windows.GENERIC_WRITE, openCodeAllShare, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
}

// openCodeJunctionForTest makes linkPath a directory junction to target and proves it is one.
// Any failure fails the test: junctions need no privilege. Cleanup removes the reparse point
// through a handle that does not follow it, if the code under test has not already removed it.
func openCodeJunctionForTest(t *testing.T, linkPath, target string) {
	t.Helper()
	buf, err := openCodeEncodeMountPoint(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(linkPath, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { openCodeRemoveJunctionForTest(t, linkPath) })
	h, err := openCodeOpenLinkForTest(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	var n uint32
	err = windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, &buf[0], uint32(len(buf)), nil, 0, &n, nil)
	_ = windows.CloseHandle(h)
	if err != nil {
		t.Fatalf("make the junction %s to %s: %v", linkPath, target, err)
	}
	info, err := openCodeStatForTest(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	want := uint32(windows.FILE_ATTRIBUTE_REPARSE_POINT | windows.FILE_ATTRIBUTE_DIRECTORY)
	if info.FileAttributes&want != want {
		t.Fatalf("junction %s has attributes %#x, want a directory reparse point", linkPath, info.FileAttributes)
	}
}

func openCodeRemoveJunctionForTest(t *testing.T, linkPath string) {
	t.Helper()
	h, err := openCodeOpenLinkForTest(linkPath)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return
	}
	if err != nil {
		t.Errorf("open the junction %s for removal: %v", linkPath, err)
		return
	}
	hdr := make([]byte, openCodeReparseHeaderSize)
	binary.LittleEndian.PutUint32(hdr, windows.IO_REPARSE_TAG_MOUNT_POINT)
	var n uint32
	err = windows.DeviceIoControl(h, windows.FSCTL_DELETE_REPARSE_POINT, &hdr[0], uint32(len(hdr)), nil, 0, &n, nil)
	_ = windows.CloseHandle(h)
	if err != nil && !errors.Is(err, windows.ERROR_NOT_A_REPARSE_POINT) {
		t.Errorf("delete the junction %s: %v", linkPath, err)
		return
	}
	p, err := windows.UTF16PtrFromString(linkPath)
	if err != nil {
		t.Error(err)
		return
	}
	if err := windows.RemoveDirectory(p); err != nil {
		t.Errorf("remove the junction directory %s: %v", linkPath, err)
	}
}

// openCodeSymlinkForTest makes a symbolic link. Only a missing privilege (no Developer Mode or
// SeCreateSymbolicLinkPrivilege) is tolerated, reported as false; any other failure fails.
func openCodeSymlinkForTest(t *testing.T, linkPath, target string) bool {
	t.Helper()
	if err := os.Symlink(target, linkPath); err != nil {
		if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
			t.Logf("symlink %s not made, privilege not held: %v", linkPath, err)
			return false
		}
		t.Fatalf("make the symlink %s to %s: %v", linkPath, target, err)
	}
	return true
}

func openCodeStatForTest(path string) (windows.ByHandleFileInformation, error) {
	f, info, err := openCodeOpenNoFollow(path, windows.FILE_READ_ATTRIBUTES, openCodeAllShare)
	if err != nil {
		return info, err
	}
	_ = f.Close()
	return info, nil
}

func TestCleanupStaleOpenCodeWindowsRemovesStaleRoot(t *testing.T) {
	local := t.TempDir()
	root := newStaleOpenCodeRootForTest(t, local)
	if err := (openCodeStaleCleaner{}).clean(local); err != nil {
		t.Fatalf("clean: %v", err)
	}
	requireGone(t, root)
	requireExists(t, filepath.Join(local, "fazai", "private"))
	// The exported entry point resolves LOCALAPPDATA from the environment.
	root = newStaleOpenCodeRootForTest(t, local)
	if err := CleanupStaleOpenCodeDirs([]string{"LocalAppData=" + local}); err != nil {
		t.Fatalf("CleanupStaleOpenCodeDirs: %v", err)
	}
	requireGone(t, root)
}

func TestCleanupStaleOpenCodeWindowsAbsentFolderCreatesNothing(t *testing.T) {
	local := t.TempDir()
	if err := (openCodeStaleCleaner{}).clean(local); err != nil {
		t.Fatalf("clean: %v", err)
	}
	requireGone(t, filepath.Join(local, "fazai"))
}

func TestCleanupStaleOpenCodeWindowsSkipsLiveRootUntilReleased(t *testing.T) {
	local := t.TempDir()
	priv, err := newPrivateDirIn([]string{local}, openCodeSessionMemoryPrefix)
	if err != nil {
		t.Fatal(err)
	}
	release, err := lockOpenCodeSession(priv)
	if err != nil {
		t.Fatal(err)
	}
	// Released on every exit, a Fatal included, so TempDir cleanup is never blocked; release
	// is idempotent.
	t.Cleanup(func() { _ = release() })
	if err := (openCodeStaleCleaner{}).clean(local); err != nil {
		t.Fatalf("clean with live session: %v", err)
	}
	requireExists(t, filepath.Join(priv.root, openCodeSessionLockName))
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatalf("second release: %v", err)
	}
	if err := (openCodeStaleCleaner{}).clean(local); err != nil {
		t.Fatalf("clean after release: %v", err)
	}
	requireGone(t, priv.root)
}

func TestCleanupStaleOpenCodeWindowsLeavesUnverifiedRoots(t *testing.T) {
	local := t.TempDir()
	parent := filepath.Join(local, "fazai", "private")

	unmarked, err := newPrivateDirIn([]string{local}, openCodeSessionMemoryPrefix)
	if err != nil {
		t.Fatal(err)
	}

	badMagic := newStaleOpenCodeRootForTest(t, local)
	if err := os.WriteFile(filepath.Join(badMagic, openCodeSessionLockName), []byte("not a marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	linked := newStaleOpenCodeRootForTest(t, local)
	// The second link lives in this test's own temp folder (same volume as local).
	if err := os.Link(filepath.Join(linked, openCodeSessionLockName), filepath.Join(t.TempDir(), "second-link")); err != nil {
		t.Fatal(err)
	}

	dirMarker, err := newPrivateDirIn([]string{local}, openCodeSessionMemoryPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dirMarker.root, openCodeSessionLockName), 0o700); err != nil {
		t.Fatal(err)
	}

	foreign := newStaleOpenCodeRootForTest(t, local)
	setBroadDACLForTest(t, foreign)

	notPrefixed := filepath.Join(parent, "fazai-other-session")
	if err := os.Mkdir(notPrefixed, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := (openCodeStaleCleaner{}).clean(local); err != nil {
		t.Fatalf("clean: %v", err)
	}
	for _, root := range []string{unmarked.root, badMagic, linked, dirMarker.root, foreign, notPrefixed} {
		requireExists(t, root)
	}
	requireExists(t, filepath.Join(badMagic, "data-home", "opencode", "opencode.db"))
	requireExists(t, filepath.Join(foreign, "data-home", "opencode", "opencode.db"))
}

func TestCleanupStaleOpenCodeWindowsNeverEntersReparsePoints(t *testing.T) {
	local := t.TempDir()
	outside := t.TempDir()
	victim := filepath.Join(outside, "keep.txt")
	if err := os.WriteFile(victim, []byte("outside the session"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := newStaleOpenCodeRootForTest(t, local)
	openCodeJunctionForTest(t, filepath.Join(root, "cwd", "junction"), outside)
	openCodeSymlinkForTest(t, filepath.Join(root, "cwd", "dirlink"), outside)
	openCodeSymlinkForTest(t, filepath.Join(root, "cwd", "filelink"), victim)

	// A candidate root that is itself a junction to a folder holding a valid stale root.
	decoy := newStaleOpenCodeRootForTest(t, t.TempDir())
	junctionRoot := filepath.Join(local, "fazai", "private", openCodeSessionMemoryPrefix+"junction")
	openCodeJunctionForTest(t, junctionRoot, decoy)

	if err := (openCodeStaleCleaner{}).clean(local); err != nil {
		t.Fatalf("clean: %v", err)
	}
	requireGone(t, root)
	if got, err := os.ReadFile(victim); err != nil || string(got) != "outside the session" {
		t.Errorf("file outside the session changed: %q, %v", got, err)
	}
	requireExists(t, junctionRoot)
	requireExists(t, filepath.Join(decoy, openCodeSessionLockName))
	requireExists(t, filepath.Join(decoy, "data-home", "opencode", "opencode.db"))
}

func TestCleanupStaleOpenCodeWindowsRefusesReparsePrivateParent(t *testing.T) {
	local := t.TempDir()
	elsewhere := t.TempDir()
	root := newStaleOpenCodeRootForTest(t, elsewhere)
	// LOCALAPPDATA\fazai is a junction to another folder holding a genuine stale root.
	openCodeJunctionForTest(t, filepath.Join(local, "fazai"), filepath.Join(elsewhere, "fazai"))
	if err := (openCodeStaleCleaner{}).clean(local); err == nil {
		t.Fatal("clean followed a junction in the private folder chain")
	}
	requireExists(t, filepath.Join(root, openCodeSessionLockName))
	requireExists(t, filepath.Join(root, "data-home", "opencode", "opencode.db"))
}

func TestCleanupStaleOpenCodeWindowsKeepsMarkerAfterPartialFailure(t *testing.T) {
	local := t.TempDir()
	root := newStaleOpenCodeRootForTest(t, local)
	busy := filepath.Join(root, "cwd", "busy")
	if err := os.WriteFile(busy, []byte("held"), 0o600); err != nil {
		t.Fatal(err)
	}
	// An open without delete sharing, as a process still using the tree would hold.
	p, err := windows.UTF16PtrFromString(busy)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var closeOnce sync.Once
	closeBusy := func() error {
		var err error
		closeOnce.Do(func() { err = windows.CloseHandle(h) })
		return err
	}
	t.Cleanup(func() { _ = closeBusy() })
	if err := (openCodeStaleCleaner{}).clean(local); err == nil {
		t.Fatal("clean succeeded while a file in the tree could not be deleted")
	}
	requireExists(t, busy)
	requireExists(t, filepath.Join(root, openCodeSessionLockName))
	if err := closeBusy(); err != nil {
		t.Fatal(err)
	}
	if err := (openCodeStaleCleaner{}).clean(local); err != nil {
		t.Fatalf("retry: %v", err)
	}
	requireGone(t, root)
}

func TestCleanupStaleOpenCodeWindowsNeverChangesReadOnlyFiles(t *testing.T) {
	local := t.TempDir()
	root := newStaleOpenCodeRootForTest(t, local)
	inside := filepath.Join(root, "cwd", "readonly")
	if err := os.WriteFile(inside, []byte("ro"), 0o400); err != nil {
		t.Fatal(err)
	}
	// A read-only file in this test's own temp folder, hard-linked into the tree: its attribute
	// is shared by both names, so clearing it to delete the inner link would change it.
	outside := filepath.Join(t.TempDir(), "external")
	if err := os.WriteFile(outside, []byte("outside"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(outside, filepath.Join(root, "cwd", "external-link")); err != nil {
		t.Fatal(err)
	}
	if err := (openCodeStaleCleaner{}).clean(local); err == nil {
		t.Fatal("clean reported success with read-only files it may not delete")
	}
	requireExists(t, filepath.Join(root, openCodeSessionLockName))
	for _, p := range []string{inside, outside} {
		st, err := os.Lstat(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if st.Mode().Perm()&0o200 != 0 {
			t.Errorf("%s lost its read-only attribute", p)
		}
	}
	if got, err := os.ReadFile(outside); err != nil || string(got) != "outside" {
		t.Errorf("outside file changed: %q, %v", got, err)
	}
}

// countOpenCodeEntriesForTest counts the entries below root, marker excluded.
func countOpenCodeEntriesForTest(t *testing.T, root string) int {
	t.Helper()
	n := -1 // the root itself
	if err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() != openCodeSessionLockName {
			n++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// emptyOpenCodeWindowsDirForTest runs the tree walk on a pinned stale root without a marker hold.
func emptyOpenCodeWindowsDirForTest(t *testing.T, root string, budget *int) error {
	t.Helper()
	pin, _, err := openCodePinDir(root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Close()
	return emptyOpenCodeWindowsDir(pin, root, 0, openCodeFileID{}, budget)
}

func TestCleanupStaleOpenCodeWindowsBudgetNestedThenSibling(t *testing.T) {
	local := t.TempDir()
	root := newStaleOpenCodeRootForTest(t, local)
	// "a" sorts first and its subtree holds more entries than are left; siblings follow it.
	deep := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"1", "2", "3", "4", "5"} {
		if err := os.WriteFile(filepath.Join(deep, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"y", "z"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The root lists a, cwd, data-home, y, z (5); "a" lists b (1); b's five are over what is left.
	budget := 6
	if err := emptyOpenCodeWindowsDirForTest(t, root, &budget); err == nil {
		t.Fatal("emptying over the budget succeeded")
	}
	if budget != 0 {
		t.Fatalf("budget = %d after overrun, want exactly 0 (spent, never negative)", budget)
	}
	requireExists(t, filepath.Join(root, openCodeSessionLockName))
	requireExists(t, filepath.Join(deep, "1"))

	if err := (openCodeStaleCleaner{maxPassEntries: 4}).clean(local); err == nil {
		t.Fatal("clean over the pass budget succeeded")
	}
	requireExists(t, filepath.Join(root, openCodeSessionLockName))
	if err := (openCodeStaleCleaner{}).clean(local); err != nil {
		t.Fatalf("clean within the default bound: %v", err)
	}
	requireGone(t, root)
}

func TestCleanupStaleOpenCodeWindowsBudgetIsPerPass(t *testing.T) {
	local := t.TempDir()
	first := newStaleOpenCodeRootForTest(t, local)
	second := newStaleOpenCodeRootForTest(t, local)
	per := countOpenCodeEntriesForTest(t, first)
	if got := countOpenCodeEntriesForTest(t, second); got != per {
		t.Fatalf("fixture roots differ: %d vs %d entries", per, got)
	}
	// One root costs itself plus its entries: enough for one, not for two.
	err := (openCodeStaleCleaner{maxPassEntries: per + 1}).clean(local)
	if err == nil {
		t.Fatal("one pass removed two roots past its budget")
	}
	_, firstErr := os.Lstat(first)
	_, secondErr := os.Lstat(second)
	if (firstErr == nil) == (secondErr == nil) {
		t.Fatalf("want exactly one root removed, got first=%v second=%v", firstErr, secondErr)
	}
	for _, root := range []string{first, second} {
		if _, err := os.Lstat(root); err == nil {
			requireExists(t, filepath.Join(root, openCodeSessionLockName))
		}
	}
}

// An oversized root spends the rest of the pass when it is listed, so the next candidate is not
// even opened: the pass is bounded however many large roots exist.
func TestCleanupStaleOpenCodeWindowsOversizedRootStopsPass(t *testing.T) {
	local := t.TempDir()
	huge := renameStaleRootForTest(t, newStaleOpenCodeRootForTest(t, local), "a-huge")
	small := renameStaleRootForTest(t, newStaleOpenCodeRootForTest(t, local), "b-small")
	for i := 0; i < 40; i++ {
		if err := os.WriteFile(filepath.Join(huge, fmt.Sprintf("f%02d", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	err := (openCodeStaleCleaner{maxPassEntries: 10}).clean(local)
	if err == nil || !strings.Contains(err.Error(), "entry limit") {
		t.Fatalf("err = %v, want the huge root refused and the pass stopped at its entry limit", err)
	}
	requireExists(t, filepath.Join(huge, openCodeSessionLockName))
	requireExists(t, filepath.Join(huge, "f00"))
	requireExists(t, filepath.Join(small, openCodeSessionLockName))
	requireExists(t, filepath.Join(small, "data-home", "opencode", "opencode.db"))
	if err := (openCodeStaleCleaner{}).clean(local); err != nil {
		t.Fatalf("clean within the default bound: %v", err)
	}
	requireGone(t, huge)
	requireGone(t, small)
}

func TestCleanupStaleOpenCodeWindowsHoldsMarkerWhileRemoving(t *testing.T) {
	local := t.TempDir()
	root := newStaleOpenCodeRootForTest(t, local)
	called := false
	cleaner := openCodeStaleCleaner{beforeRemove: func(r string) {
		called = true
		if h, err := openExclusiveForTest(filepath.Join(r, openCodeSessionLockName)); err == nil {
			_ = windows.CloseHandle(h)
			t.Error("marker was not held while the tree was being removed")
		}
		// A second cleaner meanwhile sees a held root and leaves it alone.
		if err := (openCodeStaleCleaner{}).clean(local); err != nil {
			t.Errorf("concurrent clean: %v", err)
		}
	}}
	if err := cleaner.clean(local); err != nil {
		t.Fatalf("clean: %v", err)
	}
	if !called {
		t.Fatal("beforeRemove never ran")
	}
	requireGone(t, root)
}

func TestCleanupStaleOpenCodeWindowsConcurrentCleaners(t *testing.T) {
	local := t.TempDir()
	roots := []string{newStaleOpenCodeRootForTest(t, local), newStaleOpenCodeRootForTest(t, local)}
	errs := make([]error, 4)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = (openCodeStaleCleaner{}).clean(local)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("cleaner %d: %v", i, err)
		}
	}
	if err := (openCodeStaleCleaner{}).clean(local); err != nil {
		t.Fatalf("final clean: %v", err)
	}
	for _, root := range roots {
		requireGone(t, root)
	}
}
