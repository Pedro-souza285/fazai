package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
	"unicode/utf8"
)

// codexAuthMaxBytes bounds the Codex login file fazai reads, copies or writes back. A ChatGPT
// login is a few KiB.
const codexAuthMaxBytes = 1 << 20

// ErrCodexNotLoggedIn reports that the user's Codex home has no auth.json.
var ErrCodexNotLoggedIn = errors.New("agent: Codex isn't logged in")

// errCodexAuthSourceChanged reports that the user's own login file changed while a session
// held a private copy: the user's file wins and nothing is written.
var errCodexAuthSourceChanged = errors.New("agent: Codex login file changed during the session")

// codexAuthLogf receives the one credential-free line written when a write-back is skipped
// because the user's file changed meanwhile. Tests replace it.
var codexAuthLogf = log.Printf

type codexNotLoggedInError struct{ home string }

func (e *codexNotLoggedInError) Error() string {
	return fmt.Sprintf("agent: Codex isn't logged in: no auth.json in %s", e.home)
}

func (e *codexNotLoggedInError) Unwrap() []error {
	return []error{ErrCodexNotLoggedIn, fs.ErrNotExist}
}

// CodexAuthSource locates the user's existing Codex login: CODEX_HOME/auth.json, else
// <home>/.codex/auth.json where home is HOME on Linux and USERPROFILE on Windows. It only
// stats the file. A missing file returns an error matching ErrCodexNotLoggedIn.
//
// On Windows the raw CODEX_HOME or USERPROFILE must be an absolute local-drive path of plain
// elements before anything touches the disk, the Codex home must be a plain directory and the
// login a plain file (neither a reparse point). Linux keeps its checks: auth.json may be a
// symlink to a regular file.
func CodexAuthSource(baseEnv []string) (string, error) {
	codexHome := envValue(baseEnv, "CODEX_HOME")
	if codexHome != "" {
		if err := checkCodexHomeValue("CODEX_HOME", codexHome); err != nil {
			return "", err
		}
	} else {
		home := envValue(baseEnv, userHomeVar)
		if home == "" {
			return "", fmt.Errorf("agent: cannot find Codex login: neither CODEX_HOME nor %s is set", userHomeVar)
		}
		if err := checkCodexHomeValue(userHomeVar, home); err != nil {
			return "", err
		}
		codexHome = filepath.Join(home, ".codex")
	}
	absHome, err := filepath.Abs(codexHome)
	if err != nil {
		return "", fmt.Errorf("resolve Codex home: %w", err)
	}
	auth := filepath.Join(absHome, "auth.json")
	st, err := statCodexAuth(absHome, auth)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &codexNotLoggedInError{home: absHome}
		}
		return "", fmt.Errorf("agent: cannot access Codex login %s: %w", auth, err)
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("agent: Codex login %s is not a regular file", auth)
	}
	return auth, nil
}

// CodexLogin is the user's Codex login made visible inside a private CODEX_HOME. On Linux it is
// a symlink to the user's own auth.json, so Codex refreshes it in place. On Windows it is a
// private copy, and Finish writes a refreshed login back under strict guards.
type CodexLogin struct {
	mu   sync.Mutex
	done bool
	plat codexLoginPlatform
}

// LinkCodexLogin exposes the login found by CodexAuthSource(baseEnv) as codexHome\auth.json.
// codexHome must be a private directory created for this run. Health probes and sessions use
// the same helper so every Codex child sees the login the same way.
func LinkCodexLogin(baseEnv []string, codexHome string) (*CodexLogin, error) {
	src, err := CodexAuthSource(baseEnv)
	if err != nil {
		return nil, err
	}
	return linkCodexLoginFrom(src, codexHome)
}

func linkCodexLoginFrom(src, codexHome string) (*CodexLogin, error) {
	plat, err := linkCodexLoginPlatform(src, filepath.Join(codexHome, "auth.json"))
	if err != nil {
		return nil, err
	}
	return &CodexLogin{plat: plat}, nil
}

// Finish ends the login's use. Call it only after every Codex child using it has exited. On
// Windows it writes a refreshed login back to the user's file when, and only when, the user's
// file still holds exactly the bytes copied in. It is safe on nil and idempotent.
func (l *CodexLogin) Finish() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done {
		return nil
	}
	l.done = true
	return l.plat.finish()
}

