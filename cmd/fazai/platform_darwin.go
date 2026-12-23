package main

import (
	"context"
	"errors"
	"os"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop/macos"
	"github.com/nathabonfim59/fazai/internal/health"
	"github.com/nathabonfim59/fazai/internal/macinput"
	"github.com/nathabonfim59/fazai/internal/takeover"
	"github.com/nathabonfim59/fazai/internal/ui/winhud"
)

// errHeadlessMac refuses a real daemon without its interface. AppKit's loop on the main thread
// answers which keys the keyboard layout has, and without the capsule nobody would see what fazai
// does or could stop it there.
var errHeadlessMac = errors.New("fazai needs its interface on macOS; --headless only works together with --demo")

// preparePlatform gives a real daemon the PATH an app opened from the Finder lacks, before
// anything looks for a program.
func preparePlatform(opts daemonOptions) error {
	if opts.Demo {
		return nil
	}
	if opts.Headless {
		return errHeadlessMac
	}
	home, _ := os.UserHomeDir()
	return os.Setenv("PATH", agent.PathWithInstallDirs(os.Getenv("PATH"), home))
}

// checkSession has nothing to add: a locked screen or another user's session comes and goes, so
// the backends check it every time they are used.
func checkSession(daemonOptions, func(string) string) error { return nil }

// platformSettings keeps takeover detection required, whatever the settings file says: input is
// refused without it on macOS, and an opt-out would leave only the tools nobody can interrupt.
func platformSettings(s core.Settings) core.Settings {
	s.NeedTakeover = true
	return s
}

// desktopBackends builds the ScreenCaptureKit screen, the window list, Accessibility and CGEvent
// input. Nothing is opened and no permission is asked for here. Input, window focus and
// Accessibility ask the takeover watcher right before they act and refuse unless it is healthy.
// The other tools rely on the orchestrator, which platformSettings makes just as strict.
func desktopBackends() backends {
	d := macos.NewDesktop(takeover.Ready)
	return backends{Screen: d.Screen, Windows: d.Windows, A11y: d.A11y, Input: macos.NewInput(takeover.Ready)}
}

// desktopProbes only asks macOS what is allowed: it never prompts, captures or acts.
func desktopProbes() []health.Probe {
	return []health.Probe{
		health.DesktopProbe(health.DesktopOptions{Capabilities: macCapabilities}),
		health.A11yProbe(macos.ProbeAccessibility),
	}
}

// macCapabilities adds the permission to post events. A password field that hides the keyboard is
// no setup problem: the takeover watcher reports it while it lasts.
func macCapabilities(ctx context.Context) (input, capture error) {
	input, capture = macos.ProbeCapabilities(ctx)
	if input == nil && !macinput.PostAllowed() {
		input = macinput.ErrAccessibility
	}
	return input, capture
}

// newUI is the capsule, the menu bar item and the settings window.
func newUI(daemonOptions) uiPart {
	return winhud.NewWith(winhud.Options{Permissions: macPermissions(), AgentProblem: macAgentProblem, TakeoverRequired: true})
}

// macAgentProblem keeps the settings window from offering OpenCode, which fazai refuses here.
func macAgentProblem(k core.AgentKind) string {
	if err := agent.OpenCodeUnsupported(); k == core.AgentOpenCode && err != nil {
		return err.Error()
	}
	return ""
}

// macPermissions are the three fazai needs, as System Settings names them. The settings window
// calls Request only for the user's own click.
func macPermissions() []winhud.Permission {
	ask := func(request func()) func() error {
		return func() error { request(); return nil }
	}
	return []winhud.Permission{
		{Title: "Screen & System Audio Recording", Why: "Lets fazai see the screen. It records no audio. After you allow it, quit fazai and open it again.",
			Granted: func() bool { return macos.CheckPermissions().ScreenRecording }, Request: ask(macos.RequestScreenRecording)},
		{Title: "Accessibility", Why: "Lets fazai click, type and read buttons and fields.",
			Granted: func() bool { return macos.CheckPermissions().Accessibility }, Request: ask(macos.RequestAccessibility)},
		{Title: "Input Monitoring", Why: "Lets fazai notice when you use the mouse or keyboard, so it can pause. It never records what you type.",
			Granted: func() bool { return macos.CheckPermissions().InputMonitoring }, Request: ask(macos.RequestInputMonitoring)},
	}
}
