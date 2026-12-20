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

func TestDoctorShowsSelectedAgentLabel(t *testing.T) {
	cases := []struct{ label, summary string }{
		{"Codex CLI", "Logged in using ChatGPT (codex 0.177.4)"},
		{"OpenCode", "Logged in to OpenCode (2.5.0)"},
	}
	for _, c := range cases {
		ck := &health.Checker{Probes: []health.Probe{
			fixedProbe(health.Result{Check: health.Claude, Label: c.label, Required: true, Status: health.OK, Summary: c.summary}),
		}}
		var out bytes.Buffer
		if err := doctor(context.Background(), &out, ck); err != nil {
			t.Fatalf("%s: err %v\n%s", c.label, err, out.String())
		}
		got := out.String()
		if !strings.Contains(got, "  ok    "+c.label) || !strings.Contains(got, c.summary) {
			t.Fatalf("%s: output lacks selected-agent label/summary:\n%s", c.label, got)
		}
		if strings.Contains(got, "Claude Code") {
			t.Fatalf("%s: output still says Claude Code:\n%s", c.label, got)
		}
	}
	ck := &health.Checker{Probes: []health.Probe{
		fixedProbe(health.Result{Check: health.Claude, Label: "Codex CLI", Required: true, Status: health.Failed,
			Summary: "Codex CLI isn't installed", Fix: "Install Codex CLI, then log in with codex login.", Detail: "not found"}),
	}}
	var out bytes.Buffer
	if err := doctor(context.Background(), &out, ck); err == nil {
		t.Fatal("failed selected agent must fail doctor")
	}
	got := out.String()
	for _, want := range []string{"  fail  Codex CLI", "Codex CLI isn't installed", "Install Codex CLI", "(not found)"} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
}

func TestDoctorCheckerUsesSelectedAgentProbe(t *testing.T) {
	cases := []struct {
		name   string
		agent  core.AgentKind
		script string
		label  string
		want   string
	}{
		{
			name: "codex", agent: core.AgentCodex, label: "Codex CLI",
			script: "if [ \"$1\" = \"--version\" ]; then echo \"codex-cli 0.177.4\"; else echo \"Logged in using ChatGPT\" >&2; fi",
			want:   "Logged in using ChatGPT (codex 0.177.4)",
		},
		{
			name: "opencode", agent: core.AgentOpenCode, label: "OpenCode",
			script: "if [ \"$1\" = \"--version\" ]; then echo \"2.5.0\"; else printf '%s\\n' '[{\"id\":\"openai\",\"name\":\"OpenAI\",\"connections\":[{\"type\":\"credential\",\"id\":\"x\",\"label\":\"y\",\"method\":\"key\"}]}]'; fi",
			want:   "Logged in to OpenCode (2.5.0)",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bin := t.TempDir()
			p := filepath.Join(bin, string(c.agent))
			if err := os.WriteFile(p, []byte("#!/bin/sh\n"+c.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			home := t.TempDir()
			t.Setenv("HOME", home)
			codexHome := filepath.Join(home, ".codex")
			dataHome := filepath.Join(home, ".local", "share")
			openCodeDB := filepath.Join(dataHome, "opencode", "opencode.db")
			t.Setenv("CODEX_HOME", codexHome)
			t.Setenv("XDG_DATA_HOME", dataHome)
			t.Setenv("OPENCODE_DB", openCodeDB)
			// The probes fail closed unless the user's file login/database is present; give the
			// fake CLIs real placeholder state in the pinned fixture paths.
			if c.agent == core.AgentCodex {
				if err := os.MkdirAll(codexHome, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte(`{}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.agent == core.AgentOpenCode {
				if err := os.MkdirAll(filepath.Dir(openCodeDB), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(openCodeDB, []byte("placeholder"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			s := core.DefaultSettings()
			s.Agent = c.agent
			ck := doctorChecker(s, failingWatcher{})
			var probes []health.Probe
			for _, p := range ck.Probes {
				if len(p.Checks) == 1 && p.Checks[0] == health.Claude {
					probes = append(probes, p)
				}
			}
			if len(probes) != 1 {
				t.Fatalf("expected one selected-agent probe, got %d", len(probes))
			}
			var out bytes.Buffer
			if err := doctor(context.Background(), &out, &health.Checker{Probes: probes}); err != nil {
				t.Fatalf("err %v\n%s", err, out.String())
			}
			got := out.String()
			if !strings.Contains(got, "  ok    "+c.label) || !strings.Contains(got, c.want) {
				t.Fatalf("output lacks selected agent %s: %s", c.label, got)
			}
			if strings.Contains(got, "Claude Code") {
				t.Fatalf("output says Claude Code for %s:\n%s", c.agent, got)
			}
		})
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