// codexAuthStore is the file access a write-back needs, kept behind an interface so the
// decision is tested on every platform with a fake.
type codexAuthStore interface {
	// readCopy returns the private copy as the child left it.
	readCopy() ([]byte, error)
	// replaceSource atomically replaces the user's file with data, keeping its ACL, after check
	// accepted its current bytes. It never creates the user's file. A file that changed
	// between check and replace fails with an error isConflict recognizes; a failure to clean
	// up after that comes back joined with it.
	replaceSource(data []byte, check func(current []byte) error) error
	// isConflict reports one error (not a join of several) that means the user's file changed
	// or went away while the session ran.
	isConflict(err error) bool
}

// syncCodexAuth writes a refreshed private copy back to the user's file. Nothing is written
// when the copy is unchanged, unreadable, missing, empty, an empty object, not valid UTF-8 or
// not a JSON object, or when the user's file no longer holds original or is gone (it is never
// recreated). A changed or removed user file is logged, without any login data, and is not an
// error by itself: the user's file wins. Any other failure, including one cleaning up after a
// conflict, is returned.
func syncCodexAuth(store codexAuthStore, original []byte) error {
	current, err := store.readCopy()
	defer zeroBytes(current)
	write, err := decideCodexAuthWriteBack(original, current, err)
	if err != nil || !write {
		return err
	}
	err = store.replaceSource(current, func(source []byte) error {
		if !bytes.Equal(source, original) {
			return errCodexAuthSourceChanged
		}
		return nil
	})
	if err == nil {
		return nil
	}
	conflict, rest := splitCodexAuthConflict(err, func(e error) bool {
		return store.isConflict(e) || errors.Is(e, errCodexAuthSourceChanged) || errors.Is(e, fs.ErrNotExist)
	})
	if conflict {
		codexAuthLogf("agent: Codex refreshed its login, but your Codex login file changed or was removed during the session; kept your file")
		if rest != nil {
			return fmt.Errorf("agent: kept your changed Codex login file, but couldn't clean up after the refreshed login: %w", rest)
		}
		return nil
	}
	return fmt.Errorf("agent: couldn't save the refreshed Codex login: %w", err)
}

// splitCodexAuthConflict separates conflict errors from the rest of a (possibly joined)
// replacement error, so a cleanup failure that accompanied a conflict is never hidden by it.
func splitCodexAuthConflict(err error, isConflict func(error) bool) (bool, error) {
	if err == nil {
		return false, nil
	}
	var parts []error
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		parts = j.Unwrap()
	} else {
		parts = []error{err}
	}
	conflict := false
	var rest []error
	for _, p := range parts {
		if p == nil {
			continue
		}
		if isConflict(p) {
			conflict = true
			continue
		}
		rest = append(rest, p)
	}
	if !conflict {
		return false, err
	}
	return true, errors.Join(rest...)
}

// decideCodexAuthWriteBack is the pure write-back decision: write only a readable, valid,
// changed copy. Its errors never include login data.
func decideCodexAuthWriteBack(original, current []byte, readErr error) (bool, error) {
	if readErr != nil {
		if errors.Is(readErr, fs.ErrNotExist) {
			return false, errors.New("agent: Codex removed its private login copy; your Codex login file was left unchanged")
		}
		return false, fmt.Errorf("agent: couldn't read Codex's private login copy; your Codex login file was left unchanged: %w", readErr)
	}
	if bytes.Equal(current, original) {
		return false, nil
	}
	if err := validCodexAuth(current, true); err != nil {
		return false, fmt.Errorf("agent: Codex left an invalid private login copy (%v); your Codex login file was left unchanged", err)
	}
	return true, nil
}

// validCodexAuth accepts one bounded JSON object of valid UTF-8; with members it must also have
// at least one member, as any login written back over the user's file must. It inspects
// structure only: no value is decoded or copied out of data.
func validCodexAuth(data []byte, members bool) error {
	if len(data) == 0 {
		return errors.New("empty")
	}
	if len(data) > codexAuthMaxBytes {
		return errors.New("too large")
	}
	if !utf8.Valid(data) {
		return errors.New("not valid UTF-8")
	}
	if !json.Valid(data) {
		return errors.New("not JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return errors.New("not a JSON object")
	}
	if members {
		// The next token is either the first key (a field name, never a value) or the end.
		if tok, err := dec.Token(); err != nil || tok == json.Delim('}') {
			return errors.New("an empty JSON object")
		}
	}
	return nil
}
