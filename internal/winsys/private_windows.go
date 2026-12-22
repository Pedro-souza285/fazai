package winsys

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ErrConflict reports a target that changed (identity, DACL or bytes) between the caller's check
// and the replacement. The target is left as the other writer made it.
var ErrConflict = errors.New("changed while it was being replaced")

// fileRenameInformation mirrors FILE_RENAME_INFORMATION as FileRenameInformationEx reads it:
// ULONG Flags; HANDLE RootDirectory; ULONG FileNameLength; WCHAR FileName[]. FileName is
// variable-length and lives in the buffer renameAt allocates past the struct.
type fileRenameInformation struct {
	Flags          uint32
	RootDirectory  windows.Handle
	FileNameLength uint32
	FileName       [1]uint16
}

// fileRenameInformationEx is FILE_INFORMATION_CLASS 65 (Windows 10 1709 and later), which takes
// the POSIX flag: the rename succeeds while other handles, ours included, hold the target open.
const fileRenameInformationEx = 65

// ABI: privWordSize is the pointer and HANDLE width, 8 on amd64/arm64 and 4 on 386.
const privWordSize = unsafe.Sizeof(uintptr(0))

// ABI: compile-time layout checks. Each index is in range only when the struct has its documented
// winnt.h/ntifs.h size or offset on the target: ACE_HEADER 4, ACCESS_ALLOWED_ACE 12 with the SID
// at 8, OBJECT_ATTRIBUTES six words, FILE_RENAME_INFORMATION RootDirectory at one word,
// FileName at two words plus 4 and a size of two words plus 8 (24 on amd64, 16 on 386).
var (
	_ = [1]struct{}{}[unsafe.Sizeof(windows.ACE_HEADER{})-4]
	_ = [1]struct{}{}[unsafe.Sizeof(windows.ACCESS_ALLOWED_ACE{})-12]
	_ = [1]struct{}{}[unsafe.Offsetof(windows.ACCESS_ALLOWED_ACE{}.SidStart)-8]
	_ = [1]struct{}{}[unsafe.Sizeof(windows.OBJECT_ATTRIBUTES{})-6*privWordSize]
	_ = [1]struct{}{}[unsafe.Offsetof(fileRenameInformation{}.RootDirectory)-privWordSize]
	_ = [1]struct{}{}[unsafe.Offsetof(fileRenameInformation{}.FileName)-(2*privWordSize+4)]
	_ = [1]struct{}{}[unsafe.Sizeof(fileRenameInformation{})-(2*privWordSize+8)]
)

const (
	// Handles on directories along a private path are opened without FILE_SHARE_DELETE, so no
	// element can be renamed or replaced while fazai works below it.
	dirAccess = windows.READ_CONTROL | windows.FILE_LIST_DIRECTORY | windows.FILE_TRAVERSE |
		windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE
	pinShare = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE
	allShare = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	// A target under replacement is held without FILE_SHARE_WRITE, so nobody writes it in place
	// while it is checked; delete sharing is what lets the final rename replace it.
	denyWriteShare = windows.FILE_SHARE_READ | windows.FILE_SHARE_DELETE
	// A temporary file is written and gets the target's DACL. ntCreate adds FILE_READ_ATTRIBUTES
	// for its kind check; create adds READ_CONTROL for verification and DELETE for the rename or
	// discard by handle.
	tempAccess = windows.GENERIC_WRITE | windows.WRITE_DAC
)

// CurrentUserSID returns a copy of the SID of the user the process token runs as.
func CurrentUserSID() (*windows.SID, error) {
	tok, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return nil, fmt.Errorf("winsys: open process token: %w", err)
	}
	defer tok.Close()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("winsys: read token user: %w", err)
	}
	sid, err := tu.User.Sid.Copy()
	if err != nil {
		return nil, fmt.Errorf("winsys: copy user SID: %w", err)
	}
	return sid, nil
}

