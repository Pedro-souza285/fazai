package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/nathabonfim59/fazai/internal/browser"
)

// On Windows the manifest names fazai.exe itself, so the browser starts
// `fazai.exe chrome-extension://<id>/ [--parent-window=<HWND>]` with no subcommand. Only that
// exact shape reaches the host: the origin must be the fazai extension's, and the one flag
// Chromium documents for Windows hosts may follow it once.

const browserInstallNote = `
  chrome    HKCU\Software\Google\Chrome\NativeMessagingHosts
  chromium  HKCU\Software\Chromium\NativeMessagingHosts
  edge      HKCU\Software\Microsoft\Edge\NativeMessagingHosts
  brave and helium write the chromium key, which their builds read according to their
  source. Neither has been checked on a real install. The manifest is written to
  %LOCALAPPDATA%\fazai\browser.`

// platformDaemonUsage is the daemon part of the usage text, which names the UI and input of
// each platform.
const platformDaemonUsage = `  daemon            run fazai (default)
    --demo          scripted demo turn, no Hex/Claude/desktop input
    --headless      no HUD (events logged to stderr)
`

// platformCommandsUsage is the part of the usage text that differs by platform: doctor's checks
// and the browser commands.
const platformCommandsUsage = `  doctor            check Hex, the selected agent, input, screen capture, UI Automation
` + browserCommandsUsage

const browserCommandsUsage = `  browser install [--browser chrome|chromium|edge|brave|helium|all]
                    let the fazai browser extension reach fazai (writes a manifest and
                    HKCU registry keys, brave and helium share the chromium key)
  browser-host      native messaging host (the browser starts fazai.exe directly)
`

const (
	extensionOriginPrefix = "chrome-extension://"
	parentWindowFlag      = "--parent-window="
	// maxParentWindowDigits bounds the decimal HWND: a handle value fits in 64 bits, which is
	// at most 20 decimal digits.
	maxParentWindowDigits = 20
)

// isBrowserHostLaunch reports a launch by the browser: the first argument is an extension
// origin rather than a subcommand. Which origin is judged later, by checkHostArgs.
func isBrowserHostLaunch(args []string) bool {
	return len(args) > 0 && strings.HasPrefix(args[0], extensionOriginPrefix)
}

// checkHostArgs accepts exactly the fazai extension origin, optionally followed by one
// --parent-window=<decimal> whose value fits in 64 bits. Anything else is refused before the
// host reads stdin, writes stdout or dials the daemon.
func checkHostArgs(args []string) error {
	if len(args) == 0 {
		return errors.New("browser-host needs the extension origin as its first argument")
	}
	if want := extensionOriginPrefix + browser.ExtensionID + "/"; args[0] != want {
		return fmt.Errorf("browser-host: unexpected extension origin %q", args[0])
	}
	seenParent := false
	for _, arg := range args[1:] {
		value, ok := strings.CutPrefix(arg, parentWindowFlag)
		if !ok {
			return fmt.Errorf("browser-host: unexpected argument %q", arg)
		}
		if seenParent {
			return errors.New("browser-host: --parent-window given more than once")
		}
		seenParent = true
		if !validParentWindow(value) {
			return fmt.Errorf("browser-host: --parent-window must be a decimal window handle, not %q", value)
		}
	}
	return nil
}

func validParentWindow(value string) bool {
	if value == "" || len(value) > maxParentWindowDigits {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	_, err := strconv.ParseUint(value, 10, 64)
	return err == nil
}
