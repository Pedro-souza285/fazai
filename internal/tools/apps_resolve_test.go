package tools

import (
	"errors"
	"strings"
	"testing"
)

func TestParseWinAppPrograms(t *testing.T) {
	for in, want := range map[string]string{
		"notepad":                        "notepad",
		"  notepad.exe  ":                "notepad",
		"NOTEPAD.EXE":                    "NOTEPAD",
		"msedge":                         "msedge",
		"code":                           "code",
		"7zFM":                           "7zFM",
		"gimp-2.10":                      "gimp-2.10",
		"a+b_c":                          "a+b_c",
		"x.exe.exe":                      "x.exe",
		strings.Repeat("a", 64) + ".exe": strings.Repeat("a", 64),
	} {
		app, err := parseWinApp(in)
		if err != nil || app.store || app.name != want {
			t.Errorf("%q: %+v %v, want program %q", in, app, err, want)
		}
	}
}

func TestParseWinAppStoreIDs(t *testing.T) {
	for _, id := range []string{
		"Microsoft.WindowsCalculator_8wekyb3d8bbwe!App",
		"Microsoft.WindowsTerminal_8wekyb3d8bbwe!App",
		"Microsoft.MicrosoftEdge.Stable_8wekyb3d8bbwe!MSEDGE",
		"  Microsoft.Paint_8wekyb3d8bbwe!App.Sub2  ",
	} {
		app, err := parseWinApp(id)
		if err != nil || !app.store || app.name != strings.TrimSpace(id) {
			t.Errorf("%q: %+v %v", id, app, err)
		}
		if got := app.shellTarget(); got != `shell:AppsFolder\`+strings.TrimSpace(id) {
			t.Errorf("%q: target %q", id, got)
		}
	}
}

func TestParseWinAppRejects(t *testing.T) {
	for _, in := range []string{
		"", "   ", ".exe", "-evil", "--help", "/c", "/?", "a b", "a;b", "a&b", "a&&b", "a|b", "a>b", "a<b",
		"a^b", "%COMSPEC%", "$(id)", "`id`", `x"y`, "x'y", "a,b", "a=b", "a(b)",
		// paths, drives, shares, streams, devices
		`C:\Windows\notepad.exe`, "C:notepad", `..\x`, "./x", "../x", `a\b`, "a/b", `\\server\share\x.exe`,
		`\\?\C:\x.exe`, "notepad:stream", "nul", "NUL.exe", "con", "aux.txt", "com1", "LPT9.exe", "conin$",
		// associations, URLs, shell namespaces, other executable kinds
		"x.bat", "x.cmd", "x.ps1", "x.lnk", "x.vbs", "x.msc", "x.url", "notepad.", "notepad..", "notepad. ",
		"shell:AppsFolder", "shell:startup", "ms-settings:", "https://example.com", "file:///c:/x.exe",
		// Unicode look-alikes, controls and length
		"nоtepad" /* Cyrillic o */, "notepad\u200b", "ünï", "fire\nfox", "fire\x00fox", "note\tpad",
		strings.Repeat("a", 65),
		// malformed Store IDs
		"!", "!App", "notepad!", "Microsoft.WindowsCalculator!App", "Microsoft.WindowsCalculator_8wekyb3d8bbwe!",
		"Microsoft.WindowsCalculator_8WEKYB3D8BBWE!App", "Microsoft.WindowsCalculator_8wekyb3d8bbwi!App",
		"Microsoft.WindowsCalculator_8wekyb3d8bbw!App", "Microsoft.WindowsCalculator_8wekyb3d8bbwe!App!x",
		"Microsoft.WindowsCalculator_8wekyb3d8bbwe!1App", "Microsoft.WindowsCalculator_8wekyb3d8bbwe!App.",
		"Microsoft.WindowsCalculator_8wekyb3d8bbwe!App..x", `Microsoft.WindowsCalculator_8wekyb3d8bbwe!App\x`,
		"-x.y_8wekyb3d8bbwe!App", "ab_8wekyb3d8bbwe!App", `shell:AppsFolder\Microsoft.WindowsCalculator_8wekyb3d8bbwe!App`,
		"Microsoft.WindowsCalculator_8wekyb3d8bbwe!" + strings.Repeat("A", 65),
		strings.Repeat("a", 51) + "_8wekyb3d8bbwe!App",
	} {
		if app, err := parseWinApp(in); err == nil {
			t.Errorf("%q accepted as %+v", in, app)
		}
	}
	// Boundaries that are fine.
	for _, in := range []string{
		"Microsoft.WindowsCalculator_8wekyb3d8bbwe!" + strings.Repeat("A", 64),
		strings.Repeat("a", 50) + "_8wekyb3d8bbwe!App",
		"abc_8wekyb3d8bbwe!App",
		"com10", "lpt", "console", "cmd", "url", "bat", // script extensions only count after a dot
	} {
		if _, err := parseWinApp(in); err != nil {
			t.Errorf("%q: %v", in, err)
		}
	}
}