// MkdirPrivate makes root\elem[0]\…\elem[n-1], one element at a time, each opened relative to
// its parent's handle without following reparse points. Missing elements are created with a
// protected DACL that grants only the current user, inherited by whatever is created inside.
// Existing elements must already be private directories: they are verified, never changed.
//
// root is trusted: it must be an absolute local-drive path whose every element is a plain name,
// and root itself must be a real directory, not a reparse point, but its ancestors' reparse
// points and its own ACL are neither judged nor changed. Callers pass a root from the user's own
// profile (LOCALAPPDATA, APPDATA, the user temp folder), never one from untrusted input. It
// returns the joined path.
func MkdirPrivate(root string, elem ...string) (string, error) {
	return walkPrivate(root, elem, true)
}

// VerifyPrivateDir checks root\elem… exactly as MkdirPrivate would, creating nothing. Callers
// use it before they trust, reuse or remove a directory they did not just create. root is
// trusted as in MkdirPrivate.
func VerifyPrivateDir(root string, elem ...string) (string, error) {
	return walkPrivate(root, elem, false)
}

func walkPrivate(root string, elem []string, create bool) (string, error) {
	if len(elem) == 0 {
		return "", errors.New("winsys: no private directory named under the root")
	}
	for _, name := range elem {
		if err := checkName(name); err != nil {
			return "", fmt.Errorf("winsys: %w", err)
		}
	}
	user, err := currentUserString()
	if err != nil {
		return "", err
	}
	var sd *windows.SECURITY_DESCRIPTOR
	if create {
		if sd, err = windows.SecurityDescriptorFromString(privateSDDL(user, true)); err != nil {
			return "", fmt.Errorf("winsys: build private directory descriptor: %w", err)
		}
	}
	path, err := cleanLocalPath(root)
	if err != nil {
		return "", err
	}
	parent, err := openNoFollow(path, dirAccess, pinShare, true)
	if err != nil {
		return "", err
	}
	handles := []windows.Handle{parent}
	defer func() {
		for _, h := range handles {
			windows.CloseHandle(h)
		}
	}()
	disposition := uint32(windows.FILE_OPEN)
	if create {
		disposition = windows.FILE_OPEN_IF
	}
	for _, name := range elem {
		path = filepath.Join(path, name)
		h, err := ntCreate(parent, name, dirAccess, pinShare, disposition, windows.FILE_DIRECTORY_FILE, sd)
		if err != nil {
			return "", &os.PathError{Op: "open private directory", Path: path, Err: err}
		}
		handles = append(handles, h)
		if err := verifyHandle(h, true, user); err != nil {
			return "", fmt.Errorf("winsys: %s %w", path, err)
		}
		parent = h
	}
	return path, nil
}

// VerifyPrivate checks a single file or directory: not a reparse point, owned by the user (or
// the system), and no allow ACE for anyone else. It does not judge the path's ancestors.
func VerifyPrivate(path string) error {
	user, err := currentUserString()
	if err != nil {
		return err
	}
	clean, err := cleanLocalPath(path)
	if err != nil {
		return err
	}
	h, err := openAny(clean, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, allShare)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return &os.PathError{Op: "stat", Path: clean, Err: err}
	}
	if err := verifyHandle(h, info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0, user); err != nil {
		return fmt.Errorf("winsys: %s %w", clean, err)
	}
	return nil
}

// CreatePrivateFile creates name inside dir, which must itself be a private directory, and
// fails if anything already has that name. The file gets a protected DACL granting only the
// current user from the moment it exists.
func CreatePrivateFile(dir, name string) (*os.File, error) {
	d, user, err := openPrivateDir(dir)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(d.h)
	return d.create(name, user, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.READ_CONTROL, allShare)
}

// WritePrivateFile atomically replaces dir\name with data. dir must be a private directory; the
// new file is private from creation, flushed, then renamed over the old one relative to the
// pinned directory handle.
func WritePrivateFile(dir, name string, data []byte) (err error) {
	if err := checkName(name); err != nil {
		return fmt.Errorf("winsys: %w", err)
	}
	d, user, err := openPrivateDir(dir)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(d.h)
	tmp, err := tempName()
	if err != nil {
		return err
	}
	f, err := d.create(tmp, user, tempAccess, 0)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			err = errors.Join(err, discard(f))
		}
	}()
	if err := writeSync(f, data); err != nil {
		return err
	}
	if err := renameAt(windows.Handle(f.Fd()), d.h, name); err != nil {
		return &os.LinkError{Op: "replace", Old: f.Name(), New: filepath.Join(d.path, name), Err: err}
	}
	committed = true
	return f.Close()
}

