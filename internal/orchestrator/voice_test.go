package orchestrator

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/hexapi"
	"github.com/nathabonfim59/fazai/internal/takeover"
)

func (h *harness) setVoice(d *fakeDict, gate chan struct{}, err error) {
	h.voiceMu.Lock()
	h.dict, h.startGate, h.startErr = d, gate, err
	h.voiceMu.Unlock()
}

func (h *harness) started() string {
	h.t.Helper()
	select {
	case lang := <-h.starts:
		return lang
	case <-time.After(waitFor):
		h.t.Fatal("dictation never started")
	}
	return ""
}

func TestVoiceTurn(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Language = "pt" }))
	d := newFakeDict("open the repo")
	h.setVoice(d, nil, nil)
	h.c.Listen()
	evs := h.until(func(e core.Event) bool { return e.Kind == core.EvState })
	if evs[0].State != core.StateListening || evs[0].Turn != 1 {
		t.Fatalf("first event %+v", evs[0])
	}
	if lang := h.started(); lang != "pt" {
		t.Fatalf("language %q", lang)
	}
	d.partials <- hexapi.Partial{Stable: "open", Tentative: "the"}
	p := h.untilKind(core.EvPartial)
	if p.Text != "open" || p.Tentative != "the" {
		t.Fatalf("partial %+v", p)
	}
	d.levels <- hexapi.Level{RMSDB: -30, PeakDB: -3}
	if l := h.untilKind(core.EvLevel); l.Level != 0.5 {
		t.Fatalf("level %v", l.Level)
	}
	h.c.Listen() // busy: ignored
	h.c.Submit("typed while listening")
	h.c.HandleTakeover(takeover.Event{Kind: takeover.Key}) // speaking, not taking over
	h.c.StopListening()
	evs = h.untilState(core.StateThinking)
	if seq(evs) != "state:transcribing user_message state:thinking" || evs[1].Text != "open the repo" {
		t.Fatalf("events %s", seq(evs))
	}
	a := h.nextAgent()
	if ft := h.nextTurn(a); ft.text != "open the repo" {
		t.Fatalf("turn %q", ft.text)
	}
	if d.finishes.Load() != 1 || d.cancels.Load() != 0 {
		t.Fatalf("finishes %d cancels %d", d.finishes.Load(), d.cancels.Load())
	}
}

func TestVoiceCancelWhileStarting(t *testing.T) {
	h := newHarness(t)
	d := newFakeDict("x")
	gate := make(chan struct{})
	h.setVoice(d, gate, nil)
	h.c.Listen()
	h.started()
	h.c.CancelListening()
	evs := h.untilState(core.StateIdle)
	if seq(evs) != "state:listening turn_done state:idle" || !evs[1].Usage.Cancelled {
		t.Fatalf("events %s", seq(evs))
	}
	close(gate) // Hex answers after the cancel: the late dictation is discarded
	eventually(t, "late dictation cancelled", func() bool { return d.cancels.Load() == 1 })
	if q := h.quiet(30 * time.Millisecond); len(q) != 0 || d.finishes.Load() != 0 {
		t.Fatalf("events %v finishes %d", kinds(q), d.finishes.Load())
	}
}

func TestVoiceStopWhileStarting(t *testing.T) {
	h := newHarness(t)
	d := newFakeDict("hello")
	gate := make(chan struct{})
	h.setVoice(d, gate, nil)
	h.c.Listen()
	h.started()
	h.c.StopListening()
	h.untilState(core.StateTranscribing)
	close(gate)
	if e := h.untilKind(core.EvUserMessage); e.Text != "hello" {
		t.Fatalf("user message %q", e.Text)
	}
	if d.finishes.Load() != 1 {
		t.Fatalf("finishes %d", d.finishes.Load())
	}
}

