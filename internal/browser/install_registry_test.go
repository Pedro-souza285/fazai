package browser

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

const (
	testKeyChrome   = `Software\Google\Chrome\NativeMessagingHosts\` + HostName
	testKeyChromium = `Software\Chromium\NativeMessagingHosts\` + HostName
	testKeyEdge     = `Software\Microsoft\Edge\NativeMessagingHosts\` + HostName
	testManifest    = `C:\Users\u\AppData\Local\fazai\browser\` + HostName + ".json"
	testExe         = `C:\Program Files (x86)\fazai\fazai.exe`
)

// fakeRegistry stands in for HKCU: no test writes the real registry.
type fakeRegistry struct {
	values  map[string]fakeValue
	sets    []string
	failSet map[string]error
	// readAs, when set, makes Default report this value type instead of what was stored.
	readAs   map[string]uint32
	failRead map[string]error
}

type fakeValue struct {
	value string
	typ   uint32
}

func newFakeRegistry() *fakeRegistry {
	return &fakeRegistry{values: map[string]fakeValue{}, failSet: map[string]error{}, readAs: map[string]uint32{}, failRead: map[string]error{}}
}

func (r *fakeRegistry) SetDefault(key, value string) error {
	r.sets = append(r.sets, key)
	if err := r.failSet[key]; err != nil {
		return err
	}
	r.values[key] = fakeValue{value, regSZ}
	return nil
}

func (r *fakeRegistry) Default(key string) (string, uint32, error) {
	if err := r.failRead[key]; err != nil {
		return "", 0, err
	}
	v, ok := r.values[key]
	if !ok {
		return "", 0, errors.New("the system cannot find the file specified")
	}
	if typ, ok := r.readAs[key]; ok {
		return v.value, typ, nil
	}
	return v.value, v.typ, nil
}

// fakeManifests records manifest writes in memory.
type fakeManifests struct {
	root  string
	data  []byte
	calls int
	err   error
}

func (m *fakeManifests) write(root string, data []byte) (string, error) {
	m.calls++
	if m.err != nil {
		return "", m.err
	}
	m.root, m.data = root, data
	return testManifest, nil
}

func TestSelectRegistryKeys(t *testing.T) {
	for _, tc := range []struct {
		browser string
		want    []string
	}{
		{"chrome", []string{testKeyChrome}},
		{"chromium", []string{testKeyChromium}},
		{"edge", []string{testKeyEdge}},
		{"brave", []string{testKeyChromium}},
		{"helium", []string{testKeyChromium}},
		{"all", []string{testKeyChrome, testKeyChromium, testKeyEdge}},
	} {
		got, err := selectRegistryKeys(tc.browser)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("selectRegistryKeys(%q) = %q, %v; want %q", tc.browser, got, err, tc.want)
		}
	}
	for _, name := range []string{"", "Chrome", "chrome ", "firefox", "msedge", "ALL"} {
		if _, err := selectRegistryKeys(name); err == nil || !strings.Contains(err.Error(), "chrome, chromium, edge, brave, helium, all") {
			t.Errorf("selectRegistryKeys(%q) error = %v", name, err)
		}
	}
	if got := registryBrowserNames(); !slices.Equal(got, []string{"chrome", "chromium", "edge", "brave", "helium"}) {
		t.Errorf("registryBrowserNames() = %q", got)
	}
}

func TestCheckHostExecutableText(t *testing.T) {
	for _, path := range []string{testExe, `C:\fazai\FAZAI.EXE`, `D:\tools\fazai's\fazai.exe`} {
		if err := checkHostExecutableText(path); err != nil {
			t.Errorf("checkHostExecutableText(%q) = %v", path, err)
		}
	}
	bad := map[string]string{
		"":                           "empty",
		`C:\fa` + "\n" + `zai.exe`:   "control characters",
		`C:\fa` + "\x00" + `zai.exe`: "control characters",
		`C:\fazai\fazai`:             "not a .exe",
		`C:\fazai\fazai.cmd`:         "not a .exe",
		`C:\fazai\fazai.exe.bat`:     "not a .exe",
	}
	for _, c := range cmdSpecial {
		bad[`C:\fa`+string(c)+`zai\fazai.exe`] = "cmd.exe"
	}
	bad[`C:\%USERPROFILE%\fazai.exe`] = "cmd.exe"
	bad[`C:\!x!\fazai.exe`] = "cmd.exe"
	for path, want := range bad {
		if err := checkHostExecutableText(path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("checkHostExecutableText(%q) = %v, want an error containing %q", path, err, want)
		}
	}
}

