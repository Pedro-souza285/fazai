//go:build !windows

package health

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	tmpfsMagic = 0x01021994
	ramfsMagic = 0x858458f6
)

// privateDirCandidates lists the memory-backed roots to try: the user's absolute
// XDG_RUNTIME_DIR from env, then /dev/shm. There is no on-disk fallback: if none verifies,
// preparePrivateDir fails closed so CLI artifacts never leave memory.
func privateDirCandidates(env []string) []string {
	var candidates []string
	if rt := envValue(env, "XDG_RUNTIME_DIR"); rt != "" && filepath.IsAbs(rt) {
		candidates = append(candidates, rt)
	}
	candidates = append(candidates, "/dev/shm")
	return candidates
}

// verifyMemoryDir checks that path is a real directory (not a symlink) on tmpfs or ramfs, and
// that a shared-writable base is sticky (as /dev/shm is) so another user cannot remove our root.
func verifyMemoryDir(path string) error {
	if !filepath.IsAbs(path) {
		return errors.New("not an absolute path")
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return errors.New("is a symlink")
	}
	if !st.IsDir() {
		return errors.New("not a directory")
	}
	if perm := st.Mode().Perm(); perm&0o022 != 0 && st.Mode()&os.ModeSticky == 0 {
		return fmt.Errorf("shared writable directory without sticky bit (mode %04o)", perm)
	}
	var sfs syscall.Statfs_t
	if err := syscall.Statfs(path, &sfs); err != nil {
		return fmt.Errorf("stat filesystem: %w", err)
	}
	switch uint64(sfs.Type) {
	case tmpfsMagic, ramfsMagic:
		return nil
	default:
		return fmt.Errorf("filesystem type %#x is not tmpfs or ramfs", uint64(sfs.Type))
	}
}

// verifyPrivateRoot checks the root created beneath a verified memory base: a real 0700
// directory owned by this process on tmpfs or ramfs.
func verifyPrivateRoot(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return errors.New("not a directory")
	}
	if perm := st.Mode().Perm(); perm != 0o700 {
		return fmt.Errorf("mode %04o, want 0700", perm)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("owner information unavailable")
	}
	if int(sys.Uid) != os.Geteuid() {
		return fmt.Errorf("owned by uid %d, want %d", sys.Uid, os.Geteuid())
	}
	return verifyMemoryDir(path)
}

// preparePrivateDirIn tries each candidate base and creates a verified 0700 temp root beneath the
// first usable memory filesystem. It is the narrow seam for testing absent/unsafe bases.
func preparePrivateDirIn(candidates []string) (string, error) {
	var reasons []string
	for _, candidate := range candidates {
		base := filepath.Clean(candidate)
		if base == "." || base == "" || !filepath.IsAbs(base) {
			reasons = append(reasons, fmt.Sprintf("%q: not an absolute path", candidate))
			continue
		}
		if err := verifyMemoryDir(base); err != nil {
			reasons = append(reasons, fmt.Sprintf("%s: %v", base, err))
			continue
		}
		dir, err := os.MkdirTemp(base, "fazai-health-")
		if err != nil {
			reasons = append(reasons, fmt.Sprintf("%s: %v", base, err))
			continue
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			_ = os.RemoveAll(dir)
			reasons = append(reasons, fmt.Sprintf("%s: chmod private directory: %v", base, err))
			continue
		}
		if err := verifyPrivateRoot(dir); err != nil {
			_ = os.RemoveAll(dir)
			reasons = append(reasons, fmt.Sprintf("%s: %v", base, err))
			continue
		}
		return dir, nil
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "no candidate directories")
	}
	return "", fmt.Errorf("health: no verified tmpfs/ramfs directory for private state (%s)", strings.Join(reasons, "; "))
}

// defaultPrivateTree is the Linux private root for agent checks: a verified 0700 directory on a
// memory filesystem, never on disk.
func defaultPrivateTree(env []string) (*privateTree, error) {
	dir, err := preparePrivateDirIn(privateDirCandidates(env))
	if err != nil {
		return nil, err
	}
	return plainTree(dir), nil
}

// chmodPrivate narrows an injected folder to 0700, as before the Windows port.
func chmodPrivate(dir string) error { return os.Chmod(dir, 0o700) }

// claudePrivateTree is the empty working directory for the Claude check: os.MkdirTemp unless a
// test injects mk, as before the Windows port.
func claudePrivateTree(_ []string, mk func(dir, pattern string) (string, error)) (*privateTree, error) {
	if mk == nil {
		mk = os.MkdirTemp
	}
	return injectedTree(mk)
}

// verifyPrivateFolder adds nothing on Linux: the tree is a 0700 folder on a verified memory
// filesystem, and the Codex login there is a link, never a copy.
func verifyPrivateFolder(string) error { return nil }

// errDetail is the Detail for a storage, lookup or start error: on Linux the error itself, as
// before the Windows port.
func errDetail(err error) string { return err.Error() }

// cleanupDetail is a failed cleanup's detail on Linux: the error without its path.
func cleanupDetail(err error) string { return pathless(err).Error() }

// pathless drops the path from a file-system error; any other error is kept as is.
func pathless(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("%s: %w", pe.Op, pe.Err)
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return fmt.Errorf("%s: %w", le.Op, le.Err)
	}
	return err
}
