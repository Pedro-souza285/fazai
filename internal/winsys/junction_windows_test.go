package winsys

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// Directory junctions (mount points) need no privilege: any user who may write an empty
// directory may turn it into one. They give every Windows account, CI included, real reparse
// fixtures, where symlinks need Developer Mode or SeCreateSymbolicLinkPrivilege. Links and
// targets live under t.TempDir only.

// A mount-point REPARSE_DATA_BUFFER (ntifs.h), little-endian, encoded and decoded as bytes:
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
	reparseHeaderSize    = 8  // REPARSE_DATA_BUFFER_HEADER_SIZE
	mountPointHeaderSize = 16 // the header plus the four name fields
)

// ntPrefix turns a DOS path into the NT path a junction's substitute name holds.
const ntPrefix = `\??\`

// encodeMountPoint builds the FSCTL_SET_REPARSE_POINT input for a junction to target, an
// absolute drive path. The whole buffer is bounded by MAXIMUM_REPARSE_DATA_BUFFER_SIZE, so
// every offset and length fits its USHORT.
func encodeMountPoint(target string) ([]byte, error) {
	if strings.ContainsRune(target, 0) || !filepath.IsAbs(target) || len(filepath.VolumeName(target)) != 2 {
		return nil, fmt.Errorf("junction target %q is not an absolute drive path", target)
	}
	sub := utf16.Encode([]rune(ntPrefix + target))
	prn := utf16.Encode([]rune(target))
	subBytes, printBytes := 2*len(sub), 2*len(prn)
	total := mountPointHeaderSize + subBytes + 2 + printBytes + 2
	if total > windows.MAXIMUM_REPARSE_DATA_BUFFER_SIZE {
		return nil, fmt.Errorf("junction target %q needs %d bytes, over the %d-byte reparse limit",
			target, total, windows.MAXIMUM_REPARSE_DATA_BUFFER_SIZE)
	}
	b := make([]byte, total)
	le := binary.LittleEndian
	le.PutUint32(b[0:], windows.IO_REPARSE_TAG_MOUNT_POINT)
	le.PutUint16(b[4:], uint16(total-reparseHeaderSize))
	le.PutUint16(b[8:], 0)
	le.PutUint16(b[10:], uint16(subBytes))
	le.PutUint16(b[12:], uint16(subBytes+2))
	le.PutUint16(b[14:], uint16(printBytes))
	putUTF16(b[mountPointHeaderSize:], sub)
	putUTF16(b[mountPointHeaderSize+subBytes+2:], prn)
	return b, nil
}

func putUTF16(b []byte, s []uint16) {
	for i, c := range s {
		binary.LittleEndian.PutUint16(b[2*i:], c)
	}
}

// decodeReparse returns the tag of a FSCTL_GET_REPARSE_POINT result and, for a mount point,
// its substitute name. Every field is checked against the bytes actually returned.
func decodeReparse(b []byte) (uint32, string, error) {
	le := binary.LittleEndian
	if len(b) < reparseHeaderSize {
		return 0, "", fmt.Errorf("reparse data of %d bytes is shorter than its header", len(b))
	}
	tag := le.Uint32(b[0:])
	end := reparseHeaderSize + int(le.Uint16(b[4:]))
	if end > len(b) {
		return 0, "", fmt.Errorf("reparse data claims %d bytes, %d returned", end, len(b))
	}
	b = b[:end]
	if tag != windows.IO_REPARSE_TAG_MOUNT_POINT {
		return tag, "", nil
	}
	if len(b) < mountPointHeaderSize {
		return 0, "", fmt.Errorf("mount point data of %d bytes is shorter than its header", len(b))
	}
	off, n := int(le.Uint16(b[8:])), int(le.Uint16(b[10:]))
	path := b[mountPointHeaderSize:]
	if off%2 != 0 || n%2 != 0 || off+n > len(path) {
		return 0, "", fmt.Errorf("substitute name at %d+%d outside %d bytes", off, n, len(path))
	}
	u := make([]uint16, n/2)
	for i := range u {
		u[i] = le.Uint16(path[off+2*i:])
	}
	return tag, string(utf16.Decode(u)), nil
}

// readReparse reads the reparse data of path itself, never of what it points to.
func readReparse(path string) (uint32, string, error) {
	h, err := openAny(path, windows.FILE_READ_ATTRIBUTES, allShare)
	if err != nil {
		return 0, "", err
	}
	defer windows.CloseHandle(h)
	buf := make([]byte, windows.MAXIMUM_REPARSE_DATA_BUFFER_SIZE)
	var n uint32
	if err := windows.DeviceIoControl(h, windows.FSCTL_GET_REPARSE_POINT, nil, 0,
		&buf[0], uint32(len(buf)), &n, nil); err != nil {
		return 0, "", fmt.Errorf("read the reparse point of %s: %w", path, err)
	}
	if n > uint32(len(buf)) {
		return 0, "", fmt.Errorf("reparse point of %s: %d bytes returned for a %d-byte buffer", path, n, len(buf))
	}
	return decodeReparse(buf[:n])
}

// followedID opens path following every reparse point and names the file it reaches.
func followedID(t *testing.T, path string) fileID {
	t.Helper()
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES, allShare, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatalf("open %s following links: %v", path, err)
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		t.Fatalf("identify %s: %v", path, err)
	}
	return fileID{info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow}
}

// junction makes linkPath a directory junction to target, an existing directory, and proves it
// is one: the tag read back is IO_REPARSE_TAG_MOUNT_POINT, the substitute name is target's,
// and following the link reaches target itself. Any failure fails the test: junctions need no
// privilege, so there is nothing to skip. The junction is removed in cleanup without following
// it, before t.TempDir removes the directories made earlier.
func junction(t *testing.T, linkPath, target string) {
	t.Helper()
	buf, err := encodeMountPoint(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(linkPath, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeJunction(t, linkPath) })
	h, err := openAny(linkPath, windows.GENERIC_WRITE, allShare)
	if err != nil {
		t.Fatal(err)
	}
	var n uint32
	err = windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, &buf[0], uint32(len(buf)), nil, 0, &n, nil)
	windows.CloseHandle(h)
	if err != nil {
		t.Fatalf("make the junction %s to %s: %v", linkPath, target, err)
	}
	tag, sub, err := readReparse(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	if tag != windows.IO_REPARSE_TAG_MOUNT_POINT {
		t.Fatalf("%s has reparse tag %#x, want a mount point", linkPath, tag)
	}
	if !strings.EqualFold(sub, ntPrefix+target) {
		t.Fatalf("%s points to %q, want %q", linkPath, sub, ntPrefix+target)
	}
	if got, want := followedID(t, linkPath), followedID(t, target); got != want {
		t.Fatalf("%s resolves to file %+v, want %s (%+v)", linkPath, got, target, want)
	}
}

// removeJunction deletes the reparse point through a handle that does not follow it, then the
// directory left behind, which is empty and plain. If the reparse point cannot be deleted
// (another tag, say) it is left alone and reported: nothing here may follow it.
func removeJunction(t *testing.T, linkPath string) {
	t.Helper()
	h, err := openAny(linkPath, windows.GENERIC_WRITE, allShare)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Errorf("open the junction %s for removal: %v", linkPath, err)
		return
	}
	hdr := make([]byte, reparseHeaderSize)
	binary.LittleEndian.PutUint32(hdr, windows.IO_REPARSE_TAG_MOUNT_POINT)
	var n uint32
	err = windows.DeviceIoControl(h, windows.FSCTL_DELETE_REPARSE_POINT, &hdr[0], uint32(len(hdr)), nil, 0, &n, nil)
	windows.CloseHandle(h)
	if err != nil && !errors.Is(err, windows.ERROR_NOT_A_REPARSE_POINT) {
		t.Errorf("delete the junction %s: %v", linkPath, err)
		return
	}
	p, err := windows.UTF16PtrFromString(linkPath)
	if err != nil {
		t.Error(err)
		return
	}
	// RemoveDirectory fails on a non-empty directory instead of recursing.
	if err := windows.RemoveDirectory(p); err != nil {
		t.Errorf("remove the junction directory %s: %v", linkPath, err)
	}
}

// symlink makes a file or directory symbolic link. Only a missing privilege (no Developer Mode
// or SeCreateSymbolicLinkPrivilege) skips; any other failure fails.
func symlink(t *testing.T, linkPath, target string) {
	t.Helper()
	if err := os.Symlink(target, linkPath); err != nil {
		if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
			t.Skipf("symlinks need Developer Mode or SeCreateSymbolicLinkPrivilege: %v", err)
		}
		t.Fatalf("make the symlink %s to %s: %v", linkPath, target, err)
	}
}

// dirLinks are the two ways to put a directory reparse point in a path. The junction runs for
// every account; the symlink only where the account may make one.
var dirLinks = []struct {
	name string
	make func(t *testing.T, linkPath, target string)
}{
	{"junction", junction},
	{"symlink", symlink},
}

// keepName is the one file seedTarget puts in a link target.
const keepName = "keep.txt"

// seedTarget puts one known file in a link target, so assertTargetIntact can prove nothing was
// created, changed or removed through the link.
func seedTarget(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, keepName), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertTargetIntact(t *testing.T, dir string) {
	t.Helper()
	assertEntries(t, dir, keepName)
	assertContent(t, filepath.Join(dir, keepName), "keep")
}

// assertEntries checks that dir holds exactly the named entries.
func assertEntries(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("%s holds %q, want %q", dir, got, want)
	}
}

func TestMountPointEncoding(t *testing.T) {
	target := `C:\Users\u\AppData\Local\Temp\t`
	b, err := encodeMountPoint(target)
	if err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	n := len(target)
	sub, prn := 2*(len(ntPrefix)+n), 2*n
	if want := mountPointHeaderSize + sub + 2 + prn + 2; len(b) != want {
		t.Fatalf("buffer %d bytes, want %d", len(b), want)
	}
	fields := []struct {
		name      string
		got, want uint32
	}{
		{"ReparseTag", le.Uint32(b[0:]), windows.IO_REPARSE_TAG_MOUNT_POINT},
		{"ReparseDataLength", uint32(le.Uint16(b[4:])), uint32(len(b) - reparseHeaderSize)},
		{"Reserved", uint32(le.Uint16(b[6:])), 0},
		{"SubstituteNameOffset", uint32(le.Uint16(b[8:])), 0},
		{"SubstituteNameLength", uint32(le.Uint16(b[10:])), uint32(sub)},
		{"PrintNameOffset", uint32(le.Uint16(b[12:])), uint32(sub + 2)},
		{"PrintNameLength", uint32(le.Uint16(b[14:])), uint32(prn)},
		{"substitute terminator", uint32(le.Uint16(b[mountPointHeaderSize+sub:])), 0},
		{"print terminator", uint32(le.Uint16(b[len(b)-2:])), 0},
	}
	for _, f := range fields {
		if f.got != f.want {
			t.Errorf("%s = %d, want %d", f.name, f.got, f.want)
		}
	}
	tag, got, err := decodeReparse(b)
	if err != nil || tag != windows.IO_REPARSE_TAG_MOUNT_POINT || got != ntPrefix+target {
		t.Errorf("decode = %#x, %q, %v", tag, got, err)
	}

	for _, bad := range []string{"", `relative\x`, `\no\drive`, `C:x`, `\\server\share\x`, "C:\\a\x00b",
		`C:\` + strings.Repeat("a", windows.MAXIMUM_REPARSE_DATA_BUFFER_SIZE/4)} {
		if _, err := encodeMountPoint(bad); err == nil {
			t.Errorf("encodeMountPoint(%.40q) succeeded", bad)
		}
	}
	// Lengths that point past the returned bytes are refused, not read.
	short := append([]byte(nil), b...)
	le.PutUint16(short[10:], uint16(len(b)))
	if _, _, err := decodeReparse(short); err == nil {
		t.Error("decodeReparse accepted a substitute name past the buffer")
	}
	if _, _, err := decodeReparse(b[:len(b)-1]); err == nil {
		t.Error("decodeReparse accepted a truncated buffer")
	}
	if _, _, err := decodeReparse(b[:4]); err == nil {
		t.Error("decodeReparse accepted a partial header")
	}
}

// TestJunctionFixture proves the fixture on this account: a real mount point that following
// opens reach through, removed by cleanup without touching the target.
func TestJunctionFixture(t *testing.T) {
	target := t.TempDir()
	seedTarget(t, target)
	linkPath := filepath.Join(t.TempDir(), "j")
	t.Run("make", func(t *testing.T) {
		junction(t, linkPath, target)
		h, err := openAny(linkPath, windows.FILE_READ_ATTRIBUTES, allShare)
		if err != nil {
			t.Fatal(err)
		}
		defer windows.CloseHandle(h)
		var info windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(h, &info); err != nil {
			t.Fatal(err)
		}
		want := uint32(windows.FILE_ATTRIBUTE_REPARSE_POINT | windows.FILE_ATTRIBUTE_DIRECTORY)
		if info.FileAttributes&want != want {
			t.Fatalf("junction attributes %#x, want reparse point and directory", info.FileAttributes)
		}
		assertContent(t, filepath.Join(linkPath, keepName), "keep")
	})
	// The subtest's cleanup ran: the link is gone, the target and its file are not.
	if _, err := os.Lstat(linkPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("junction left after cleanup: %v", err)
	}
	assertTargetIntact(t, target)
}
