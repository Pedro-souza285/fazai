package tools

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/sys/windows"
)

// maxCmdExeLine is cmd.exe's documented limit on a command line, in UTF-16 units. It is checked
// against the complete line CreateProcess gets: executable, switches and the quoted text.
const maxCmdExeLine = 8191

// shellName is how run_command's description names the shell.
const shellName = "cmd.exe /d /s /c"

// commandScope is how run_command's description says what a timeout ends.
const commandScope = "it runs in the user's home directory and is killed, with every process it started, after timeout_seconds " +
	"(default 30, at most 300); processes it started in the background do not outlive it."

// trustedCmdExe is the system's own cmd.exe. It comes from GetSystemDirectory, never from
// ComSpec or PATH: the environment must not choose the program that runs an approved line.
func trustedCmdExe() (string, error) {
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return "", fmt.Errorf("find the system directory: %w", err)
	}
	if !filepath.IsAbs(sys) {
		return "", fmt.Errorf("the system directory %q is not an absolute path", sys)
	}
	return filepath.Join(sys, "cmd.exe"), nil
}

// shellArgv runs an approved command line through cmd.exe. /d skips the AutoRun registry hook so
// it cannot change what the approved line does; /s with /c makes cmd.exe take the text between
// the first and the last quote of its command line verbatim (see shellCommandLine).
func shellArgv(cmdline string) ([]string, error) {
	exe, err := trustedCmdExe()
	if err != nil {
		return nil, err
	}
	return []string{exe, "/d", "/s", "/c", cmdline}, nil
}

// shellLine reports whether argv is exactly what shellArgv builds, and returns the trusted
// cmd.exe and the line. argv[0] must be the very string trustedCmdExe returns: no cleaning, no
// other spelling or alias of the same file. Only that shape may start cmd.exe: os/exec quotes
// arguments for CommandLineToArgvW, which cmd.exe does not use, so any other argv for cmd.exe
// could be read as different shell syntax.
func shellLine(argv []string) (exe, line string, ok bool) {
	if len(argv) != 5 || argv[1] != "/d" || argv[2] != "/s" || argv[3] != "/c" {
		return "", "", false
	}
	exe, err := trustedCmdExe()
	if err != nil || argv[0] != exe {
		return "", "", false
	}
	return exe, argv[4], true
}

// shellCommandLine is the raw CreateProcess command line for an approved line: the program, the
// switches, then the line inside one pair of quotes that cmd.exe /s strips again, so quotes,
// carets and the rest of the line reach cmd.exe exactly as approved. The line is checked before
// anything is built from it: cmd.exe would run only its first line, stop at a NUL, or cut a line
// past its length limit, so what ran would differ from what was approved.
func shellCommandLine(exe, line string) (string, error) {
	switch {
	case !utf8.ValidString(line) || strings.ContainsRune(line, 0):
		return "", errors.New("command must be valid text without NUL bytes")
	case strings.ContainsAny(line, "\r\n"):
		return "", errors.New("command must be a single line: cmd.exe runs only the first line")
	}
	raw := windows.EscapeArg(exe) + ` /d /s /c "` + line + `"`
	if n := len(utf16.Encode([]rune(raw))); n > maxCmdExeLine {
		return "", fmt.Errorf("command is too long for cmd.exe: %d characters with the shell's own, at most %d", n, maxCmdExeLine)
	}
	return raw, nil
}

// checkShellLine refuses, before approval, a line shellCommandLine would refuse at run time.
func checkShellLine(line string) error {
	exe, err := trustedCmdExe()
	if err != nil {
		return err
	}
	_, err = shellCommandLine(exe, line)
	return err
}

// fallbackPath is the PATH a command gets when the daemon's environment has none: the system
// directories, as Windows itself returns them. "" when they cannot be found, so the command
// fails to resolve instead of searching a guessed directory.
func fallbackPath() string {
	sys, err := windows.GetSystemDirectory()
	if err != nil || !filepath.IsAbs(sys) {
		return ""
	}
	win, err := windows.GetSystemWindowsDirectory()
	if err != nil || !filepath.IsAbs(win) {
		return sys
	}
	return sys + ";" + win
}

// envKey is the identity of an environment variable name: Windows names are case-insensitive
// ("Path" and "PATH" are one variable), so they are compared upper-cased.
func envKey(k string) string { return strings.ToUpper(k) }

// dedupEnv keeps the last entry of each variable, matched by envKey, in the place of that last
// entry: what os/exec itself would pass, and the value winsys.ResolveAgent reads.
func dedupEnv(env []string) []string {
	seen := make(map[string]bool, len(env))
	out := make([]string, 0, len(env))
	for i := len(env) - 1; i >= 0; i-- {
		k, _, _ := strings.Cut(env[i], "=")
		if key := envKey(k); !seen[key] {
			seen[key] = true
			out = append(out, env[i])
		}
	}
	slices.Reverse(out)
	return out
}

// platformEnvAllow adds what Windows programs need: without SystemRoot many fail to start, and
// the profile folders replace HOME and the XDG directories. Secret-looking names stay refused by
// envSecretish whatever their case. COMSPEC is left out on purpose: cmd.exe uses it to start the
// shell of a pipeline or a nested command, so an inherited value could swap the shell inside an
// approved line; without it cmd.exe falls back to its own system copy.
var platformEnvAllow = []string{
	"PATHEXT", "SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "OS",
	"USERPROFILE", "USERNAME", "USERDOMAIN", "HOMEDRIVE", "HOMEPATH",
	"APPDATA", "LOCALAPPDATA", "PROGRAMDATA", "PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMW6432",
	"COMMONPROGRAMFILES", "COMMONPROGRAMFILES(X86)", "COMMONPROGRAMW6432",
	"PUBLIC", "TEMP", "TMP", "NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE",
}