// ReadFileNoFollow reads a regular file of at most limit bytes, refusing a reparse point,
// directory or device at path.
func ReadFileNoFollow(path string, limit int64) ([]byte, error) {
	clean, err := cleanLocalPath(path)
	if err != nil {
		return nil, err
	}
	h, err := openNoFollow(clean, windows.GENERIC_READ, allShare, false)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(h), clean)
	defer f.Close()
	return readBounded(f, clean, limit)
}

// ReplaceFileKeepACL replaces an existing regular file the user keeps elsewhere (a CLI's
// credential file, say) with data, keeping its DACL. It is built for a guarded write-back:
//
//   - The target's directory is pinned first, and the target is opened relative to it without
//     following reparse points and held without write sharing. It must be private (owner and
//     allow ACEs limited to the user and the system) and at most limit bytes; check sees its
//     bytes and may veto with an error, which is returned as is. check is required.
//   - The new content goes to a same-directory temporary file that is private from creation.
//     The target's DACL is copied onto it and verified identical (and still private) before a
//     byte is written, so no credential is ever readable by anyone the target did not allow.
//   - Just before the rename the target is opened again by name, still without write sharing,
//     and must be the same file (volume and index) with the same DACL and bytes; otherwise the
//     call fails with ErrConflict and the target is left as it is.
//   - The rename replaces the target relative to the pinned directory with POSIX semantics,
//     while both target handles still deny writers. It needs Windows 10 1709 or later on NTFS.
//
// What remains possible is another process renaming a different file over the target in the
// instant between the second look and the rename: Windows cannot make that atomic. On every
// failure the temporary file is deleted through its handle; a failure to delete it is reported
// alongside the first error.
func ReplaceFileKeepACL(target string, data []byte, limit int64, check func(current []byte) error) (err error) {
	if check == nil {
		return errors.New("winsys: ReplaceFileKeepACL needs a check")
	}
	user, err := currentUserString()
	if err != nil {
		return err
	}
	clean, err := cleanLocalPath(target)
	if err != nil {
		return err
	}
	dir, name := filepath.Dir(clean), filepath.Base(clean)
	if dir == clean {
		return fmt.Errorf("winsys: %s is a volume root", clean)
	}
	dh, err := openNoFollow(dir, dirAccess, pinShare, true)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(dh)

	before, err := lookAt(dh, name, clean, limit, user)
	if err != nil {
		return err
	}
	defer before.file.Close()
	if err := check(before.content); err != nil {
		return err
	}

	tmp, err := tempName()
	if err != nil {
		return err
	}
	f, err := privateDir{path: dir, h: dh}.create(tmp, user, tempAccess, 0)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			err = errors.Join(err, discard(f))
		}
	}()
	if err := copyDACL(windows.Handle(f.Fd()), before, user); err != nil {
		return fmt.Errorf("winsys: copy the DACL of %s: %w", clean, err)
	}
	if err := writeSync(f, data); err != nil {
		return err
	}

	after, err := lookAt(dh, name, clean, limit, user)
	if err != nil {
		return fmt.Errorf("winsys: %s %w: %w", clean, ErrConflict, err)
	}
	defer after.file.Close()
	if after.id != before.id || !sameDACL(after.view, before.view) || !bytes.Equal(after.content, before.content) {
		return fmt.Errorf("winsys: %s %w", clean, ErrConflict)
	}
	if err := renameAt(windows.Handle(f.Fd()), dh, name); err != nil {
		return &os.LinkError{Op: "replace", Old: f.Name(), New: clean, Err: err}
	}
	committed = true
	return f.Close()
}

// fileID names a file independently of its path.
type fileID struct {
	volume, high, low uint32
}

// targetLook is one verified view of a replacement target, held open without write sharing.
type targetLook struct {
	file    *os.File
	id      fileID
	view    securityView
	dacl    *windows.ACL // points into the Go-heap descriptor readSecurity copied
	content []byte
}

