package tools

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestShellArgvUsesTheSystemCmdExe(t *testing.T) {
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ComSpec", `C:\evil\cmd.exe`)
	line := `echo "a&b"`
	argv, err := shellArgv(line)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(sys, "cmd.exe"), "/d", "/s", "/c", line}
	if strings.Join(argv, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv %q, want %q", argv, want)
	}
	if exe, got, ok := shellLine(argv); !ok || exe != want[0] || got != line {
		t.Fatalf("shellLine(%q) = %q, %q, %v", argv, exe, got, ok)
	}
}

// Only the exact argv shellArgv builds is a shell line: another spelling of the same cmd.exe,
// other switches or extra arguments are not, so they never get a raw command line.
func TestShellLineRequiresTheExactShape(t *testing.T) {
	exe, err := trustedCmdExe()
	if err != nil {
		t.Fatal(err)
	}
	dir, base := filepath.Split(exe)
	for _, argv := range [][]string{
		{"cmd.exe", "/d", "/s", "/c", "x"},
		{"cmd", "/d", "/s", "/c", "x"},
		{strings.ToUpper(exe), "/d", "/s", "/c", "x"},
		{dir + `.\` + base, "/d", "/s", "/c", "x"},
		{dir + `..\System32\` + base, "/d", "/s", "/c", "x"},
		{strings.TrimSuffix(exe, ".exe"), "/d", "/s", "/c", "x"},
		{`C:\evil\cmd.exe`, "/d", "/s", "/c", "x"},
		{exe, "/D", "/s", "/c", "x"},
		{exe, "/d", "/c", "x"},
		{exe, "/s", "/d", "/c", "x"},
		{exe, "/d", "/s", "/c", "x", "y"},
		{exe, "/d", "/s", "/k", "x"},
		{exe},
	} {
		if _, _, ok := shellLine(argv); ok {
			t.Fatalf("shellLine(%q) accepted", argv)
		}
	}
}

// The raw line keeps every character of the approved one: cmd.exe /s strips only the outer
// quotes that shellCommandLine adds.
func TestShellCommandLineIsVerbatim(t *testing.T) {
	exe := `C:\Windows\system32\cmd.exe`
	for _, line := range []string{
		`echo hi`,
		`echo "a&b" ^& c | findstr a > out.txt 2>&1`,
		`"C:\Program Files\x.exe" "a b" c\"d %PATH% !x! (y)`,
		`echo ünï ☃`,
		`"`,
		`echo \\server\share\`,
	} {
		got, err := shellCommandLine(exe, line)
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if want := exe + ` /d /s /c "` + line + `"`; got != want {
			t.Fatalf("raw line %q, want %q", got, want)
		}
	}
	got, err := shellCommandLine(`C:\Program Files\cmd.exe`, "x")
	if err != nil || got != `"C:\Program Files\cmd.exe" /d /s /c "x"` {
		t.Fatalf("raw line %q, %v", got, err)
	}
}

// What cmd.exe would not run as approved is refused before any raw line exists: a second line,
// a NUL, invalid text, and a line past the limit counted with the executable and switches.
func TestShellCommandLineRefusesWhatCmdExeWouldChange(t *testing.T) {
	exe, err := trustedCmdExe()
	if err != nil {
		t.Fatal(err)
	}
	max := testMaxLine(t)
	for _, line := range []string{
		"echo a\necho b", "echo a\r\necho b", "echo a\rb", "a\x00b", "a\xffb",
		strings.Repeat("a", max+1),
		strings.Repeat("é", max+1),
		strings.Repeat("a", max-1) + "😀", // one rune, two UTF-16 units
	} {
		if raw, err := shellCommandLine(exe, line); err == nil {
			t.Fatalf("%.40q accepted as %.60q", line, raw)
		}
		if err := checkShellLine(line); err == nil {
			t.Fatalf("checkShellLine(%.40q) accepted", line)
		}
	}
	for _, line := range []string{strings.Repeat("a", max), strings.Repeat("é", max), strings.Repeat("a", max-2) + "😀"} {
		if _, err := shellCommandLine(exe, line); err != nil {
			t.Fatalf("a line of %d units refused: %v", max, err)
		}
	}
}

func TestRunCommandRefusesLinesCmdExeWouldChange(t *testing.T) {
	c := newConvDeps(t)
	for _, a := range []string{
		`{"command":"echo a\necho b"}`,
		`{"command":"echo a\r\nb"}`,
		jsonArgs(t, map[string]any{"command": strings.Repeat("a", testMaxLine(t)+1)}),
	} {
		c.prepareErr(t, "run_command", a)
	}
}

// An inherited COMSPEC, in any case, never reaches a command: cmd.exe would use it for the shell
// of pipelines and nested commands. The top-level shell does not depend on it either.
func TestSanitizeEnvDropsComSpec(t *testing.T) {
	before, err := shellArgv("echo x")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("ComSpec", `C:\evil\cmd.exe`)
	got := sanitizeEnv([]string{`ComSpec=C:\evil\cmd.exe`, `comspec=C:\evil\x.exe`, `COMSPEC=C:\evil\y.exe`, `cOmSpEc=C:\evil\z.exe`, `Path=C:\p`})
	if strings.Join(got, ",") != `Path=C:\p` {
		t.Fatalf("env %q", got)
	}
	after, err := shellArgv("echo x")
	if err != nil || strings.Join(after, "\x00") != strings.Join(before, "\x00") {
		t.Fatalf("shell argv %q (%v), want %q", after, err, before)
	}
}

// Windows names are case-insensitive: "Path", "PATH" and "path" are one variable, which keeps
// its last value in the place of that last entry.
func TestSanitizeEnvWindowsFoldsCaseAndKeepsTheLastValue(t *testing.T) {
	got := sanitizeEnv([]string{
		`Path=C:\a`, `SystemRoot=C:\Windows`, `PATH=C:\b`, `USERPROFILE=C:\Users\u`,
		`path=C:\c`, `systemroot=C:\W2`, `github_token=x`, `Github_Token=y`, `TEMP=C:\t`,
	})
	want := `USERPROFILE=C:\Users\u,path=C:\c,systemroot=C:\W2,TEMP=C:\t`
	if strings.Join(got, ",") != want {
		t.Fatalf("env\n got %q\nwant %q", strings.Join(got, ","), want)
	}
	// A lower-case path is the PATH: no fallback is added next to it.
	if got := sanitizeEnv([]string{`path=C:\x`}); len(got) != 1 {
		t.Fatalf("env %q", got)
	}
}

func TestFallbackPathIsTheSystemDirectories(t *testing.T) {
	p := fallbackPath()
	parts := filepath.SplitList(p)
	if len(parts) == 0 {
		t.Fatalf("fallback PATH %q", p)
	}
	for _, d := range parts {
		if !filepath.IsAbs(d) {
			t.Fatalf("fallback PATH %q has a relative entry", p)
		}
	}
	sys, err := windows.GetSystemDirectory()
	if err != nil || parts[0] != sys {
		t.Fatalf("fallback PATH %q, system dir %q (%v)", p, sys, err)
	}
}

// cmd.exe resolved from an argv is never started: only an approved shell line runs it.
func TestResolveProgramRefusesCmdExeArgv(t *testing.T) {
	exe, err := trustedCmdExe()
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"Path=" + filepath.Dir(exe)}
	for _, argv := range [][]string{
		{"cmd", "/c", "echo x"},
		{"cmd.exe", "/d", "/s", "/c", "echo x"},
		{strings.ToUpper(exe), "/d", "/s", "/c", "echo x"},
		{exe, "/c", "echo x & calc"},
	} {
		if _, _, _, err := resolveProgram(argv, env); !errors.Is(err, errShellProgram) {
			t.Fatalf("resolveProgram(%q) = %v, want errShellProgram", argv, err)
		}
	}
	path, args, raw, err := resolveProgram([]string{exe, "/d", "/s", "/c", "echo x"}, nil)
	if err != nil || path != exe || raw != windows.EscapeArg(exe)+` /d /s /c "echo x"` || len(args) != 5 {
		t.Fatalf("shell line: %q %q %q %v", path, args, raw, err)
	}
	if _, _, _, err := resolveProgram([]string{exe, "/d", "/s", "/c", "a\nb"}, nil); err == nil {
		t.Fatal("a multi-line shell argv was accepted")
	}
}