func TestVoiceCancelWhileFinishing(t *testing.T) {
	h := newHarness(t)
	d := newFakeDict("hello")
	d.finishGate = make(chan struct{})
	h.setVoice(d, nil, nil)
	h.c.Listen()
	h.started()
	h.c.StopListening()
	eventually(t, "finish called", func() bool { return d.finishes.Load() == 1 })
	h.c.Cancel()
	evs := h.untilState(core.StateIdle)
	if seq(evs) != "state:listening state:transcribing turn_done state:idle" {
		t.Fatalf("events %s", seq(evs))
	}
	eventually(t, "dictation cancelled", func() bool { return d.cancels.Load() == 1 })
	close(d.finishGate) // the transcript arrives too late
	if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
		t.Fatalf("stale events %v", kinds(q))
	}
	if len(h.c.Status().Conversation.Messages) != 0 {
		t.Fatal("stale transcript recorded")
	}
	h.noAgent()
}

func TestEscapeWhileListening(t *testing.T) {
	h := newHarness(t)
	d := newFakeDict("x")
	h.setVoice(d, nil, nil)
	h.c.Listen()
	h.started()
	d.partials <- hexapi.Partial{Stable: "x"} // the dictation is live
	h.c.HandleTakeover(takeover.Event{Kind: takeover.Escape})
	evs := h.untilState(core.StateIdle)
	if seq(evs) != "state:listening turn_done state:idle" {
		t.Fatalf("events %s", seq(evs))
	}
	eventually(t, "dictation cancelled", func() bool { return d.cancels.Load() == 1 })
}

func TestVoiceFailures(t *testing.T) {
	t.Run("Hex not running", func(t *testing.T) {
		h := newHarness(t)
		h.setVoice(nil, nil, fmt.Errorf("start: %w", hexapi.ErrNotRunning))
		h.c.Listen()
		evs := h.untilState(core.StateError)
		if seq(evs) != "state:listening error state:error" || evs[1].Text != "Hex isn't running" {
			t.Fatalf("events %s %q", seq(evs), evs[1].Text)
		}
	})
	t.Run("heartbeat lost", func(t *testing.T) {
		h := newHarness(t)
		d := newFakeDict("x")
		h.setVoice(d, nil, nil)
		h.c.Listen()
		h.started()
		d.hb <- errBoom
		evs := h.untilState(core.StateError)
		if evs[len(evs)-2].Text != "Hex stopped recording: boom" {
			t.Fatalf("events %s", seq(evs))
		}
		eventually(t, "dictation cancelled", func() bool { return d.cancels.Load() == 1 })
	})
	t.Run("nothing heard", func(t *testing.T) {
		h := newHarness(t)
		h.setVoice(newFakeDict("   "), nil, nil)
		h.c.Listen()
		h.started()
		h.c.StopListening()
		evs := h.untilState(core.StateIdle)
		if evs[len(evs)-1].Text != "Nothing was heard" || seq(evs) != "state:listening state:transcribing state:idle" {
			t.Fatalf("events %s", seq(evs))
		}
		if n := h.untilKind(core.EvNotice); n.Text != "Nothing was heard" { // idle hides the HUD
			t.Fatalf("notice %q", n.Text)
		}
		h.noAgent()
	})
	t.Run("partials stream fails", func(t *testing.T) {
		h := newHarness(t)
		d := newFakeDict("still works")
		h.setVoice(d, nil, nil)
		h.c.Listen()
		h.started()
		d.pfail <- errBoom
		if n := h.untilKind(core.EvNotice); n.Text != "Live words stopped updating; fazai is still listening" {
			t.Fatalf("notice %q", n.Text)
		}
		if h.c.Status().State != core.StateListening {
			t.Fatal("left listening")
		}
		h.c.StopListening()
		if e := h.untilKind(core.EvUserMessage); e.Text != "still works" {
			t.Fatalf("user message %q", e.Text)
		}
	})
}

func TestDBToLevel(t *testing.T) {
	for db, want := range map[float64]float64{-90: 0, -60: 0, -30: 0.5, 0: 1, 6: 1, math.Inf(-1): 0} {
		if got := dbToLevel(db); got != want {
			t.Errorf("dbToLevel(%v) = %v, want %v", db, got, want)
		}
	}
	if got := dbToLevel(math.NaN()); got != 0 {
		t.Errorf("NaN → %v", got)
	}
}
