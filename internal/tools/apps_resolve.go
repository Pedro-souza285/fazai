package tools

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// Windows launch_app targets. This file is pure string logic so it is tested on every platform;
// apps_windows.go supplies the registry, file system and ShellExecute behind programLocator.

// winProgramRe is a program's base name without ".exe" ("notepad", "msedge", "code"): it starts
// with an alphanumeric so it can never read as a flag ("-x", "/x"), and has no path separator,
// drive colon, quote, "%", "!" or shell metacharacter.
var winProgramRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)

// winStoreIDRe is a packaged app's AppUserModelID, PackageFamilyName!ApplicationId, e.g.
// "Microsoft.WindowsCalculator_8wekyb3d8bbwe!App": a package name of 3 to 50 letters, digits,
// "." and "-"; the 13-character publisher ID in its own base32 alphabet; an application ID of
// dot-separated identifiers. Only this shape is opened through shell:AppsFolder.
var winStoreIDRe = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9.-]{2,49})_([0-9a-hjkmnp-tv-z]{13})!([A-Za-z][A-Za-z0-9]*(?:\.[A-Za-z][A-Za-z0-9]*)*)$`)

const maxWinAppIDLen = 64 // the manifest's limit on an ApplicationId

// winScriptExt are extensions the shell runs or opens through an association. A name ending in
// one ("x.bat") would only ever resolve to "x.bat.exe", but it says the caller meant a script or
// shortcut, which launch_app never runs: it is refused rather than reinterpreted.
var winScriptExt = map[string]bool{
	"bat": true, "cmd": true, "com": true, "cpl": true, "hta": true, "inf": true, "js": true, "jse": true,
	"lnk": true, "msc": true, "msi": true, "msp": true, "pif": true, "ps1": true, "reg": true, "scr": true,
	"url": true, "vbe": true, "vbs": true, "wsf": true, "wsh": true, "appref-ms": true,
}

// winApp is a validated launch_app target: a program name to resolve, or a Store app ID.
type winApp struct {
	name  string // program base name without ".exe", or the AppUserModelID
	store bool
}

// shellTarget is the file handed to ShellExecute for a Store app.
func (a winApp) shellTarget() string { return `shell:AppsFolder\` + a.name }

// parseWinApp validates launch_app's argument on Windows. Anything with a path, a drive, a flag
// shape, an association-relevant extension other than ".exe", a shell: or URL prefix, or an
// environment reference is refused before anything is looked up.
func parseWinApp(s string) (winApp, error) {
	t := strings.TrimSpace(s)
	if strings.Contains(t, "!") {
		m := winStoreIDRe.FindStringSubmatch(t)
		if m == nil || len(m[3]) > maxWinAppIDLen {
			return winApp{}, fmt.Errorf("tools: launch_app: %q is not a Store app ID (PackageFamilyName!AppId, e.g. \"Microsoft.WindowsCalculator_8wekyb3d8bbwe!App\")", s)
		}
		return winApp{name: t, store: true}, nil
	}
	name := t
	if len(name) > 4 && strings.EqualFold(name[len(name)-4:], ".exe") {
		name = name[:len(name)-4]
	}
	_, ext, dotted := cutLast(name, ".")
	// CheckWindowsName refuses what the alphabet lets through but Win32 would rewrite or read as a
	// device: a trailing dot ("a." opens "a") and DOS device names ("nul", "com1.x").
	bad := !winProgramRe.MatchString(name) ||
		winsys.CheckWindowsName(name) != nil ||
		(dotted && winScriptExt[strings.ToLower(ext)])
	if bad {
		return winApp{}, fmt.Errorf("tools: launch_app: %q is not a program name (letters, digits, \".\", \"_\", \"+\" and \"-\", e.g. \"notepad\" or \"msedge\") or a Store app ID", s)
	}
	return winApp{name: name}, nil
}

// programLocator is where Windows finds a program by name, in the order it is consulted.
type programLocator interface {
	// appPaths returns the default values of the App Paths entries for exe ("notepad.exe"), per
	// user first, environment references already expanded. Missing entries are left out.
	appPaths(exe string) []string
	// systemDirs returns the System32 and Windows directories.
	systemDirs() []string
	// pathDirs returns the PATH entries of fazai's environment, unfiltered.
	pathDirs() []string
	// regularFile reports whether path names an existing regular file.
	regularFile(path string) bool
}

var errLaunchNotFound = errors.New("not found")

// resolveLaunchProgram finds the absolute .exe that launch_app runs for a program name. Only trusted
// places are searched: App Paths, the Windows directories and the absolute local entries of PATH.
// The current directory, relative and network (UNC) entries never are, so a file dropped in a
// working directory or share cannot stand in for the program the user meant.
func resolveLaunchProgram(name string, loc programLocator) (string, error) {
	exe := name + ".exe"
	for _, v := range loc.appPaths(exe) {
		p, ok := appPathValue(v)
		if ok && loc.regularFile(p) {
			return p, nil
		}
	}
	dirs := append(append([]string(nil), loc.systemDirs()...), loc.pathDirs()...)
	for _, d := range dirs {
		// A PATH entry may be quoted; whatever it is, the joined path must pass winLocalAbs. It is
		// not trimmed: "C:\Tools " is refused there, not read as "C:\Tools".
		if len(d) >= 2 && d[0] == '"' && d[len(d)-1] == '"' {
			d = d[1 : len(d)-1]
		}
		// "C:" alone is drive-relative (the current directory on C:), not the root "C:\".
		if len(d) == 2 && d[1] == ':' {
			continue
		}
		p := strings.TrimRight(d, `\/`) + `\` + exe
		if winLocalAbs(p) && loc.regularFile(p) {
			return p, nil
		}
	}
	return "", fmt.Errorf("tools: launch_app: no program named %q in App Paths, the Windows folder or PATH: %w", exe, errLaunchNotFound)
}

// appPathValue checks an App Paths default value: an absolute local path to a .exe, optionally
// quoted, with nothing after it (no arguments) and no unexpanded environment reference.
func appPathValue(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		v = v[1 : len(v)-1]
	}
	if !winLocalAbs(v) || strings.ContainsAny(v, `"%`) || len(v) < 5 || !strings.EqualFold(v[len(v)-4:], ".exe") {
		return "", false
	}
	return v, true
}

// winLocalAbs reports a fully qualified local path, "C:\..." or "C:/...", that names exactly one
// file: no device or UNC prefix ("\\server", "\\?\", "\\.\"), and every element a plain name by
// winsys.CheckWindowsName (valid UTF-8; no quote, control, wildcard or stream colon; no empty, "."
// or ".." element; no trailing dot or space Win32 would strip; no DOS device name).
func winLocalAbs(p string) bool {
	if len(p) < 4 || p[1] != ':' || (p[2] != '\\' && p[2] != '/') {
		return false
	}
	if c := p[0] | 0x20; c < 'a' || c > 'z' {
		return false
	}
	for _, el := range strings.Split(strings.ReplaceAll(p[3:], "/", `\`), `\`) {
		if winsys.CheckWindowsName(el) != nil {
			return false
		}
	}
	return true
}

// cutLast splits s around the last sep.
func cutLast(s, sep string) (before, after string, found bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return s, "", false
}
