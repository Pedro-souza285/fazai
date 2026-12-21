package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// defaultDir resolves fazai's folder on Windows: settings roam with the profile (%APPDATA%),
// history stays on this computer (%LOCALAPPDATA%), the split Windows apps use for the two XDG
// roles. An absolute XDG variable still wins, as on Linux: it is how tests and portable
// installs point fazai elsewhere. Unset or relative values are ignored.
func defaultDir(role dirRole) (string, error) {
	if v := os.Getenv(role.xdgEnv); v != "" && filepath.IsAbs(v) {
		return filepath.Join(v, "fazai"), nil
	}
	v := os.Getenv(role.profileEnv)
	if v == "" || !filepath.IsAbs(v) {
		return "", fmt.Errorf("config: cannot resolve %%%s%%: it is unset or not an absolute path", role.profileEnv)
	}
	return filepath.Join(v, "fazai"), nil
}

// chain splits base\sub… into the trusted root winsys walks from (base's parent: a profile
// folder or a directory the caller injected) and the elements it creates or verifies, so base
// itself is held to the private rules too.
func chain(base string, sub []string) (string, []string) {
	return filepath.Dir(base), append([]string{filepath.Base(base)}, sub...)
}

// privateErr names what was refused in the words the Unix code uses ("symlink"), keeping the
// winsys cause wrapped for errors.Is.
func privateErr(path string, err error) error {
	switch {
	case errors.Is(err, winsys.ErrReparse):
		return fmt.Errorf("config: %s: a symlink or junction is in the way; replace it with a real file or directory: %w", path, err)
	case errors.Is(err, winsys.ErrNotPrivate):
		return fmt.Errorf("config: %s is open to other accounts; make it private to you or remove it: %w", path, err)
	}
	return fmt.Errorf("config: %w", err)
}

// readPrivateFile reads p after verifying the whole chain from the Store directory down:
// every directory and the file itself must be private to the user and none may be a reparse
// point. The read itself refuses a reparse point, directory or device and stops at limit.
// Because each verified directory grants only the user, nobody else can swap the file
// between the check and the read.
func readPrivateFile(p privatePath, limit int64) ([]byte, error) {
	root, elem := chain(p.base, p.sub)
	dir, err := winsys.VerifyPrivateDir(root, elem...)
	if err != nil {
		return nil, privateErr(p.dir(), err)
	}
	path := filepath.Join(dir, p.name)
	if err := winsys.VerifyPrivate(path); err != nil {
		return nil, privateErr(path, err)
	}
	data, err := winsys.ReadFileNoFollow(path, limit)
	if err != nil {
		return nil, privateErr(path, err)
	}
	return data, nil
}

// ensurePrivateDir creates base\sub… with a protected DACL granting only the user; existing
// elements must already be private and are never changed. The path is checked to be a plain
// absolute local-drive path before anything on disk is touched, so a UNC root never reaches
// the network and no device or stream name is created. Missing directories above base are
// created privately too, under the deepest directory that already exists (a profile folder
// or a directory the caller chose), which is trusted as winsys roots are.
func ensurePrivateDir(kind, base string, sub ...string) (string, error) {
	full := filepath.Join(append([]string{base}, sub...)...)
	if err := checkLocalPath(full); err != nil {
		return "", fmt.Errorf("config: %s dir: %w", kind, err)
	}
	root, elem, err := existingRoot(filepath.Dir(base))
	if err != nil {
		return "", fmt.Errorf("config: create %s dir: %w", kind, err)
	}
	_, more := chain(base, sub)
	dir, err := winsys.MkdirPrivate(root, append(elem, more...)...)
	if err != nil {
		return "", privateErr(full, err)
	}
	return dir, nil
}

