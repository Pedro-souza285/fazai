package main

import (
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/health"
)

// The accessibility check's texts from internal/health on macOS and the exact lines doctor prints
// for them, title column included.
const (
	a11ySkippedText = "Accessibility isn't checked in this build"
	a11yMissingText = "Accessibility isn't available"
	a11ySkippedLine = "  skip  Accessibility      Accessibility isn't checked in this build\n"
	a11yMissingLine = "  warn  Accessibility      Accessibility isn't available\n"
)

// Until macOS has a desktop backend and a takeover watcher, only the demo without a UI may start.
func TestOnlyTheHeadlessDemoStarts(t *testing.T) {
	for _, tt := range []struct {
		opts daemonOptions
		ok   bool
	}{
		{daemonOptions{Demo: true, Headless: true}, true},
		{daemonOptions{Demo: true}, false},
		{daemonOptions{Headless: true}, false},
		{daemonOptions{}, false},
	} {
		if err := preparePlatform(tt.opts); (err == nil) != tt.ok {
			t.Errorf("preparePlatform(%+v) = %v, want ok %v", tt.opts, err, tt.ok)
		}
	}
}

// doctor must not look healthy on a platform that can't see or control the screen.
func TestDoctorReportsMissingBackends(t *testing.T) {
	rep := (&health.Checker{Probes: desktopProbes()}).Run(t.Context())
	for _, c := range []health.Check{health.Input, health.Capture} {
		r, ok := rep.Result(c)
		if !ok || !r.Required || r.Status != health.Failed || !strings.Contains(r.Summary, "macOS") {
			t.Errorf("%v = %+v (found %v), want a required failure that names macOS", c, r, ok)
		}
	}
}