func TestInstallRegisteredRoundTrip(t *testing.T) {
	reg := newFakeRegistry()
	m := &fakeManifests{}
	keys := []string{testKeyChrome, testKeyChromium, testKeyEdge}

	got, err := installRegistered(`C:\root`, testExe, keys, m.write, reg)
	if err != nil {
		t.Fatalf("installRegistered: %v", err)
	}
	want := []string{testManifest, `HKCU\` + testKeyChrome, `HKCU\` + testKeyChromium, `HKCU\` + testKeyEdge}
	if !slices.Equal(got, want) {
		t.Fatalf("installed = %q, want %q", got, want)
	}
	if m.root != `C:\root` {
		t.Errorf("manifest root = %q", m.root)
	}
	var manifest installHostManifest
	if err := json.Unmarshal(m.data, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if manifest.Name != HostName || manifest.Path != testExe || manifest.Type != "stdio" ||
		!slices.Equal(manifest.AllowedOrigins, []string{"chrome-extension://" + ExtensionID + "/"}) {
		t.Errorf("manifest = %+v", manifest)
	}
	for _, key := range keys {
		if v := reg.values[key]; v.value != testManifest || v.typ != regSZ {
			t.Errorf("%s = %+v, want the manifest path as REG_SZ", key, v)
		}
	}
	if len(reg.values) != len(keys) {
		t.Errorf("registry has %d values, want %d", len(reg.values), len(keys))
	}

	// A repeat install converges: same manifest bytes, same values, nothing added.
	first := string(m.data)
	again, err := installRegistered(`C:\root`, testExe, keys, m.write, reg)
	if err != nil || !slices.Equal(again, want) {
		t.Fatalf("repeat install = %q, %v", again, err)
	}
	if string(m.data) != first || len(reg.values) != len(keys) {
		t.Errorf("repeat install changed the manifest or added values: %d values", len(reg.values))
	}
}

func TestInstallRegisteredPartialFailure(t *testing.T) {
	denied := errors.New("access is denied")
	reg := newFakeRegistry()
	reg.failSet[testKeyChromium] = denied
	m := &fakeManifests{}

	got, err := installRegistered(`C:\root`, testExe, []string{testKeyChrome, testKeyChromium, testKeyEdge}, m.write, reg)
	if !errors.Is(err, denied) || !strings.Contains(err.Error(), `HKCU\`+testKeyChromium) {
		t.Fatalf("err = %v, want the denied Chromium key", err)
	}
	if want := []string{testManifest, `HKCU\` + testKeyChrome}; !slices.Equal(got, want) {
		t.Errorf("reported = %q, want %q", got, want)
	}
	if !slices.Equal(reg.sets, []string{testKeyChrome, testKeyChromium}) {
		t.Errorf("registry writes = %q: the install went on after a failure", reg.sets)
	}
}

// A key that was set but does not read back as written is named as unverified, whether the
// read fails or returns something else, and is not reported as installed.
func TestInstallRegisteredReadBackUnverified(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*fakeRegistry)
		want  string
	}{
		{"read error", func(r *fakeRegistry) { r.failRead[testKeyChromium] = errors.New("access is denied") }, "read back: access is denied"},
		{"wrong type", func(r *fakeRegistry) { r.readAs[testKeyChromium] = 2 }, "type 2"}, // REG_EXPAND_SZ
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := newFakeRegistry()
			tc.setup(reg)
			m := &fakeManifests{}
			got, err := installRegistered(`C:\root`, testExe, []string{testKeyChrome, testKeyChromium, testKeyEdge}, m.write, reg)
			if err == nil || !strings.Contains(err.Error(), `HKCU\`+testKeyChromium+" was set but is unverified") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want HKCU\\%s named as unverified with %q", err, testKeyChromium, tc.want)
			}
			if want := []string{testManifest, `HKCU\` + testKeyChrome}; !slices.Equal(got, want) {
				t.Errorf("reported = %q, want %q", got, want)
			}
			if !slices.Equal(reg.sets, []string{testKeyChrome, testKeyChromium}) {
				t.Errorf("registry writes = %q: the install went on after an unverified key", reg.sets)
			}
		})
	}
}

// Windows paths are judged as given, element by element, before anything could clean them.
func TestCheckRawWindowsPath(t *testing.T) {
	for _, path := range []string{`C:\fazai.exe`, `c:\Program Files (x86)\fazai\fazai.exe`, `D:\a b\RUNNER~1\x`} {
		if err := checkRawWindowsPath(path); err != nil {
			t.Errorf("checkRawWindowsPath(%q) = %v", path, err)
		}
	}
	for _, path := range []string{
		"",
		`C:`,
		`C:\`,                       // drive root
		`C:fazai.exe`,               // drive-relative
		`1:\fazai.exe`,              // not a drive letter
		`fazai.exe`,                 // relative
		`\fazai.exe`,                // rooted, no drive
		`\\server\share\fazai.exe`,  // UNC
		`\\?\C:\fazai.exe`,          // device prefix
		`\\.\C:\fazai.exe`,          // device prefix
		`C:/fazai/fazai.exe`,        // forward slashes
		`C:\fazai/fazai.exe`,        // a forward slash midway
		`C:\fazai\\fazai.exe`,       // doubled separator
		`C:\fazai\`,                 // trailing separator
		`C:\fazai\.\fazai.exe`,      // dot
		`C:\fazai\..\fazai.exe`,     // dotdot
		`C:\..\fazai.exe`,           // dotdot at the root
		`C:\NUL\..\fazai.exe`,       // device then dotdot
		`C:\con\fazai.exe`,          // device element
		`C:\fazai\D:\fazai.exe`,     // drive-root override midway
		`C:\fazai\fazai.exe:stream`, // stream
		`C:\fazai\fa*zai.exe`,       // wildcard
		`C:\fazai.\fazai.exe`,       // trailing dot
		`C:\fazai \fazai.exe`,       // trailing space
	} {
		if err := checkRawWindowsPath(path); err == nil {
			t.Errorf("checkRawWindowsPath(%q) accepted it", path)
		}
	}
}

func TestInstallRegisteredManifestFailureWritesNoKey(t *testing.T) {
	reg := newFakeRegistry()
	m := &fakeManifests{err: errors.New("manifest directory is open to other accounts")}

	got, err := installRegistered(`C:\root`, testExe, []string{testKeyChrome}, m.write, reg)
	if err == nil || got != nil {
		t.Fatalf("installRegistered = %q, %v; want nothing reported and an error", got, err)
	}
	if len(reg.sets) != 0 {
		t.Errorf("registry written after the manifest failed: %q", reg.sets)
	}
}
