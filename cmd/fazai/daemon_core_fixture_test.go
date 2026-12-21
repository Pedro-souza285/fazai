package main

// Fake helper executables for the process tests. A helper is this test binary run in one of
// TestMain's helper modes (fake claude, the fazai mcp child). On POSIX it is a /bin/sh wrapper
// that sets the mode in the environment and execs the binary, so the wrapper's PID is the
// helper's (daemon_core_fixture_unix_test.go). Windows starts no scripts as agents, and the agent
// drops FAZAI_* variables from the child's environment, so there a helper is the test binary
// itself under the helper's name, and a sidecar file in the same private directory says which mode
// each name runs and with which settings (daemon_core_fixture_windows_test.go).

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fixtureSidecar is the file next to Windows helper executables that selects their modes.
const fixtureSidecar = "fazai-test-fixture.json"

// fixtureModes are the TestMain modes a sidecar may select. The Linux live harnesses select
// theirs from init through the environment, never through a sidecar.
var fixtureModes = []string{"claude", "mcp"}

// fakeHelperNames are the names helpers are written under (fakeHelperPath adds ".exe" on
// Windows). A binary called one of them is a helper or nothing: it never runs the test suite.
var fakeHelperNames = []string{"claude", "fazai"}

// fixtureEnvOrder lists, in wrapper order, the only variables a fixture may set: a helper takes
// nothing else from a file, so a sidecar can never point it at another program or account.
var fixtureEnvOrder = []string{"FAZAI_FAKE_SCENARIO", "FAZAI_FAKE_PIDS", "FAZAI_FAKE_SIGNALS"}

// fakeHelper is one helper executable: where it is and the TestMain mode it runs.
type fakeHelper struct {
	path, mode string
}

// helperFixture is the sidecar's content: the mode each executable name in the directory runs,
// and the variables every helper there gets.
type helperFixture struct {
	Modes map[string]string `json:"modes"`
	Env   map[string]string `json:"env"`
}

// check refuses what a helper must never act on: an unknown mode, a name given twice in any case
// (Windows resolves names without case) and a variable other than the fake helper ones.
func (fx helperFixture) check() error {
	if len(fx.Modes) == 0 {
		return errors.New("fixture names no helpers")
	}
	seen := map[string]string{}
	for name, mode := range fx.Modes {
		if name == "" || name != filepath.Base(name) {
			return fmt.Errorf("fixture helper name %q is not a plain file name", name)
		}
		if !slices.Contains(fixtureModes, mode) {
			return fmt.Errorf("fixture gives %s the unknown mode %q", name, mode)
		}
		folded := strings.ToLower(name)
		if other, dup := seen[folded]; dup {
			return fmt.Errorf("fixture names %s and %s, the same file on Windows", other, name)
		}
		seen[folded] = name
	}
	for k := range fx.Env {
		if !slices.Contains(fixtureEnvOrder, k) {
			return fmt.Errorf("fixture sets %s, which is not a fake helper variable", k)
		}
	}
	return nil
}

// newHelperFixture describes helpers that all live in one directory.
func newHelperFixture(env map[string]string, helpers []fakeHelper) (dir string, fx helperFixture, err error) {
	fx = helperFixture{Modes: map[string]string{}, Env: env}
	for _, h := range helpers {
		d, name := filepath.Split(h.path)
		d = filepath.Clean(d)
		switch {
		case !filepath.IsAbs(h.path):
			return "", helperFixture{}, fmt.Errorf("helper %q is not an absolute path", h.path)
		case dir != "" && d != dir:
			return "", helperFixture{}, fmt.Errorf("helpers %s and %s are in different directories", h.path, dir)
		}
		if _, dup := fx.Modes[name]; dup {
			return "", helperFixture{}, fmt.Errorf("helper name %s is used twice", name)
		}
		dir = d
		fx.Modes[name] = h.mode
	}
	if err := fx.check(); err != nil {
		return "", helperFixture{}, err
	}
	return dir, fx, nil
}

// isFakeHelperName reports whether base (a file name) is one helpers are written under.
func isFakeHelperName(base string) bool {
	stem := base
	if ext := filepath.Ext(base); strings.EqualFold(ext, ".exe") {
		stem = strings.TrimSuffix(base, ext)
	}
	for _, n := range fakeHelperNames {
		if strings.EqualFold(stem, n) {
			return true
		}
	}
	return false
}

// fixtureModeFor returns the helper mode and variables for the executable at exe from the sidecar
// next to it. ok is false when there is no sidecar or it names no mode for exe: the binary then
// runs as itself (the test binary, or a mode selected by the environment). A binary under a
// helper's name without its mode is an error, so a stray copy never runs the whole suite again.
func fixtureModeFor(exe string) (mode string, env map[string]string, ok bool, err error) {
	base := filepath.Base(exe)
	fx, found, err := readHelperFixture(filepath.Dir(exe))
	if err != nil {
		return "", nil, false, err
	}
	if found {
		for name, m := range fx.Modes {
			if strings.EqualFold(name, base) {
				return m, fx.Env, true, nil
			}
		}
	}
	if isFakeHelperName(base) {
		return "", nil, false, fmt.Errorf("%s is a fake helper's name but no fixture gives it a mode", exe)
	}
	return "", nil, false, nil
}