func lookAt(dh windows.Handle, name, path string, limit int64, user string) (targetLook, error) {
	h, err := ntCreate(dh, name, windows.GENERIC_READ|windows.READ_CONTROL, denyWriteShare,
		windows.FILE_OPEN, windows.FILE_NON_DIRECTORY_FILE, nil)
	if err != nil {
		return targetLook{}, &os.PathError{Op: "open", Path: path, Err: err}
	}
	l := targetLook{file: os.NewFile(uintptr(h), path)}
	fail := func(err error) (targetLook, error) {
		l.file.Close()
		return targetLook{}, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fail(&os.PathError{Op: "stat", Path: path, Err: err})
	}
	l.id = fileID{info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow}
	if l.view, l.dacl, err = readSecurity(h); err != nil {
		return fail(fmt.Errorf("winsys: %s %w", path, err))
	}
	if err := checkPrivate(l.view, user); err != nil {
		return fail(fmt.Errorf("winsys: %s %w", path, err))
	}
	if l.content, err = readBounded(l.file, path, limit); err != nil {
		return fail(err)
	}
	return l, nil
}

// copyDACL gives the private temporary file h the target's DACL and verifies the result: same
// protection and ACEs, still private. An unprotected DACL is rebuilt with the inherited ACEs of
// the shared parent; if those differ from the target's, verification fails before any data is
// written, so the empty file is the only thing a broader parent ACL could ever have reached.
func copyDACL(h windows.Handle, want targetLook, user string) error {
	info := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION)
	if want.view.Protected {
		info |= windows.PROTECTED_DACL_SECURITY_INFORMATION
	} else {
		info |= windows.UNPROTECTED_DACL_SECURITY_INFORMATION
	}
	err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, info, nil, nil, want.dacl, nil)
	runtime.KeepAlive(want.dacl)
	if err != nil {
		return err
	}
	got, _, err := readSecurity(h)
	if err != nil {
		return err
	}
	if !sameDACL(got, want.view) {
		return errors.New("the copied DACL differs from the target's")
	}
	return checkPrivate(got, user)
}

// privateDir is a verified private directory pinned by a handle opened without delete sharing.
type privateDir struct {
	path string
	h    windows.Handle
}

func openPrivateDir(dir string) (privateDir, string, error) {
	user, err := currentUserString()
	if err != nil {
		return privateDir{}, "", err
	}
	clean, err := cleanLocalPath(dir)
	if err != nil {
		return privateDir{}, "", err
	}
	h, err := openNoFollow(clean, dirAccess, pinShare, true)
	if err != nil {
		return privateDir{}, "", err
	}
	if err := verifyHandle(h, true, user); err != nil {
		windows.CloseHandle(h)
		return privateDir{}, "", fmt.Errorf("winsys: %s %w", clean, err)
	}
	return privateDir{path: clean, h: h}, user, nil
}

// create makes a new file name in d, private from creation, and verifies it before returning.
func (d privateDir) create(name, user string, access, share uint32) (*os.File, error) {
	if err := checkName(name); err != nil {
		return nil, fmt.Errorf("winsys: %w", err)
	}
	sd, err := windows.SecurityDescriptorFromString(privateSDDL(user, false))
	if err != nil {
		return nil, fmt.Errorf("winsys: build private file descriptor: %w", err)
	}
	path := filepath.Join(d.path, name)
	// READ_CONTROL lets verifyHandle read the new DACL whatever the caller asked for; DELETE lets
	// a file that fails verification be removed through its own handle.
	h, err := ntCreate(d.h, name, access|windows.READ_CONTROL|windows.DELETE, share|windows.FILE_SHARE_DELETE,
		windows.FILE_CREATE, windows.FILE_NON_DIRECTORY_FILE, sd)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(h), path)
	if err := verifyHandle(h, false, user); err != nil {
		return nil, errors.Join(fmt.Errorf("winsys: %s %w", path, err), discard(f))
	}
	return f, nil
}

func writeSync(f *os.File, data []byte) error {
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("winsys: write %s: %w", f.Name(), err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("winsys: flush %s: %w", f.Name(), err)
	}
	return nil
}