// fakeLocator is programLocator over maps: nothing touches the registry or disk.
type fakeLocator struct {
	apps    map[string][]string
	sys     []string
	path    []string
	files   map[string]bool
	queried []string
}

func (f *fakeLocator) appPaths(exe string) []string { return f.apps[exe] }
func (f *fakeLocator) systemDirs() []string         { return f.sys }
func (f *fakeLocator) pathDirs() []string           { return f.path }
func (f *fakeLocator) regularFile(p string) bool {
	f.queried = append(f.queried, p)
	return f.files[p]
}

func TestResolveLaunchProgramOrder(t *testing.T) {
	loc := &fakeLocator{
		apps: map[string][]string{"msedge.exe": {`"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe"`}},
		sys:  []string{`C:\Windows\system32`, `C:\Windows`},
		path: []string{`C:\Windows\system32`, `C:\Users\u\AppData\Local\Programs\Microsoft VS Code\bin\`},
		files: map[string]bool{
			`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`:     true,
			`C:\Windows\system32\msedge.exe`:                                   true, // App Paths wins
			`C:\Windows\system32\notepad.exe`:                                  true,
			`C:\Windows\notepad.exe`:                                           true,
			`C:\Users\u\AppData\Local\Programs\Microsoft VS Code\bin\code.exe`: true,
		},
	}
	for name, want := range map[string]string{
		"msedge":  `C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		"notepad": `C:\Windows\system32\notepad.exe`,
		"code":    `C:\Users\u\AppData\Local\Programs\Microsoft VS Code\bin\code.exe`,
	} {
		got, err := resolveLaunchProgram(name, loc)
		if err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", name, got, err, want)
		}
	}
}

// Only trusted absolute local places are looked at: the current directory, relative, network and
// device PATH entries, and App Paths values with arguments or odd shapes are skipped unasked.
func TestResolveLaunchProgramSkipsUntrustedPlaces(t *testing.T) {
	loc := &fakeLocator{
		apps: map[string][]string{"evil.exe": {
			`evil.exe`, `.\evil.exe`, `\\attacker\share\evil.exe`, `"C:\Tools\evil.exe" --flag`,
			`C:\Tools\evil.exe --flag`, `C:\Tools\evil.cmd`, `%TEMP%\evil.exe`, `C:\Tools\..\evil.exe`,
			`C:\Tools.\evil.exe`, `C:\Tools \evil.exe`, `C:\Tools\evil.exe.`, `C:\Tools\\evil.exe`,
			`C:\NUL\evil.exe`, "C:\\Tools\\ev\til.exe", `C:\Tools\evil.exe:ads`, `\\?\C:\Tools\evil.exe`,
		}},
		path: []string{
			"", ".", `.\bin`, "bin", `..\x`, `\\attacker\share`, `\\?\C:\Tools`, `\\.\C:\Tools`, `C:Tools`,
			`/tools`, `C:\Tools\.`, `C:\Tools\..\x`, `C:\Tools.`, `C:\Tools `, `C:\a\\b`, "C:\\Tools\x01",
			`C:\Tools"`, `C:\Tools*`, `%USERPROFILE%\bin`,
		},
	}
	// Every candidate "exists": only the shape decides.
	_, err := resolveLaunchProgram("evil", &existing{loc})
	if !errors.Is(err, errLaunchNotFound) {
		t.Fatalf("got %v", err)
	}
	for _, q := range loc.queried {
		t.Errorf("stat of untrusted candidate %q", q)
	}
}

// existing answers every regularFile query true while recording it.
type existing struct{ *fakeLocator }

func (e *existing) regularFile(p string) bool {
	e.queried = append(e.queried, p)
	return true
}

