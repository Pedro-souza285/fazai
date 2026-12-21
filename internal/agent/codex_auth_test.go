package agent

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Dummy login bodies: no real account data ever appears in tests.
var (
	testAuthOriginal = []byte(`{"tokens":{"refresh_token":"dummy-refresh-original"}}`)
	testAuthRefresh  = []byte(`{"tokens":{"refresh_token":"dummy-refresh-rotated"}}`)
	testAuthUserEdit = []byte(`{"tokens":{"refresh_token":"dummy-refresh-user-edit"}}`)
)

// errFakeConflict stands in for winsys.ErrConflict.
var errFakeConflict = errors.New("fake: target changed")

// fakeAuthStore is an in-memory user file plus private copy that mirrors ReplaceFileKeepACL:
// a removed source is reported and never recreated, check sees the current bytes and its veto
// is returned as is, and any failure after the temporary file exists comes back joined with
// the failure to delete it (discardErr).
type fakeAuthStore struct {
	source     []byte
	removed    bool
	copy       []byte
	copyErr    error
	replErr    error
	discardErr error
	changeAt   func() // runs after check, before the replacement, to model a racing edit
	writes     int
}

func (s *fakeAuthStore) readCopy() ([]byte, error) {
	if s.copyErr != nil {
		return nil, s.copyErr
	}
	return append([]byte(nil), s.copy...), nil
}

func (s *fakeAuthStore) replaceSource(data []byte, check func([]byte) error) error {
	if s.removed {
		return &fs.PathError{Op: "open", Path: "auth.json", Err: fs.ErrNotExist}
	}
	before := append([]byte(nil), s.source...)
	if err := check(before); err != nil {
		return err
	}
	if s.changeAt != nil {
		s.changeAt()
	}
	var err error
	switch {
	case s.removed || !bytes.Equal(before, s.source):
		err = fmt.Errorf("fake: auth.json %w", errFakeConflict)
	case s.replErr != nil:
		err = s.replErr
	}
	if err != nil {
		return errors.Join(err, s.discardErr)
	}
	s.source = append([]byte(nil), data...)
	s.writes++
	return nil
}

func (s *fakeAuthStore) isConflict(err error) bool { return errors.Is(err, errFakeConflict) }

func captureCodexAuthLog(t *testing.T) *[]string {
	t.Helper()
	var lines []string
	old := codexAuthLogf
	codexAuthLogf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	t.Cleanup(func() { codexAuthLogf = old })
	return &lines
}

func requireNoLoginData(t *testing.T, where, text string) {
	t.Helper()
	if strings.Contains(text, "dummy-refresh") || strings.Contains(text, "tokens") {
		t.Fatalf("%s carries login data: %q", where, text)
	}
}

func TestSyncCodexAuthWritesRefreshedLogin(t *testing.T) {
	logs := captureCodexAuthLog(t)
	s := &fakeAuthStore{source: bytes.Clone(testAuthOriginal), copy: bytes.Clone(testAuthRefresh)}
	if err := syncCodexAuth(s, testAuthOriginal); err != nil {
		t.Fatalf("syncCodexAuth: %v", err)
	}
	if s.writes != 1 || !bytes.Equal(s.source, testAuthRefresh) {
		t.Fatalf("writes = %d, source = %q; want the rotated login written once", s.writes, s.source)
	}
	if len(*logs) != 0 {
		t.Fatalf("unexpected log lines %q", *logs)
	}
}

func TestSyncCodexAuthUnchangedWritesNothing(t *testing.T) {
	s := &fakeAuthStore{source: bytes.Clone(testAuthOriginal), copy: bytes.Clone(testAuthOriginal)}
	if err := syncCodexAuth(s, testAuthOriginal); err != nil {
		t.Fatalf("syncCodexAuth: %v", err)
	}
	if s.writes != 0 {
		t.Fatalf("unchanged login written %d times", s.writes)
	}
}

func TestSyncCodexAuthSourceEditedDuringSessionWins(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(s *fakeAuthStore)
		removed bool
	}{
		{"edited before finish", func(s *fakeAuthStore) { s.source = bytes.Clone(testAuthUserEdit) }, false},
		{"edited during replace", func(s *fakeAuthStore) {
			s.changeAt = func() { s.source = bytes.Clone(testAuthUserEdit) }
		}, false},
		{"removed before finish", func(s *fakeAuthStore) { s.removed, s.source = true, nil }, true},
		{"removed during replace", func(s *fakeAuthStore) {
			s.changeAt = func() { s.removed, s.source = true, nil }
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureCodexAuthLog(t)
			s := &fakeAuthStore{source: bytes.Clone(testAuthOriginal), copy: bytes.Clone(testAuthRefresh)}
			tc.prepare(s)
			if err := syncCodexAuth(s, testAuthOriginal); err != nil {
				t.Fatalf("syncCodexAuth = %v, want nil: the user's file wins", err)
			}
			if s.writes != 0 {
				t.Fatalf("writes = %d, want the user's file left alone", s.writes)
			}
			if tc.removed && (s.source != nil || !s.removed) {
				t.Fatalf("a removed login was recreated: %q", s.source)
			}
			if !tc.removed && !bytes.Equal(s.source, testAuthUserEdit) {
				t.Fatalf("source = %q, want the user's edit kept", s.source)
			}
			if len(*logs) != 1 {
				t.Fatalf("log lines = %q, want one conflict line", *logs)
			}
			requireNoLoginData(t, "conflict log", (*logs)[0])
		})
	}
}

