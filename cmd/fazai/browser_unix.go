//go:build !windows

package main

// Linux starts the host through the per-user wrapper as `fazai browser-host <origin> …`, so a
// bare origin is never a launch, and the arguments after the origin are left as they always were.

const browserInstallNote = ""

// platformDaemonUsage is the daemon part of the usage text, which names the UI and input of
// each platform.
const platformDaemonUsage = `  daemon            run fazai (default)
    --demo          scripted demo turn, no Hex/Claude/compositor input
    --headless      no GTK UI (events logged to stderr)
`

// platformCommandsUsage is the part of the usage text that differs by platform: doctor's checks
// and the browser commands.
const platformCommandsUsage = `  doctor            check Hex, the selected agent, niri, input group, protocols
` + browserCommandsUsage

const browserCommandsUsage = `  browser install [--browser chrome|chromium|helium|brave|all]
                    let the fazai browser extension reach fazai (writes native host files)
  browser-host      native messaging host (the browser starts it)
`

func isBrowserHostLaunch([]string) bool { return false }

func checkHostArgs([]string) error { return nil }