// existingRoot returns the deepest existing directory at or above dir and the missing
// elements below it, in order. dir has passed checkLocalPath; nothing is created here. Each
// Lstat judges only the final element it names: reparse points among the ancestors of the
// existing directory are followed by the OS and trusted, as a winsys root's ancestors are,
// and that directory itself becomes the trusted root (MkdirPrivate refuses it if it is a
// reparse point). Something other than a directory in the way is an error.
func existingRoot(dir string) (string, []string, error) {
	var missing []string
	for {
		info, err := os.Lstat(dir)
		if err == nil {
			if !info.IsDir() && info.Mode()&fs.ModeSymlink == 0 {
				return "", nil, fmt.Errorf("%s is not a directory", dir)
			}
			// A link here is left to winsys: MkdirPrivate refuses a reparse point as its root.
			return dir, missing, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", nil, err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", nil, fmt.Errorf("volume %s does not exist", dir)
		}
		missing = append([]string{filepath.Base(dir)}, missing...)
		dir = parent
	}
}

// checkLocalPath accepts only an absolute path on a drive letter whose every element passes
// winsys.CheckWindowsName, the rule winsys applies when it opens a path: no UNC share or
// \\?\ and \\.\ device prefix, and no element Win32 and NT would resolve differently.
func checkLocalPath(path string) error {
	clean := filepath.Clean(path)
	vol := filepath.VolumeName(clean)
	if !filepath.IsAbs(clean) || len(vol) != 2 || vol[1] != ':' || !isDriveLetter(vol[0]) {
		return fmt.Errorf("%q is not an absolute path on a local drive", path)
	}
	for _, name := range strings.Split(clean[len(vol):], `\`) {
		if name == "" {
			continue // the leading separator
		}
		if err := winsys.CheckWindowsName(name); err != nil {
			return fmt.Errorf("%q: %w", path, err)
		}
	}
	return nil
}

func isDriveLetter(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// screenListedName reports a history entry that cannot be a conversation file before it is
// opened: an id that is not path-safe, or a name Win32 would resolve differently from NT
// (CON.json maps to a device).
func screenListedName(path, name string) error {
	if err := checkConversationID(strings.TrimSuffix(name, historySuffix)); err != nil {
		return fmt.Errorf("config: %s is not a conversation file: %w", path, err)
	}
	if err := winsys.CheckWindowsName(name); err != nil {
		return fmt.Errorf("config: %s is not a conversation file: %w", path, err)
	}
	return nil
}

// checkPrivateDir verifies base\sub…, when it exists, is a chain of private real directories.
// A missing dir is fine.
func checkPrivateDir(kind, base string, sub ...string) error {
	root, elem := chain(base, sub)
	_, err := winsys.VerifyPrivateDir(root, elem...)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return fmt.Errorf("config: check %s dir: %w", kind, privateErr(filepath.Join(append([]string{base}, sub...)...), err))
}

// writePrivateFile replaces p atomically: the chain is made private (ensurePrivateDir), then
// winsys writes a temp file that is private from creation, flushes it and renames it over
// the old file relative to the pinned directory handle, replacing a symlink rather than
// writing through it. NTFS journals the rename; a directory cannot be flushed by handle.
func writePrivateFile(p privatePath, kind string, data []byte) error {
	dir, err := ensurePrivateDir(kind, p.base, p.sub...)
	if err != nil {
		return err
	}
	if err := winsys.WritePrivateFile(dir, p.name, data); err != nil {
		return fmt.Errorf("config: write %s: %w", kind, privateErr(p.path(), err))
	}
	return nil
}

// removePrivateFile removes p only when it is a private regular file inside a private chain.
// A missing file (or dir) is a no-op; a reparse point, directory or a file open to other
// accounts is an error and is left alone. what names the file in errors.
func removePrivateFile(p privatePath, what string) error {
	root, elem := chain(p.base, p.sub)
	dir, err := winsys.VerifyPrivateDir(root, elem...)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return privateErr(p.dir(), err)
	}
	path := filepath.Join(dir, p.name)
	// VerifyPrivate runs first: it refuses every reparse tag (Lstat reports some as regular
	// files), names Win32 maps to devices (CON.json) and a file another account can reach,
	// which fazai did not write.
	switch err := winsys.VerifyPrivate(path); {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case errors.Is(err, winsys.ErrReparse):
		return fmt.Errorf("config: %s is not a regular file; refusing to delete it: %w", path, err)
	case err != nil:
		return fmt.Errorf("config: refusing to delete %s: %w", what, privateErr(path, err))
	}
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("config: stat %s: %w", what, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("config: %s is not a regular file; refusing to delete it", path)
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("config: delete %s: %w", what, err)
	}
	return nil
}