// A conflict found after the temporary file exists may come back joined with a failure to
// delete that file: the user's file still wins, but the leftover is reported, not hidden.
func TestSyncCodexAuthConflictKeepsCleanupFailure(t *testing.T) {
	logs := captureCodexAuthLog(t)
	s := &fakeAuthStore{source: bytes.Clone(testAuthOriginal), copy: bytes.Clone(testAuthRefresh), discardErr: errors.New("delete temporary file: access denied")}
	s.changeAt = func() { s.source = bytes.Clone(testAuthUserEdit) }
	err := syncCodexAuth(s, testAuthOriginal)
	if err == nil || !strings.Contains(err.Error(), "delete temporary file: access denied") {
		t.Fatalf("syncCodexAuth = %v, want the cleanup failure", err)
	}
	if errors.Is(err, errFakeConflict) {
		t.Fatalf("the conflict itself was reported as a failure: %v", err)
	}
	requireNoLoginData(t, "error", err.Error())
	if s.writes != 0 || !bytes.Equal(s.source, testAuthUserEdit) {
		t.Fatalf("writes = %d, source = %q; want the user's edit kept", s.writes, s.source)
	}
	if len(*logs) != 1 {
		t.Fatalf("log lines = %q, want one conflict line", *logs)
	}
	requireNoLoginData(t, "conflict log", (*logs)[0])
}

func TestSplitCodexAuthConflict(t *testing.T) {
	isConflict := func(e error) bool { return errors.Is(e, errFakeConflict) }
	other := errors.New("other failure")
	for _, tc := range []struct {
		name     string
		err      error
		conflict bool
		rest     error
	}{
		{"nil", nil, false, nil},
		{"plain failure", other, false, other},
		{"bare conflict", errFakeConflict, true, nil},
		{"joined alone", errors.Join(fmt.Errorf("x: %w", errFakeConflict), nil), true, nil},
		{"joined with cleanup", errors.Join(errFakeConflict, other), true, other},
		{"failure with cleanup", errors.Join(other, errors.New("cleanup")), false, nil},
	} {
		conflict, rest := splitCodexAuthConflict(tc.err, isConflict)
		if conflict != tc.conflict {
			t.Errorf("%s: conflict = %v, want %v", tc.name, conflict, tc.conflict)
		}
		if tc.rest != nil && !errors.Is(rest, tc.rest) {
			t.Errorf("%s: rest = %v, want %v", tc.name, rest, tc.rest)
		}
		if tc.conflict && tc.rest == nil && rest != nil {
			t.Errorf("%s: rest = %v, want nil", tc.name, rest)
		}
		if !tc.conflict && !errors.Is(rest, tc.err) {
			t.Errorf("%s: a non-conflict error was not returned whole: %v", tc.name, rest)
		}
	}
}

func TestSyncCodexAuthReplacementFailureIsReportedWithoutLoginData(t *testing.T) {
	s := &fakeAuthStore{
		source:  bytes.Clone(testAuthOriginal),
		copy:    bytes.Clone(testAuthRefresh),
		replErr: errors.New("rename refused"),
	}
	err := syncCodexAuth(s, testAuthOriginal)
	if err == nil || !strings.Contains(err.Error(), "couldn't save the refreshed Codex login") {
		t.Fatalf("syncCodexAuth = %v, want a save failure", err)
	}
	requireNoLoginData(t, "error", err.Error())
	if !bytes.Equal(s.source, testAuthOriginal) {
		t.Fatalf("source changed after a failed replacement: %q", s.source)
	}
}

func TestSyncCodexAuthRefusesBadCopies(t *testing.T) {
	for name, s := range map[string]*fakeAuthStore{
		"missing":      {copyErr: &fs.PathError{Op: "open", Path: "auth.json", Err: fs.ErrNotExist}},
		"unreadable":   {copyErr: errors.New("access denied")},
		"empty":        {copy: []byte{}},
		"empty object": {copy: []byte(" { } ")},
		"invalid utf8": {copy: []byte("{\"tokens\":\"dummy-refresh-\xff\"}")},
		"corrupt":      {copy: []byte(`{"tokens":{"refresh_token":"dummy-refresh-rotated"`)},
		"array":        {copy: []byte(`["dummy-refresh-rotated"]`)},
		"string":       {copy: []byte(`"dummy-refresh-rotated"`)},
		"null":         {copy: []byte(`null`)},
		"trailing":     {copy: []byte(`{"a":1} {"b":2}`)},
	} {
		t.Run(name, func(t *testing.T) {
			s.source = bytes.Clone(testAuthOriginal)
			err := syncCodexAuth(s, testAuthOriginal)
			if err == nil || !strings.Contains(err.Error(), "your Codex login file was left unchanged") {
				t.Fatalf("syncCodexAuth = %v, want a clear refusal", err)
			}
			requireNoLoginData(t, "error", err.Error())
			if s.writes != 0 || !bytes.Equal(s.source, testAuthOriginal) {
				t.Fatalf("bad copy reached the user's file: writes = %d, source = %q", s.writes, s.source)
			}
		})
	}
}