func TestResolveLaunchProgramAcceptsQuotedAndSlashPaths(t *testing.T) {
	loc := &fakeLocator{
		apps:  map[string][]string{"tool.exe": {` "D:/Apps/Tool/tool.exe" `}},
		path:  []string{`"E:\Quoted Dir"`, `e:\lower\`},
		files: map[string]bool{`D:/Apps/Tool/tool.exe`: true, `E:\Quoted Dir\x.exe`: true, `e:\lower\y.exe`: true},
	}
	for name, want := range map[string]string{
		"tool": `D:/Apps/Tool/tool.exe`,
		"x":    `E:\Quoted Dir\x.exe`,
		"y":    `e:\lower\y.exe`,
	} {
		if got, err := resolveLaunchProgram(name, loc); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", name, got, err, want)
		}
	}
}

func TestResolveLaunchProgramMissing(t *testing.T) {
	loc := &fakeLocator{
		apps:  map[string][]string{"gone.exe": {`C:\Apps\gone.exe`}},
		sys:   []string{`C:\Windows\system32`},
		path:  []string{`C:\bin`},
		files: map[string]bool{`C:\Apps\gone.exe.bak`: true},
	}
	_, err := resolveLaunchProgram("gone", loc)
	if !errors.Is(err, errLaunchNotFound) || !strings.Contains(err.Error(), `"gone.exe"`) {
		t.Fatalf("got %v", err)
	}
	want := []string{`C:\Apps\gone.exe`, `C:\Windows\system32\gone.exe`, `C:\bin\gone.exe`}
	if strings.Join(loc.queried, "|") != strings.Join(want, "|") {
		t.Fatalf("queried %q, want %q", loc.queried, want)
	}
}

func TestWinLocalAbs(t *testing.T) {
	for _, p := range []string{`C:\x.exe`, `c:/x.exe`, `Z:\Program Files (x86)\A b\x.exe`, `C:\Users\Ünï\app.exe`, `C:\a~1\x.exe`} {
		if !winLocalAbs(p) {
			t.Errorf("%q refused", p)
		}
	}
	for _, p := range []string{
		"", `C:`, `C:\`, `C:x.exe`, `1:\x.exe`, `\x.exe`, `/x.exe`, `\\srv\s\x.exe`, `\\?\C:\x.exe`, `\\.\C:\x.exe`,
		`C:\a\..\x.exe`, `C:\.\x.exe`, `C:\a.\x.exe`, `C:\a \x.exe`, `C:\x.exe.`, `C:\x.exe `, `C:\a\\x.exe`,
		`C:\a\`, `C:\a/`, `C:\x.exe:s`, `C:\x"y.exe`, `C:\x*.exe`, `C:\x?.exe`, `C:\x<.exe`, `C:\x|.exe`,
		"C:\\x\x00.exe", "C:\\x\n.exe", "C:\\x\x7f.exe", `C:\con\x.exe`, `C:\x\nul.txt`, `C:\COM1\x.exe`,
		`C:\COM¹\x.exe`, `C:\x\LPT³.exe`, `C:\CON .exe`, `C:\x\nul .txt`, "C:\\x\xff.exe", "C:\\\xc3\\x.exe",
	} {
		if winLocalAbs(p) {
			t.Errorf("%q accepted", p)
		}
	}
}

// "C:" alone is drive-relative (the current directory on C:), not the root: it must never be
// searched, while "C:\" is the root and may be.
func TestResolveLaunchProgramDriveRelativePath(t *testing.T) {
	for _, d := range []string{"C:", "c:", "D:"} {
		loc := &existing{&fakeLocator{path: []string{d}}}
		if p, err := resolveLaunchProgram("evil", loc); !errors.Is(err, errLaunchNotFound) {
			t.Errorf("PATH %q resolved to %q (%v)", d, p, err)
		}
		if len(loc.queried) != 0 {
			t.Errorf("PATH %q: stat of %q", d, loc.queried)
		}
	}
	loc := &fakeLocator{path: []string{`C:\`, "D:/"}, files: map[string]bool{`D:\tool.exe`: true}}
	if p, err := resolveLaunchProgram("tool", loc); err != nil || p != `D:\tool.exe` {
		t.Fatalf("root PATH entries: %q %v", p, err)
	}
}