// discard deletes a temporary file through its own handle (no path is resolved again) and
// closes it. Its error matters: a leftover temporary file may hold a credential. POSIX delete
// unlinks the name at once even if another handle is open; where the volume lacks it, the
// classic disposition deletes at the last close.
func discard(f *os.File) error {
	h := windows.Handle(f.Fd())
	flags := uint32(windows.FILE_DISPOSITION_DELETE | windows.FILE_DISPOSITION_POSIX_SEMANTICS)
	// ABI: FILE_DISPOSITION_INFO_EX is a single ULONG Flags; the kernel reads 4 bytes from flags
	// during the call and keeps no pointer.
	err := windows.SetFileInformationByHandle(h, windows.FileDispositionInfoEx,
		(*byte)(unsafe.Pointer(&flags)), uint32(unsafe.Sizeof(flags)))
	if err != nil {
		del := byte(1) // FILE_DISPOSITION_INFO is a single BOOLEAN DeleteFile
		if err2 := windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &del, 1); err2 == nil {
			err = nil
		} else {
			err = errors.Join(err, err2)
		}
	}
	if cerr := f.Close(); cerr != nil && !errors.Is(cerr, os.ErrClosed) {
		err = errors.Join(err, cerr)
	}
	if err != nil {
		return fmt.Errorf("winsys: remove temporary file %s: %w", f.Name(), err)
	}
	return nil
}

// renameAt renames the open file h to name inside the directory dir, replacing what is there,
// with POSIX semantics so open handles on the replaced file do not block it.
func renameAt(h, dir windows.Handle, name string) error {
	name16, err := windows.UTF16FromString(name)
	if err != nil {
		return err
	}
	name16 = name16[:len(name16)-1] // FileNameLength excludes the terminating NUL
	nameBytes := uintptr(len(name16)) * 2
	// ABI: the buffer holds the fixed FILE_RENAME_INFORMATION fields up to FileName, then the
	// name itself; never less than the struct size the kernel validates against.
	size := unsafe.Offsetof(fileRenameInformation{}.FileName) + nameBytes
	if size < unsafe.Sizeof(fileRenameInformation{}) {
		size = unsafe.Sizeof(fileRenameInformation{})
	}
	if nameBytes > math.MaxUint32 || size > math.MaxUint32 {
		return fmt.Errorf("name %q is too long", name)
	}
	buf := make([]uintptr, (size+privWordSize-1)/privWordSize)
	// ABI: buf is word-aligned Go memory of at least size bytes, so the struct (word alignment)
	// fits at its start; buf stays reachable until after the call (KeepAlive below).
	info := (*fileRenameInformation)(unsafe.Pointer(&buf[0]))
	info.Flags = windows.FILE_RENAME_REPLACE_IF_EXISTS | windows.FILE_RENAME_POSIX_SEMANTICS
	info.RootDirectory = dir
	info.FileNameLength = uint32(nameBytes)
	// ABI: FileName is a variable-length WCHAR array; len(name16) units starting at FileName end
	// exactly at Offsetof(FileName)+nameBytes <= size, inside buf.
	copy(unsafe.Slice(&info.FileName[0], len(name16)), name16)
	var iosb windows.IO_STATUS_BLOCK
	// ABI: NtSetInformationFile reads size bytes from buf synchronously and keeps no pointer.
	err = windows.NtSetInformationFile(h, &iosb, (*byte)(unsafe.Pointer(&buf[0])), uint32(size), fileRenameInformationEx)
	runtime.KeepAlive(buf)
	return ntErr(err)
}

func tempName() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("winsys: temporary name: %w", err)
	}
	return ".fazai-" + hex.EncodeToString(b[:]) + ".tmp", nil
}

