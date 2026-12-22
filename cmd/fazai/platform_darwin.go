package main

import (
	"context"
	"errors"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/health"
)

// errNoMacDesktop keeps a real daemon from starting: nothing here can see or control the screen,
// or notice the user taking over.
var errNoMacDesktop = errors.New("fazai can't control the desktop on macOS yet; only `fazai --demo --headless` runs")

// preparePlatform refuses everything but the scripted demo without a UI.
func preparePlatform(opts daemonOptions) error {
	if opts.Demo && opts.Headless {
		return nil
	}
	return errNoMacDesktop
}

// checkSession has nothing to add: preparePlatform already refused a real daemon.
func checkSession(daemonOptions, func(string) string) error { return nil }

// desktopBackends is never used: preparePlatform refuses to start a real daemon.
func desktopBackends() backends { return backends{} }

// desktopProbes says plainly that input and capture are missing, so doctor can't look healthy.
func desktopProbes() []health.Probe {
	return []health.Probe{{Checks: []health.Check{health.Input, health.Capture}, Run: func(context.Context) []health.Result {
		return []health.Result{
			{Check: health.Input, Required: true, Status: health.Failed, Summary: "Virtual input isn't supported on macOS yet"},
			{Check: health.Capture, Required: true, Status: health.Failed, Summary: "Screen capture isn't supported on macOS yet"},
		}
	}}, health.A11yProbe(nil)}
}

// newUI is never shown: preparePlatform only lets the headless demo start.
func newUI(daemonOptions) uiPart { return noUI{} }

type noUI struct{}

func (noUI) Overlay() core.Overlay                      { return core.NopOverlay{} }
func (noUI) Show(string)                                {}
func (noUI) Run(context.Context, core.Controller) error { return errNoMacDesktop }
