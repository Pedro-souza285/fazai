package main

// `fazai ctl yolo on|off|toggle` tests: the ctl.yolo socket method (registered by registerCtl
// through registerYolo) against the real controller, the command's strict validation and
// settings persistence.

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/ipc"
)

type yoloReply struct {
	Approvals core.ApprovalMode
}

func TestCtlYoloModes(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	if got := h.ctl.Settings().Approvals; got != core.ApproveConsequential {
		t.Fatalf("default approvals %q", got)
	}
	for _, step := range []struct {
		mode string
		want core.ApprovalMode
	}{
		{"on", core.ApproveYolo},
		{"on", core.ApproveYolo}, // idempotent
		{"toggle", core.ApproveConsequential},
		{"toggle", core.ApproveYolo},
		{"off", core.ApproveConsequential},
	} {
		var out yoloReply
		h.mustCall("ctl.yolo", map[string]string{"Mode": step.mode}, &out)
		if out.Approvals != step.want {
			t.Fatalf("yolo %s replied %q, want %q", step.mode, out.Approvals, step.want)
		}
		if got := h.ctl.Settings().Approvals; got != step.want {
			t.Fatalf("yolo %s set %q, want %q", step.mode, got, step.want)
		}
	}
	// off from any other mode restores the consequential default, not the previous mode.
	set := h.ctl.Settings()
	set.Approvals = core.ApproveEverything
	if err := h.ctl.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	var out yoloReply
	h.mustCall("ctl.yolo", map[string]string{"Mode": "off"}, &out)
	if got := h.ctl.Settings().Approvals; got != core.ApproveConsequential {
		t.Fatalf("yolo off from everything left %q", got)
	}
}

// ctl yolo touches Approvals only: every other setting survives the flip.
func TestCtlYoloPreservesOtherSettings(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	set := h.ctl.Settings()
	set.Agent = core.AgentCodex
	set.Model = "some-model"
	set.Effort = "low"
	set.NeedTakeover = false
	set.ContinueWithin = 42 * time.Second
	set.Language = "pt-BR"
	set.ShowOverlay = false
	set.HUDEdge = "bottom"
	set.SpeakReplies = true
	if err := h.ctl.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	want := set
	want.Approvals = core.ApproveYolo
	h.mustCall("ctl.yolo", map[string]string{"Mode": "on"}, nil)
	if got := h.ctl.Settings(); got != want {
		t.Fatalf("settings %+v, want %+v", got, want)
	}
	want.Approvals = core.ApproveConsequential
	h.mustCall("ctl.yolo", map[string]string{"Mode": "off"}, nil)
	if got := h.ctl.Settings(); got != want {
		t.Fatalf("settings %+v, want %+v", got, want)
	}
}

func TestCtlYoloRejectsBadRequests(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	before := h.ctl.Settings()
	cases := map[string]any{
		"missing mode":   map[string]string{},
		"bad mode":       map[string]string{"Mode": "sometimes"},
		"case sensitive": map[string]string{"Mode": "ON"},
		"empty mode":     map[string]string{"Mode": ""},
		"extra field":    map[string]string{"Mode": "on", "Extra": "x"},
		"nil params":     nil,
		"non-object":     "yolo",
	}
	for name, params := range cases {
		if err := h.call("ctl.yolo", params, nil); err == nil {
			t.Fatalf("%s: ctl.yolo accepted %+v", name, params)
		}
	}
	if got := h.ctl.Settings(); got != before {
		t.Fatalf("rejected calls changed settings: %+v", got)
	}
}

// The mode change goes through UpdateSettings, so the UI hears about it.
func TestCtlYoloEmitsSettingsEvent(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	c := h.subscribe()
	h.mustCall("ctl.yolo", map[string]string{"Mode": "on"}, nil)
	c.untilKind(core.EvSettings)
}