func readBounded(f *os.File, path string, limit int64) ([]byte, error) {
	if limit < 0 {
		return nil, fmt.Errorf("winsys: negative size limit %d", limit)
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return nil, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if size := int64(info.FileSizeHigh)<<32 | int64(info.FileSizeLow); size < 0 || size > limit {
		return nil, fmt.Errorf("winsys: %s is larger than %d bytes", path, limit)
	}
	// One byte past the limit shows a file that grew after the size check; at MaxInt64 there is
	// no byte past it, and the size check above already bounds the read.
	n := limit
	if n < math.MaxInt64 {
		n++
	}
	b, err := io.ReadAll(io.LimitReader(f, n))
	if err != nil {
		return nil, &os.PathError{Op: "read", Path: path, Err: err}
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("winsys: %s grew past %d bytes while read", path, limit)
	}
	return b, nil
}

func currentUserString() (string, error) {
	sid, err := CurrentUserSID()
	if err != nil {
		return "", err
	}
	return sid.String(), nil
}

// cleanLocalPath accepts only absolute paths on a drive letter whose every element is a plain
// name (checkName): UNC shares and \\?\ or \\.\ device paths are refused because their access
// and reparse rules differ from a local volume, and stream, device or trailing-dot elements
// because Win32 and NT would resolve them differently.
func cleanLocalPath(path string) (string, error) {
	clean := filepath.Clean(path)
	vol := filepath.VolumeName(clean)
	if !filepath.IsAbs(clean) || len(vol) != 2 || vol[1] != ':' || !isDriveLetter(vol[0]) {
		return "", fmt.Errorf("winsys: %q is not an absolute local path", path)
	}
	if err := checkPathElems(clean[len(vol):]); err != nil {
		return "", fmt.Errorf("winsys: %q: %w", path, err)
	}
	return clean, nil
}

// openNoFollow opens path itself (never a reparse target) and requires a regular directory or a
// regular file on disk.
func openNoFollow(path string, access, share uint32, dir bool) (windows.Handle, error) {
	h, err := openAny(path, access, share)
	if err != nil {
		return 0, err
	}
	if err := checkKind(h, dir); err != nil {
		windows.CloseHandle(h)
		return 0, fmt.Errorf("winsys: %s %w", path, err)
	}
	return h, nil
}

func openAny(path string, access, share uint32) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := windows.CreateFile(p, access, share, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return 0, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return h, nil
}

// ntCreate opens or creates one path element relative to parent. FILE_OPEN_REPARSE_POINT
// applies to that single element, so a link there is opened as itself and then rejected.
func ntCreate(parent windows.Handle, name string, access, share, disposition, options uint32, sd *windows.SECURITY_DESCRIPTOR) (windows.Handle, error) {
	us, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return 0, err
	}
	oa := windows.OBJECT_ATTRIBUTES{
		RootDirectory:      parent,
		ObjectName:         us,
		Attributes:         windows.OBJ_CASE_INSENSITIVE,
		SecurityDescriptor: sd,
	}
	// ABI: OBJECT_ATTRIBUTES.Length is the byte size of the struct itself (asserted above).
	oa.Length = uint32(unsafe.Sizeof(oa))
	var h windows.Handle
	var iosb windows.IO_STATUS_BLOCK
	// SYNCHRONIZE for synchronous I/O; FILE_READ_ATTRIBUTES for the checkKind below, which
	// otherwise fails with access denied on handles opened for writing only.
	err = windows.NtCreateFile(&h, access|windows.SYNCHRONIZE|windows.FILE_READ_ATTRIBUTES, &oa, &iosb, nil,
		windows.FILE_ATTRIBUTE_NORMAL, share, disposition,
		options|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	runtime.KeepAlive(us)
	runtime.KeepAlive(sd)
	if err != nil {
		return 0, ntErr(err)
	}
	if err := checkKind(h, options&windows.FILE_DIRECTORY_FILE != 0); err != nil {
		windows.CloseHandle(h)
		return 0, err
	}
	return h, nil
}

// ntErr turns an NTSTATUS into the Win32 error os and errors.Is understand (os.ErrExist,
// os.ErrNotExist, os.ErrPermission).
func ntErr(err error) error {
	var st windows.NTStatus
	if errors.As(err, &st) {
		return st.Errno()
	}
	return err
}

func checkKind(h windows.Handle, dir bool) error {
	t, err := windows.GetFileType(h)
	if err != nil {
		return fmt.Errorf("file type: %w", err)
	}
	if t != windows.FILE_TYPE_DISK {
		return errors.New("is not a file on disk")
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fmt.Errorf("file information: %w", err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return ErrReparse
	}
	isDir := info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	switch {
	case dir && !isDir:
		return errors.New("is not a directory")
	case !dir && isDir:
		return errors.New("is a directory")
	}
	return nil
}

func verifyHandle(h windows.Handle, dir bool, user string) error {
	if err := checkKind(h, dir); err != nil {
		return err
	}
	v, _, err := readSecurity(h)
	if err != nil {
		return err
	}
	return checkPrivate(v, user)
}

// readSecurity decodes the owner and DACL of an open object. The returned ACL points into a
// Go-heap copy of the descriptor and stays valid while the caller holds it.
func readSecurity(h windows.Handle) (securityView, *windows.ACL, error) {
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return securityView{}, nil, fmt.Errorf("read security: %w", err)
	}
	var v securityView
	owner, _, err := sd.Owner()
	if err != nil {
		return securityView{}, nil, fmt.Errorf("read owner: %w", err)
	}
	if owner != nil {
		v.Owner = owner.String()
	}
	ctl, _, err := sd.Control()
	if err != nil {
		return securityView{}, nil, fmt.Errorf("read control: %w", err)
	}
	v.Protected = ctl&windows.SE_DACL_PROTECTED != 0
	dacl, _, err := sd.DACL()
	switch {
	case errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND):
		return v, nil, nil
	case err != nil:
		return securityView{}, nil, fmt.Errorf("read DACL: %w", err)
	case dacl == nil:
		return v, nil, nil
	}
	v.DACLPresent = true
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var a *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &a); err != nil {
			return securityView{}, nil, fmt.Errorf("read ACE %d: %w", i, err)
		}
		e := ace{Type: a.Header.AceType, Flags: a.Header.AceFlags, Mask: uint32(a.Mask)}
		if e.Type == aceTypeAllowed || e.Type == aceTypeDenied {
			sid, err := aceSID(a, i)
			if err != nil {
				return securityView{}, nil, err
			}
			e.SID = sid
		}
		v.ACEs = append(v.ACEs, e)
	}
	runtime.KeepAlive(sd)
	return v, dacl, nil
}

