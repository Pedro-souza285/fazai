package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// userHomeVar names the variable agent CLIs derive the user's home from: on Windows the
// profile folder, as Codex's (Rust) and OpenCode's (Node) home-dir lookups resolve it.
const userHomeVar = "USERPROFILE"

// checkCodexHomeValue rejects a UNC, device, relative or dot-element CODEX_HOME or USERPROFILE
// before any file system access: the login must come from a folder on this machine's disks.
func checkCodexHomeValue(name, value string) error {
	if _, err := trustedLocalRoot(value); err != nil {
		return fmt.Errorf("agent: %s %q isn't a usable local folder path: %w", name, value, err)
	}
	return nil
}

// statCodexAuth looks at the Codex home and its auth.json without following reparse points:
// the home must be a plain directory, and a reparse point in place of auth.json is reported as
// not a regular file. ReplaceFileKeepACL holds the write-back to the same rules.
func statCodexAuth(home, auth string) (os.FileInfo, error) {
	st, err := os.Lstat(home)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return nil, fmt.Errorf("Codex home %s is not a plain folder", home)
	}
	return os.Lstat(auth)
}

// codexLoginPlatform holds what a Windows write-back needs: the user's file, the private copy
// and the exact bytes copied in. Windows symlinks need a privilege ordinary users lack, so the
// login is copied instead.
type codexLoginPlatform struct {
	src, dst string
	original []byte
}

// linkCodexLoginPlatform copies the user's auth.json into the private home. The Codex home must
// be a plain folder and the source a private regular file (owner and allow ACEs limited to the
// user, SYSTEM and Administrators), neither a reparse point, at most codexAuthMaxBytes, valid
// UTF-8 and a JSON object: a login readable by other accounts could not be written back safely,
// so it is refused up front. The copy is created private through the private directory's
// pinned handle.
func linkCodexLoginPlatform(src, dst string) (codexLoginPlatform, error) {
	st, err := statCodexAuth(filepath.Dir(src), src)
	if err != nil {
		return codexLoginPlatform{}, fmt.Errorf("agent: cannot access Codex login %s: %w", src, err)
	}
	if !st.Mode().IsRegular() {
		return codexLoginPlatform{}, fmt.Errorf("agent: Codex login %s is not a regular file", src)
	}
	if err := winsys.VerifyPrivate(src); err != nil {
		return codexLoginPlatform{}, fmt.Errorf("agent: Codex login file %s must be a regular file only your account can read: %w", src, err)
	}
	data, err := winsys.ReadFileNoFollow(src, codexAuthMaxBytes)
	if err != nil {
		return codexLoginPlatform{}, fmt.Errorf("agent: read Codex login %s: %w", src, err)
	}
	if err := validCodexAuth(data, false); err != nil {
		zeroBytes(data)
		return codexLoginPlatform{}, fmt.Errorf("agent: Codex login file %s isn't valid (%v). Run codex login.", src, err)
	}
	dir, name := filepath.Dir(dst), filepath.Base(dst)
	if err := winsys.WritePrivateFile(dir, name, data); err != nil {
		zeroBytes(data)
		return codexLoginPlatform{}, fmt.Errorf("agent: copy Codex login into private home: %w", err)
	}
	return codexLoginPlatform{src: src, dst: dst, original: data}, nil
}

// finish runs the guarded write-back and then forgets the copied bytes.
func (p codexLoginPlatform) finish() error {
	if p.src == "" {
		return nil
	}
	defer zeroBytes(p.original)
	return syncCodexAuth(winCodexAuthStore{src: p.src, dst: p.dst}, p.original)
}

type winCodexAuthStore struct{ src, dst string }

// readCopy accepts the private copy only while it and its folder are still private: a copy
// someone else could have written must never become the user's real login. The copy is checked
// again after reading, so a DACL widened during the read is refused too.
func (s winCodexAuthStore) readCopy() ([]byte, error) {
	if err := winsys.VerifyPrivate(filepath.Dir(s.dst)); err != nil {
		return nil, fmt.Errorf("private Codex home: %w", err)
	}
	if err := winsys.VerifyPrivate(s.dst); err != nil {
		return nil, err
	}
	data, err := winsys.ReadFileNoFollow(s.dst, codexAuthMaxBytes)
	if err != nil {
		return nil, err
	}
	if err := winsys.VerifyPrivate(s.dst); err != nil {
		zeroBytes(data)
		return nil, err
	}
	return data, nil
}

// replaceSource relies on winsys.ReplaceFileKeepACL: it pins the source's folder without
// following reparse points, opens an existing source only (a removed file is reported, never
// recreated), and returns check's veto as is. A conflict found after the temporary file exists
// comes back as errors.Join(conflict, failure to delete the temporary file), which
// syncCodexAuth splits so the second is reported.
func (s winCodexAuthStore) replaceSource(data []byte, check func([]byte) error) error {
	return winsys.ReplaceFileKeepACL(s.src, data, codexAuthMaxBytes, check)
}

// isConflict recognizes winsys's identity, DACL or bytes change between look and rename.
func (winCodexAuthStore) isConflict(err error) bool { return errors.Is(err, winsys.ErrConflict) }
