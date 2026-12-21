package browser

// The Windows install is a manifest file plus one HKCU registry key per browser family whose
// default value names that file. This file holds the parts that do not call Windows, so the
// flow, the key table and the path rules run under the Linux tests too; install_windows.go
// supplies the real registry and private-file writers.

import (
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// Registry key paths below HKEY_CURRENT_USER that browsers read for a native messaging host.
// Evidence, checked 2026-12-21:
//   - Chromium src chrome/browser/extensions/api/messaging/launch_context_win.cc: Google-branded
//     builds read only SOFTWARE\Google\Chrome\NativeMessagingHosts; CHROMIUM_BRANDING builds read
//     SOFTWARE\Chromium\NativeMessagingHosts first and fall back to the Chrome key. HKCU is read
//     before HKLM, and the manifest path in the default value must be absolute. build/BUILD.gn sets
//     CHROMIUM_BRANDING exactly when is_chrome_branded is false, its default in
//     build/config/chrome_build.gni.
//   - Microsoft Edge native messaging docs: SOFTWARE\Microsoft\Edge\NativeMessagingHosts, then the
//     Chromium and Chrome keys as fallbacks.
//   - Brave: brave-core is not is_chrome_branded (rewrite/chrome/browser/ui/webui/help/BUILD.gn.yaml)
//     and neither patches nor overrides extensions/api/messaging (patches/, chromium_src/), so it
//     reads the Chromium key.
//   - Helium: neither imputnet/helium flags.gn, helium-windows flags.windows.gn nor
//     ungoogled-chromium flags.gn sets is_chrome_branded, and Helium's only native messaging patch
//     changes launch_context_posix.cc, so on Windows it reads the Chromium key.
//
// Brave and Helium are aliases for the Chromium key from that source reading; no real install
// of either has been checked.
const (
	regKeyChrome   = `Software\Google\Chrome\NativeMessagingHosts`
	regKeyChromium = `Software\Chromium\NativeMessagingHosts`
	regKeyEdge     = `Software\Microsoft\Edge\NativeMessagingHosts`
)

// registryBrowsers maps each Windows --browser name to the key written for it. "all" writes
// every distinct key once, in the order it first appears here.
var registryBrowsers = []struct {
	name string
	key  string
}{
	{"chrome", regKeyChrome},
	{"chromium", regKeyChromium},
	{"edge", regKeyEdge},
	{"brave", regKeyChromium},
	{"helium", regKeyChromium},
}

// regSZ is REG_SZ: a manifest path stored as REG_EXPAND_SZ or anything else is not what was
// written, and browsers read the default value as a plain string.
const regSZ = 1

// registryWriter is the slice of HKEY_CURRENT_USER the Windows install touches. Paths are
// relative to HKCU.
type registryWriter interface {
	// SetDefault creates key when it is missing and sets its default value to the REG_SZ value.
	SetDefault(key, value string) error
	// Default reads key's default value and its registry value type.
	Default(key string) (value string, valueType uint32, err error)
}

// manifestWriter atomically writes the manifest below the trusted root and returns its absolute
// path.
type manifestWriter func(root string, data []byte) (string, error)

func registryBrowserNames() []string {
	names := make([]string, 0, len(registryBrowsers))
	for _, b := range registryBrowsers {
		names = append(names, b.name)
	}
	return names
}

// selectRegistryKeys returns the host keys (parent key plus HostName) for browser, each once,
// in table order.
func selectRegistryKeys(browser string) ([]string, error) {
	var keys []string
	seen := map[string]bool{}
	for _, b := range registryBrowsers {
		if (browser == "all" || browser == b.name) && !seen[b.key] {
			seen[b.key] = true
			keys = append(keys, b.key+`\`+HostName)
		}
	}
	if keys == nil {
		return nil, fmt.Errorf("browser install: browser %q is not one of %s, all", browser, strings.Join(registryBrowserNames(), ", "))
	}
	return keys, nil
}

// cmdSpecial holds the characters cmd.exe treats specially. Chromium starts a .exe host
// directly, but with that feature off it runs %COMSPEC% /d /s /c "<command line>": % and !
// expand variables even inside quotes and a quote ends the quoted path. The others are inert
// inside the quotes, and are refused all the same so no reading of the line depends on that.
// Parentheses stay allowed: "Program Files (x86)" has them and they are inert when quoted.
const cmdSpecial = `%!"^&|<>`

// checkHostExecutableText applies the rules that need no file system to a fazai.exe path the
// manifest may name. It runs on the path as given and again on the resolved one.
func checkHostExecutableText(path string) error {
	if path == "" {
		return errors.New("browser install: executable path is empty")
	}
	for _, r := range path {
		if unicode.IsControl(r) {
			return fmt.Errorf("browser install: executable path %q contains control characters", path)
		}
	}
	if strings.ContainsAny(path, cmdSpecial) {
		return fmt.Errorf("browser install: executable path %q contains one of %s, which the browser's cmd.exe fallback would interpret", path, cmdSpecial)
	}
	if !strings.HasSuffix(strings.ToLower(path), ".exe") {
		return fmt.Errorf("browser install: executable %q is not a .exe file", path)
	}
	return nil
}

// checkRawWindowsPath judges a Windows path exactly as given, before filepath.Clean could fold
// anything away. It must be X:\ followed by plain elements separated by single backslashes:
// no UNC share or \\?\ and \\.\ device prefix, no drive-relative X:name, no forward slash, no
// empty element (a doubled or trailing separator), no . or .., and every element must pass
// winsys.CheckWindowsName, which refuses colons (a second drive or a stream), wildcards,
// trailing dots or spaces and DOS device names, so C:\NUL\..\x cannot reach a device either.
func checkRawWindowsPath(path string) error {
	if len(path) < 3 || !isASCIIDriveLetter(path[0]) || path[1] != ':' || path[2] != '\\' {
		return fmt.Errorf("%q is not an absolute path on a local drive (X:\\…)", path)
	}
	if strings.ContainsRune(path, '/') {
		return fmt.Errorf("%q contains a forward slash", path)
	}
	rest := path[3:]
	if rest == "" {
		return fmt.Errorf("%q is a drive root", path)
	}
	for _, name := range strings.Split(rest, `\`) {
		switch name {
		case "":
			return fmt.Errorf("%q has an empty element (a doubled or trailing separator)", path)
		case ".", "..":
			return fmt.Errorf("%q has a %s element", path, name)
		}
		if err := winsys.CheckWindowsName(name); err != nil {
			return fmt.Errorf("%q: %w", path, err)
		}
	}
	return nil
}

func isASCIIDriveLetter(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// installRegistered writes the manifest naming exe, then points each key's default value at it
// and reads the value back. It returns the manifest path followed by each verified key as
// HKCU\…, stopping at the first failure with what succeeded so far. A repeat install rewrites
// the same bytes and values.
func installRegistered(root, exe string, keys []string, write manifestWriter, reg registryWriter) ([]string, error) {
	manifest, err := installManifest(exe)
	if err != nil {
		return nil, err
	}
	path, err := write(root, manifest)
	if err != nil {
		return nil, err
	}
	installed := []string{path}
	for _, key := range keys {
		if err := reg.SetDefault(key, path); err != nil {
			return installed, fmt.Errorf(`browser install: set HKCU\%s: %w`, key, err)
		}
		// The key was written: from here a failure leaves it in place but unverified, and the
		// error says so rather than reporting it as installed.
		got, typ, err := reg.Default(key)
		if err != nil {
			return installed, fmt.Errorf(`browser install: HKCU\%s was set but is unverified: read back: %w`, key, err)
		}
		if typ != regSZ || got != path {
			return installed, fmt.Errorf(`browser install: HKCU\%s was set but is unverified: it reads back as %q (type %d), not the manifest path %q`, key, got, typ, path)
		}
		installed = append(installed, `HKCU\`+key)
	}
	return installed, nil
}
