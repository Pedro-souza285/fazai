package health

import (
	"context"
	"errors"
	"io/fs"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

// defaultPrivateTree is the Windows private root for agent checks: the same per-user tree under
// LOCALAPPDATA, with a protected DACL granting only the user, that agent sessions get. TEMP is not
// used: its inherited ACLs may let others in.
func defaultPrivateTree(env []string) (*privateTree, error) {
	t, err := agent.NewPrivateTree(env, "fazai-health-")
	if err != nil {
		return nil, err
	}
	return &privateTree{root: t.Root(), mkdir: t.Mkdir, remove: t.Remove}, nil
}

// claudePrivateTree is the empty working directory for the Claude check. On Windows it is the
// private tree too, unless a test injects mk.
func claudePrivateTree(env []string, mk func(dir, pattern string) (string, error)) (*privateTree, error) {
	return preparePrivateDir(env, mk)
}

// verifyPrivateFolder refuses a folder that is a reparse point or that anyone but the user (and
// SYSTEM and Administrators) can reach, so a test seam can't put a check's state, or a copied
// login, in a folder with broad inherited ACLs.
func verifyPrivateFolder(path string) error { return winsys.VerifyPrivate(path) }

// chmodPrivate does nothing on Windows: mode bits don't reach the DACL, which
// verifyPrivateFolder has already checked.
func chmodPrivate(string) error { return nil }

// errDetail is the Detail for a storage, lookup or start error on Windows. The errors of
// winsys, agent and os name profile folders, login files, SIDs and DACLs, so the detail is
// built only from fixed phrases: one per cause, with every member of a joined error reported.
func errDetail(err error) string {
	var parts []string
	seen := map[string]bool{}
	for _, c := range causes(err) {
		p := errClass(c)
		if !seen[p] {
			seen[p] = true
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "; ")
}

// cleanupDetail is a failed cleanup's detail on Windows: fixed phrases, as errDetail.
func cleanupDetail(err error) string { return errDetail(err) }

// causes splits err into the errors it joins, through any wrappers around a join. An error that
// joins nothing is one cause, classified along its whole chain.
func causes(err error) []error {
	if err == nil {
		return nil
	}
	switch x := err.(type) {
	case interface{ Unwrap() []error }:
		var out []error
		for _, e := range x.Unwrap() {
			out = append(out, causes(e)...)
		}
		if len(out) > 0 {
			return out
		}
	case interface{ Unwrap() error }:
		if inner := causes(x.Unwrap()); len(inner) > 1 {
			return inner
		}
	}
	return []error{err}
}

// errClass names one cause by what can be done about it, never by its text.
func errClass(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, winsys.ErrNotPrivate):
		return "not private to this user"
	case errors.Is(err, winsys.ErrReparse):
		return "is a link or junction"
	case errors.Is(err, winsys.ErrConflict):
		return "changed while it was being replaced"
	case errors.Is(err, winsys.ErrUnsupportedShim):
		return "unsupported launcher"
	case errors.Is(err, winsys.ErrBatchFile):
		return "batch files can't be started"
	case errors.Is(err, agent.ErrCodexNotLoggedIn):
		return "not logged in"
	case errors.Is(err, windows.ERROR_SHARING_VIOLATION), errors.Is(err, windows.ERROR_LOCK_VIOLATION):
		return "in use by another program"
	case errors.Is(err, windows.ERROR_DIR_NOT_EMPTY):
		return "folder not empty"
	case errors.Is(err, windows.ERROR_DISK_FULL), errors.Is(err, windows.ERROR_HANDLE_DISK_FULL):
		return "disk full"
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	case errors.Is(err, fs.ErrNotExist):
		return "not found"
	case errors.Is(err, fs.ErrExist):
		return "already exists"
	}
	return "failed"
}