// Toggles are serialized server-side: an even number of racing toggles alternates cleanly
// instead of racing on the same read.
func TestCtlYoloSerializesToggles(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	const n = 8
	res := make([]core.ApprovalMode, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out yoloReply
			if err := h.call("ctl.yolo", map[string]string{"Mode": "toggle"}, &out); err != nil {
				t.Error(err)
				return
			}
			res[i] = out.Approvals
		}()
	}
	wg.Wait()
	counts := map[core.ApprovalMode]int{}
	for _, r := range res {
		counts[r]++
	}
	if counts[core.ApproveYolo] != n/2 || counts[core.ApproveConsequential] != n/2 {
		t.Fatalf("toggle results %v, want %d of each", res, n/2)
	}
	if got := h.ctl.Settings().Approvals; got != core.ApproveConsequential {
		t.Fatalf("%d toggles from consequential left %q", n, got)
	}
}

// ctl.yolo also works against the scripted demo controller (no orchestrator).
func TestCtlYoloFakeController(t *testing.T) {
	dir, err := os.MkdirTemp("", "fzyolo")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	srv := &ipc.Server{}
	fc := fake.New()
	registerYolo(srv, fc)
	if err := srv.Listen(sock); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	cl, err := ipc.Dial(ctx, sock)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	var out yoloReply
	if err := cl.Call(ctx, "ctl.yolo", map[string]string{"Mode": "on"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.Approvals != core.ApproveYolo || fc.Settings().Approvals != core.ApproveYolo {
		t.Fatalf("fake controller approvals %q/%q", out.Approvals, fc.Settings().Approvals)
	}
}

func TestCtlYoloPersists(t *testing.T) {
	dir := t.TempDir()
	store, err := config.New(config.Dirs{
		Config: filepath.Join(dir, "cfg"),
		State:  filepath.Join(dir, "state"),
	})
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, harnessOpts{mod: func(d *coreDeps, _ string) { d.Store = store }})
	h.mustCall("ctl.yolo", map[string]string{"Mode": "on"}, nil)
	h.waitFor("settings saved", func() bool {
		got, err := store.LoadSettings()
		return err == nil && got.Approvals == core.ApproveYolo
	})
	h.mustCall("ctl.yolo", map[string]string{"Mode": "off"}, nil)
	h.waitFor("settings restored", func() bool {
		got, err := store.LoadSettings()
		return err == nil && got.Approvals == core.ApproveConsequential
	})
}

// The command validates its mode strictly before calling the daemon.
func TestRunCtlYolo(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	t.Setenv("FAZAI_SOCKET", h.sock)
	for _, args := range [][]string{
		{"yolo"},
		{"yolo", "sometimes"},
		{"yolo", "ON"},
		{"yolo", "on", "extra"},
		{"yolo", ""},
	} {
		if err := runCtl(args); err == nil {
			t.Fatalf("runCtl %v accepted", args)
		}
	}
	if got := h.ctl.Settings().Approvals; got != core.ApproveConsequential {
		t.Fatalf("rejected commands changed approvals to %q", got)
	}
	out, err := captureStdout(t, func() error { return runCtl([]string{"yolo", "on"}) })
	if err != nil {
		t.Fatal(err)
	}
	if out != "approvals: yolo\n" {
		t.Fatalf("runCtl printed %q", out)
	}
	if got := h.ctl.Settings().Approvals; got != core.ApproveYolo {
		t.Fatalf("approvals %q after runCtl yolo on", got)
	}
	out, err = captureStdout(t, func() error { return runCtl([]string{"yolo", "toggle"}) })
	if err != nil {
		t.Fatal(err)
	}
	if out != "approvals: consequential\n" || h.ctl.Settings().Approvals != core.ApproveConsequential {
		t.Fatalf("toggle printed %q, approvals %q", out, h.ctl.Settings().Approvals)
	}
}

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	runErr := fn()
	_ = w.Close()
	os.Stdout = old
	out, _ := io.ReadAll(r)
	_ = r.Close()
	return string(out), runErr
}
