package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// privateParent is the folder under the trusted root that holds every per-run private tree:
// LOCALAPPDATA\fazai\private. Both elements are created with a protected DACL granting only the
// current user, and everything made inside inherits it.
var privateParent = []string{"fazai", "private"}

// privateBase records the trusted root (LOCALAPPDATA) a private tree was made under, so the
// tree can be re-verified relative to it without following reparse points.
type privateBase struct {
	trusted string
	// id is the root's identity since it was made, so a directory that takes its place is never
	// deleted.
	id dirID
}

// dirID identifies a directory on this machine, whatever its path.
type dirID struct {
	volume, indexHigh, indexLow uint32
}

// readDirID reads the identity of the directory at path itself from an open handle, closed
// again on return. It refuses reparse points without following them, and asks only for
// attribute access, so it neither needs read rights nor conflicts with other open handles.
func readDirID(path string) (dirID, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return dirID{}, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return dirID{}, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	var info windows.ByHandleFileInformation
	err = windows.GetFileInformationByHandle(h, &info)
	if err := errors.Join(err, windows.CloseHandle(h)); err != nil {
		return dirID{}, &fs.PathError{Op: "identify", Path: path, Err: err}
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return dirID{}, fmt.Errorf("%s is not a plain directory", path)
	}
	return dirID{info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow}, nil
}

// newPrivateDir creates a fresh private tree under LOCALAPPDATA\fazai\private. LOCALAPPDATA
// comes from env when set there; otherwise from the known-folder API, never the current
// directory. A value that is not an absolute local-drive path fails closed before any file
// system access, and winsys refuses a root that is itself a reparse point.
func newPrivateDir(env []string, prefix string) (*privateDir, error) {
	root, err := privateBaseRoot(env)
	if err != nil {
		return nil, err
	}
	return newPrivateDirIn([]string{root}, prefix)
}

// privateBaseRoot returns the trusted root private trees live under (privateParent below it):
// LOCALAPPDATA from env when set there, otherwise the known-folder API. The value is validated
// by trustedLocalRoot before any file system access; one that is set but unsafe fails closed
// rather than falling back. Stale-tree cleanup uses the same root.
func privateBaseRoot(env []string) (string, error) {
	root := envValue(env, "LOCALAPPDATA")
	if root == "" {
		known, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
		if err != nil {
			return "", fmt.Errorf("agent: find the local application data folder: %w", err)
		}
		root = known
	}
	trusted, err := trustedLocalRoot(root)
	if err != nil {
		return "", fmt.Errorf("agent: local application data folder %q: %w", root, err)
	}
	return trusted, nil
}

// newPrivateDirIn is newPrivateDir with explicit trusted roots, tried in order, so tests use a
// fixture root instead of the user's real LOCALAPPDATA.
func newPrivateDirIn(candidates []string, prefix string) (*privateDir, error) {
	if prefix == "" {
		prefix = "fazai-"
	}
	// checkName also refuses '*', which os.MkdirTemp would treat as the random part's position.
	if err := winsys.CheckWindowsName(prefix); err != nil {
		return nil, fmt.Errorf("agent: invalid private directory prefix %q", prefix)
	}
	var reasons []string
	for _, candidate := range candidates {
		trusted, err := trustedLocalRoot(candidate)
		if err != nil {
			reasons = append(reasons, fmt.Sprintf("%q: %v", candidate, err))
			continue
		}
		d, err := makePrivateRoot(trusted, prefix)
		if err != nil {
			reasons = append(reasons, fmt.Sprintf("%s: %v", trusted, err))
			continue
		}
		return d, nil
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "no candidate directories")
	}
	return nil, fmt.Errorf("agent: no verified private directory for private state (%s)", strings.Join(reasons, "; "))
}