func readHelperFixture(dir string) (helperFixture, bool, error) {
	b, err := os.ReadFile(filepath.Join(dir, fixtureSidecar))
	if errors.Is(err, fs.ErrNotExist) {
		return helperFixture{}, false, nil
	}
	if err != nil {
		return helperFixture{}, false, fmt.Errorf("read helper fixture: %w", err)
	}
	var fx helperFixture
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&fx); err != nil {
		return helperFixture{}, false, fmt.Errorf("decode helper fixture: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return helperFixture{}, false, errors.New("decode helper fixture: data after the fixture object")
	}
	if err := fx.check(); err != nil {
		return helperFixture{}, false, err
	}
	return fx, true, nil
}

func writeHelperFixture(t *testing.T, dir string, fx helperFixture) {
	t.Helper()
	b, err := json.Marshal(fx)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, fixtureSidecar), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The sidecar selects a mode only for the names it lists, only with fake helper variables, and
// a directory without one leaves the binary as the test binary.
func TestFixtureModeFor(t *testing.T) {
	dir := t.TempDir()
	claude := filepath.Join(dir, "claude.exe")
	env := map[string]string{"FAZAI_FAKE_SCENARIO": "wrongcap", "FAZAI_FAKE_PIDS": filepath.Join(dir, "pids")}

	if _, _, ok, err := fixtureModeFor(filepath.Join(dir, "fazai.test.exe")); ok || err != nil {
		t.Fatalf("no sidecar: ok %v, err %v; want the test binary itself", ok, err)
	}
	// Under a helper's name but without a fixture, the binary refuses rather than run the suite.
	for _, name := range []string{"claude.exe", "FAZAI.EXE", "claude", "fazai"} {
		if _, _, ok, err := fixtureModeFor(filepath.Join(dir, name)); ok || err == nil {
			t.Errorf("%s without a sidecar: ok %v, err %v; want an error", name, ok, err)
		}
	}

	d, fx, err := newHelperFixture(env, []fakeHelper{{claude, "claude"}, {filepath.Join(dir, "fazai.exe"), "mcp"}})
	if err != nil || d != filepath.Clean(dir) {
		t.Fatalf("fixture dir %q, err %v", d, err)
	}
	writeHelperFixture(t, d, fx)
	for _, tc := range []struct{ exe, mode string }{
		{claude, "claude"},
		{filepath.Join(dir, "CLAUDE.EXE"), "claude"},
		{filepath.Join(dir, "fazai.exe"), "mcp"},
	} {
		mode, got, ok, err := fixtureModeFor(tc.exe)
		if !ok || err != nil || mode != tc.mode || got["FAZAI_FAKE_SCENARIO"] != "wrongcap" || len(got) != len(env) {
			t.Errorf("%s: mode %q env %v ok %v err %v, want %s", tc.exe, mode, got, ok, err, tc.mode)
		}
	}
	if mode, _, ok, err := fixtureModeFor(filepath.Join(dir, "fazai.test.exe")); ok || err != nil || mode != "" {
		t.Errorf("an unlisted name ran mode %q (ok %v, err %v)", mode, ok, err)
	}

	// Anything a helper must not act on is refused, for every name in the directory.
	for name, body := range map[string]string{
		"foreign variable": `{"modes":{"claude.exe":"claude"},"env":{"PATH":"C:\\evil"}}`,
		"unknown field":    `{"modes":{"claude.exe":"claude"},"run":"calc"}`,
		"unknown mode":     `{"modes":{"claude.exe":"live-target"}}`,
		"empty mode":       `{"modes":{"claude.exe":""}}`,
		"case duplicate":   `{"modes":{"claude.exe":"claude","Claude.exe":"mcp"}}`,
		"path as name":     `{"modes":{"../claude.exe":"claude"}}`,
		"no helpers":       `{"modes":{}}`,
		"trailing object":  `{"modes":{"claude.exe":"claude"}} {"modes":{"claude.exe":"mcp"}}`,
		"trailing junk":    `{"modes":{"claude.exe":"claude"}} x`,
		"malformed":        `{"modes":`,
	} {
		if err := os.WriteFile(filepath.Join(dir, fixtureSidecar), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, exe := range []string{claude, filepath.Join(dir, "fazai.test.exe")} {
			if mode, _, ok, err := fixtureModeFor(exe); err == nil || ok || mode != "" {
				t.Errorf("%s, %s: mode %q ok %v err %v, want an error", name, filepath.Base(exe), mode, ok, err)
			}
		}
	}
}

func TestNewHelperFixtureRefusesMixedOrBadHelpers(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	for name, tc := range map[string]struct {
		env     map[string]string
		helpers []fakeHelper
	}{
		"none":            {nil, nil},
		"relative":        {nil, []fakeHelper{{"claude.exe", "claude"}}},
		"no mode":         {nil, []fakeHelper{{filepath.Join(a, "claude.exe"), ""}}},
		"unknown mode":    {nil, []fakeHelper{{filepath.Join(a, "claude.exe"), "live-target"}}},
		"two directories": {nil, []fakeHelper{{filepath.Join(a, "claude.exe"), "claude"}, {filepath.Join(b, "fazai.exe"), "mcp"}}},
		"same name":       {nil, []fakeHelper{{filepath.Join(a, "claude.exe"), "claude"}, {filepath.Join(a, "claude.exe"), "mcp"}}},
		"case duplicate":  {nil, []fakeHelper{{filepath.Join(a, "claude.exe"), "claude"}, {filepath.Join(a, "Claude.exe"), "mcp"}}},
		"foreign env":     {map[string]string{"FAZAI_TEST_HELPER": "claude"}, []fakeHelper{{filepath.Join(a, "claude.exe"), "claude"}}},
	} {
		if _, _, err := newHelperFixture(tc.env, tc.helpers); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