// The three readers below take a SID's fields from its own bytes (winnt.h SID: revision,
// sub-authority count, 6-byte authority, then the sub-authorities). x/sys gets them through
// advapi32 calls that return an address as a uintptr; turning that back into a pointer into Go
// memory is invalid, and the race detector's checkptr aborts the process on it. Each one needs a
// SID already known to hold the bytes it reads: a bounds check or IsValid.

func sidSubAuthorityCount(sid *windows.SID) uint8 {
	return *(*uint8)(unsafe.Add(unsafe.Pointer(sid), 1))
}

func sidAuthority(sid *windows.SID) windows.SidIdentifierAuthority {
	return *(*windows.SidIdentifierAuthority)(unsafe.Add(unsafe.Pointer(sid), 2))
}

// sidSubAuthorities aliases the SID's memory.
func sidSubAuthorities(sid *windows.SID) []uint32 {
	n := sidSubAuthorityCount(sid)
	if n == 0 {
		return nil // no bytes follow the header to point at
	}
	return unsafe.Slice((*uint32)(unsafe.Add(unsafe.Pointer(sid), sidHeaderSize)), n)
}

// aceSID reads the SID of an allow or deny ACE, never past AceSize. GetAce has already checked
// that the ACE lies inside its ACL.
func aceSID(a *windows.ACCESS_ALLOWED_ACE, i uint32) (string, error) {
	size := uintptr(a.Header.AceSize)
	if err := checkACESID(size, 0, false); err != nil {
		return "", fmt.Errorf("ACE %d: %w", i, err)
	}
	// ABI: ACCESS_ALLOWED_ACE and ACCESS_DENIED_ACE share one layout; the SID starts at
	// SidStart (offset 8, asserted above) and its 8-byte header is inside AceSize per the check
	// just made. The ACE lives inside the caller's descriptor, which the caller keeps alive.
	sid := (*windows.SID)(unsafe.Pointer(&a.SidStart))
	if err := checkACESID(size, sidSubAuthorityCount(sid), true); err != nil {
		return "", fmt.Errorf("ACE %d: %w", i, err)
	}
	if !sid.IsValid() {
		return "", fmt.Errorf("ACE %d has an invalid SID", i)
	}
	return sid.String(), nil
}