// trustedLocalRoot accepts only an absolute path on a local drive letter (C:\…) below the drive
// root: no UNC, device or relative paths, which could name another machine's share or the
// current directory. Every element of the raw value must be a plain Windows name
// (winsys.CheckWindowsName) before anything is cleaned, so ".", "..", empty elements, streams
// and device names are refused rather than normalized away.
func trustedLocalRoot(p string) (string, error) {
	if p == "" {
		return "", errors.New("not set")
	}
	if len(p) < 3 || p[1] != ':' || !isASCIILetter(p[0]) || !isPathSep(p[2]) {
		return "", errors.New("not an absolute local drive path")
	}
	rest := p[3:]
	if n := len(rest); n > 0 && isPathSep(rest[n-1]) {
		rest = rest[:n-1]
	}
	if rest == "" {
		return "", errors.New("is a drive root")
	}
	// Split keeps empty elements, so a doubled separator is refused by CheckWindowsName too.
	for _, elem := range strings.Split(strings.ReplaceAll(rest, "/", `\`), `\`) {
		if err := winsys.CheckWindowsName(elem); err != nil {
			return "", err
		}
	}
	clean := filepath.Clean(p)
	if !filepath.IsAbs(clean) || filepath.VolumeName(clean) != p[:2] {
		return "", errors.New("not an absolute local drive path")
	}
	return clean, nil
}

func isPathSep(c byte) bool { return c == '\\' || c == '/' }

func isASCIILetter(c byte) bool { return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' }

// makePrivateRoot ensures the private parent, then makes one fresh child with an exclusive
// create (os.MkdirTemp never reuses a name) that inherits the parent's protected DACL, and
// verifies it through handles relative to the trusted root. A child that fails verification is
// removed, and a failure to remove it is reported rather than left behind silently.
func makePrivateRoot(trusted, prefix string) (*privateDir, error) {
	parent, err := winsys.MkdirPrivate(trusted, privateParent...)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return nil, fmt.Errorf("create private directory: %w", err)
	}
	d := &privateDir{root: dir, base: privateBase{trusted: trusted}}
	err = d.verifyRoot()
	if err == nil {
		d.base.id, err = readDirID(dir)
	}
	if err != nil {
		if rerr := os.Remove(dir); rerr != nil {
			err = errors.Join(err, fmt.Errorf("remove unverified private directory: %w", rerr))
		}
		return nil, err
	}
	return d, nil
}

// elems is the root's path below the trusted folder, element by element.
func (d *privateDir) elems(extra ...string) []string {
	out := append(append([]string(nil), privateParent...), filepath.Base(d.root))
	return append(out, extra...)
}

// verifyRoot checks the whole chain from the trusted folder to the root: every element a plain
// private directory, none a reparse point.
func (d *privateDir) verifyRoot() error {
	got, err := winsys.VerifyPrivateDir(d.base.trusted, d.elems()...)
	if err != nil {
		return err
	}
	if !strings.EqualFold(got, d.root) {
		return fmt.Errorf("agent: private directory resolved to %s, want %s", got, d.root)
	}
	return nil
}

// mkdirPlatform makes one new subdirectory (failing if the name exists), which inherits the
// root's protected DACL, then verifies the whole chain to it.
func (d *privateDir) mkdirPlatform(name string) (string, error) {
	if err := winsys.CheckWindowsName(name); err != nil {
		return "", fmt.Errorf("agent: invalid private subdirectory %q: %w", name, err)
	}
	if err := d.verifyRoot(); err != nil {
		return "", fmt.Errorf("verify private directory: %w", err)
	}
	path := filepath.Join(d.root, name)
	if err := os.Mkdir(path, 0o700); err != nil {
		return "", fmt.Errorf("create private %s directory: %w", name, err)
	}
	if _, err := winsys.VerifyPrivateDir(d.base.trusted, d.elems(name)...); err != nil {
		return "", fmt.Errorf("verify private %s directory: %w", name, err)
	}
	return path, nil
}

// verifyBeforeRemove refuses to delete a root that is no longer the private directory this
// process made: a reparse point, foreign DACL or other directory in its place is left alone
// and reported. A root that is already gone reports fs.ErrNotExist. Inside a verified root,
// os.RemoveAll deletes a junction or symlink a child left behind without descending into its
// target.
func (d *privateDir) verifyBeforeRemove() error {
	if err := d.verifyRoot(); err != nil {
		return err
	}
	id, err := readDirID(d.root)
	if err != nil {
		return err
	}
	if id != d.base.id {
		return errors.New("another directory took its place")
	}
	return nil
}

// rootHeld reports whether err says the root itself, not something inside it, is still open in
// another process. RemoveAll removes the root last, so by then the tree is empty.
func (d *privateDir) rootHeld(err error) bool {
	var pe *fs.PathError
	return errors.As(err, &pe) && strings.EqualFold(pe.Path, d.root) && errors.Is(pe.Err, windows.ERROR_SHARING_VIOLATION)
}