func TestDecideCodexAuthWriteBack(t *testing.T) {
	for _, tc := range []struct {
		name      string
		current   []byte
		readErr   error
		wantWrite bool
		wantErr   bool
	}{
		{"unchanged", testAuthOriginal, nil, false, false},
		{"refreshed", testAuthRefresh, nil, true, false},
		{"whitespace object", []byte(" \n{\"a\":1}\n"), nil, true, false},
		{"missing", nil, fs.ErrNotExist, false, true},
		{"empty", []byte{}, nil, false, true},
		{"not json", []byte("dummy"), nil, false, true},
		{"empty object", []byte("{}"), nil, false, true},
		{"invalid utf8", []byte("{\"a\":\"\xff\"}"), nil, false, true},
		{"too large", append(append([]byte(`{"a":"`), bytes.Repeat([]byte("x"), codexAuthMaxBytes)...), `"}`...), nil, false, true},
	} {
		write, err := decideCodexAuthWriteBack(testAuthOriginal, tc.current, tc.readErr)
		if write != tc.wantWrite || (err != nil) != tc.wantErr {
			t.Errorf("%s: write = %v, err = %v; want write %v, error %v", tc.name, write, err, tc.wantWrite, tc.wantErr)
		}
	}
}

func TestCodexLoginFinishIsNilSafeAndIdempotent(t *testing.T) {
	var nilLogin *CodexLogin
	if err := nilLogin.Finish(); err != nil {
		t.Fatalf("nil Finish = %v", err)
	}
	l := &CodexLogin{}
	for i := 0; i < 2; i++ {
		if err := l.Finish(); err != nil {
			t.Fatalf("Finish #%d = %v", i+1, err)
		}
	}
}

func TestCodexAuthSourceResolution(t *testing.T) {
	dir := t.TempDir()
	codexHome := filepath.Join(dir, "custom-codex")
	userHome := filepath.Join(dir, "user")
	for _, d := range []string{codexHome, filepath.Join(userHome, ".codex")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{filepath.Join(codexHome, "auth.json"), filepath.Join(userHome, ".codex", "auth.json")} {
		if err := os.WriteFile(p, testAuthOriginal, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	got, err := CodexAuthSource([]string{"CODEX_HOME=" + codexHome, userHomeVar + "=" + userHome})
	if err != nil || got != filepath.Join(codexHome, "auth.json") {
		t.Fatalf("CODEX_HOME source = %q, %v", got, err)
	}
	got, err = CodexAuthSource([]string{userHomeVar + "=" + userHome})
	if err != nil || got != filepath.Join(userHome, ".codex", "auth.json") {
		t.Fatalf("home source = %q, %v", got, err)
	}

	_, err = CodexAuthSource([]string{"CODEX_HOME=" + filepath.Join(dir, "absent")})
	if !errors.Is(err, ErrCodexNotLoggedIn) || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing login = %v, want ErrCodexNotLoggedIn", err)
	}
	if !strings.Contains(err.Error(), "Codex isn't logged in: no auth.json in") {
		t.Fatalf("missing login text = %q", err)
	}

	_, err = CodexAuthSource(nil)
	if err == nil || !strings.Contains(err.Error(), "neither CODEX_HOME nor "+userHomeVar+" is set") {
		t.Fatalf("no home = %v", err)
	}

	if err := os.Mkdir(filepath.Join(dir, "dirlogin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "dirlogin", "auth.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := CodexAuthSource([]string{"CODEX_HOME=" + filepath.Join(dir, "dirlogin")}); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("directory login = %v, want not a regular file", err)
	}
}

func TestEnvSetKeepsLastValueAndSortsKeys(t *testing.T) {
	e := newEnvSet([]string{"B=1", "A=2", "B=3", "malformed", "=x"}, func(k string) bool { return k != "A" })
	e.set("C", "4")
	got := strings.Join(e.list(), " ")
	if got != "B=3 C=4" {
		t.Fatalf("env = %q, want B=3 C=4", got)
	}
}

// A dummy empty object is still accepted at copy-in (Codex reports the missing login itself);
// only a write-back over the user's file needs members.
func TestValidCodexAuthCopyInVersusWriteBack(t *testing.T) {
	if err := validCodexAuth([]byte("{}"), false); err != nil {
		t.Fatalf("copy-in of {} = %v, want accepted", err)
	}
	if err := validCodexAuth([]byte("{}"), true); err == nil {
		t.Fatal("write-back of {} accepted")
	}
	if err := validCodexAuth(testAuthRefresh, true); err != nil {
		t.Fatalf("write-back of a login = %v", err)
	}
	if err := validCodexAuth([]byte("{\"a\":\"\xff\"}"), false); err == nil {
		t.Fatal("copy-in of invalid UTF-8 accepted")
	}
}
