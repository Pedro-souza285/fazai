//go:build !windows

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// traceDir is the folder FAZAI_TRACE_DIR names, checked as written.
func traceDir(raw string) (string, error) { return checkUnixTraceDir(raw) }

// createTraceFile creates dir/name exclusively with mode 0600. dir is made (0700, one level) when
// missing; an existing dir must be a real directory, owned by the user, with no group or other
// access. It is checked through the handle the file is then created in, and its mode is never
// changed. Ancestors of dir are the user's choice and are not judged.
func createTraceFile(dir, name string) (*os.File, error) {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("trace folder: %w", err)
	}
	dfd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open trace folder", Path: dir, Err: err}
	}
	defer unix.Close(dfd)
	if err := checkPrivateFD(dfd, true); err != nil {
		return nil, fmt.Errorf("trace folder %s %w", dir, err)
	}
	path := filepath.Join(dir, name)
	fd, err := unix.Openat(dfd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, &os.PathError{Op: "create", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
	if err := checkPrivateFD(fd, false); err != nil {
		// The name was created by this call (O_EXCL) in the directory still held open.
		return nil, errors.Join(fmt.Errorf("trace file %s %w", path, err), f.Close(), unix.Unlinkat(dfd, name, 0))
	}
	return f, nil
}

// checkPrivateFD requires the kind asked for, the current user as owner and no group or other
// permission bits.
func checkPrivateFD(fd int, dir bool) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("cannot be checked: %w", err)
	}
	want, kind := uint32(unix.S_IFREG), "a regular file"
	if dir {
		want, kind = unix.S_IFDIR, "a directory"
	}
	switch {
	case uint32(st.Mode)&unix.S_IFMT != want:
		return fmt.Errorf("is not %s", kind)
	case int(st.Uid) != os.Geteuid():
		return errors.New("is not owned by the user fazai runs as")
	case st.Mode&0o077 != 0:
		return fmt.Errorf("is open to other users (mode %04o); make it private with chmod 700", st.Mode&0o7777)
	}
	return nil
}
