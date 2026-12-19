package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/health"
	"github.com/nathabonfim59/fazai/internal/takeover"
)

func fixedProbe(rs ...health.Result) health.Probe {
	var checks []health.Check
	for _, r := range rs {
		checks = append(checks, r.Check)
	}
	return health.Probe{Checks: checks, Run: func(context.Context) []health.Result { return rs }}
}

func TestDoctorAllWorkingExitsClean(t *testing.T) {
	ck := &health.Checker{Probes: []health.Probe{
		fixedProbe(health.Result{Check: health.Claude, Required: true, Status: health.OK, Summary: "Logged in with a Claude subscription"}),
		fixedProbe(health.Result{Check: health.A11y, Status: health.Skipped, Summary: "Accessibility bus isn't checked in this build"}),
	}}
	var out bytes.Buffer
	if err := doctor(context.Background(), &out, ck); err != nil {
		t.Fatalf("err %v\n%s", err, out.String())
	}
	want := "fazai doctor\n\n" +
		"  ok    Claude Code        Logged in with a Claude subscription\n" +
		"  skip  Accessibility bus  Accessibility bus isn't checked in this build\n" +
		"\nEverything fazai needs is working.\n"
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestDoctorRequiredFailureIsAnError(t *testing.T) {
	ck := &health.Checker{Probes: []health.Probe{
		fixedProbe(health.Result{Check: health.Hex, Required: true, Status: health.Failed, Summary: "Hex isn't running", Fix: "Start Hex, then check again.", Detail: "not found"}),
		fixedProbe(health.Result{Check: health.Claude, Required: true, Status: health.Failed, Summary: "Claude Code isn't logged in", Fix: "Run claude auth login and choose your Claude subscription."}),
		fixedProbe(health.Result{Check: health.A11y, Status: health.Failed, Summary: "The accessibility bus isn't available", Fix: "Optional."}),
	}}
	var out bytes.Buffer
	err := doctor(context.Background(), &out, ck)
	if err == nil || err.Error() != "2 setup problems to fix" {
		t.Fatalf("err %v", err)
	}
	got := out.String()
	for _, want := range []string{
		"  fail  Claude Code        Claude Code isn't logged in\n",
		"                           Run claude auth login and choose your Claude subscription.\n",
		"  fail  Hex                Hex isn't running\n",
		"                           Start Hex, then check again.\n",
		"                           (not found)\n",
		"  warn  Accessibility bus  The accessibility bus isn't available\n",
		"\n2 problems to fix.\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "Claude Code ") > strings.Index(got, "  fail  Hex") {
		t.Errorf("checks are not in the canonical order:\n%s", got)
	}
	if strings.Contains(got, "!") {
		t.Errorf("no exclamation marks:\n%s", got)
	}
}

func TestDoctorOptionalFailureAloneIsNotAnError(t *testing.T) {
	ck := &health.Checker{Probes: []health.Probe{
		fixedProbe(health.Result{Check: health.A11y, Status: health.Failed, Summary: "The accessibility bus isn't available"}),
	}}
	var out bytes.Buffer
	if err := doctor(context.Background(), &out, ck); err != nil {
		t.Fatalf("err %v", err)
	}
	if !strings.Contains(out.String(), "Everything fazai needs is working.") {
		t.Fatalf("%s", out.String())
	}
}

func TestDoctorSingularProblem(t *testing.T) {
	ck := &health.Checker{Probes: []health.Probe{
		fixedProbe(health.Result{Check: health.Capture, Required: true, Status: health.Failed, Summary: "no screencopy"}),
	}}
	var out bytes.Buffer
	err := doctor(context.Background(), &out, ck)
	if err == nil || err.Error() != "1 setup problem to fix" || !strings.Contains(out.String(), "\n1 problem to fix.\n") {
		t.Fatalf("err %v\n%s", err, out.String())
	}
}

func TestDoctorInterruptedReportsNoVerdict(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ck := &health.Checker{Probes: []health.Probe{{Checks: []health.Check{health.Hex}, Run: func(ctx context.Context) []health.Result {
		cancel()
		<-ctx.Done()
		return []health.Result{{Check: health.Hex, Required: true, Status: health.Failed, Summary: "stopped"}}
	}}}}
	var out bytes.Buffer
	err := doctor(ctx, &out, ck)
	if err == nil || !strings.Contains(err.Error(), "canceled") || out.Len() != 0 {
		t.Fatalf("err %v out %q", err, out.String())
	}
}

func TestDoctorRejectsArguments(t *testing.T) {
	if err := runDoctor([]string{"extra"}); err == nil || !strings.Contains(err.Error(), "unexpected argument") {
		t.Fatalf("err %v", err)
	}
	if err := runDoctor([]string{"--nope"}); err == nil {
		t.Fatal("unknown flag accepted")
	}
}

type failingWatcher struct{}

func (failingWatcher) Run(_ context.Context, _ func(takeover.Event), report func(takeover.Health)) error {
	report(takeover.Health{Fault: "takeover: no readable keyboard and pointing device"})
	return takeover.ErrNoDevices
}

// With takeover switched off in Settings a watcher failure warns; by default it fails the run.
func TestDoctorTakeoverRequirementFollowsSettings(t *testing.T) {
	only := func(s core.Settings) *health.Checker {
		ck := doctorChecker(s, failingWatcher{})
		var probes []health.Probe
		for _, p := range ck.Probes {
			if len(p.Checks) == 1 && p.Checks[0] == health.Takeover {
				probes = append(probes, p)
			}
		}
		return &health.Checker{Probes: probes}
	}
	required := core.DefaultSettings()
	optional := core.DefaultSettings()
	optional.NeedTakeover = false

	var out bytes.Buffer
	if err := doctor(context.Background(), &out, only(required)); err == nil || !strings.Contains(out.String(), "  fail  Takeover detection") {
		t.Fatalf("required: err %v\n%s", err, out.String())
	}
	out.Reset()
	if err := doctor(context.Background(), &out, only(optional)); err != nil || !strings.Contains(out.String(), "  warn  Takeover detection") {
		t.Fatalf("opt-out: err %v\n%s", err, out.String())
	}
}

func TestDoctorMalformedSettingsIsAContextualError(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	if err := os.MkdirAll(filepath.Join(cfg, "fazai"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "fazai", "settings.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runDoctor(nil)
	if err == nil || !strings.Contains(err.Error(), "doctor: settings:") || !strings.Contains(err.Error(), "settings.json") {
		t.Fatalf("err %v", err)
	}
}

func TestDoctorProductionProbesCoverEveryCheck(t *testing.T) {
	covered := map[health.Check]bool{}
	for _, p := range doctorChecker(core.DefaultSettings(), failingWatcher{}).Probes {
		for _, c := range p.Checks {
			covered[c] = true
		}
	}
	for _, c := range []health.Check{health.Claude, health.Hex, health.Takeover, health.Input, health.Capture, health.A11y} {
		if !covered[c] {
			t.Errorf("doctor doesn't run the %s check", c)
		}
	}
}
