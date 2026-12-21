package winhud

import (
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

func newComposer(t *testing.T, m Measurer) *Composer {
	t.Helper()
	c, err := NewComposer(m)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestIdenticalUpdatesDoNoWork(t *testing.T) {
	m := &mono{}
	c := newComposer(t, m)
	// A counted step: layout.Present formats the counter, so presenting on every update would
	// allocate.
	v := hudmodel.View{Visible: true, State: core.StateActing, Yolo: true, HasStep: true, StepCount: 7,
		Step: hudmodel.Step{ID: "s7", Title: "Abrindo o navegador"}}
	b := Bounds{W: 1920, H: 1080}
	first, changed := c.Update(v, b)
	if !changed || first.Empty() {
		t.Fatal("first update composed nothing")
	}
	calls := m.calls
	allocs := testing.AllocsPerRun(100, func() {
		// The voice level, deadlines and hover change many times a second, never the capsule.
		v.Level += 0.01
		v.NextDeadline, v.HasDeadline, v.Hovered = v.NextDeadline.Add(time.Millisecond), true, !v.Hovered
		f, changed := c.Update(v, b)
		if changed || f != first {
			t.Fatal("an identical update recomposed")
		}
	})
	if allocs != 0 || m.calls != calls {
		t.Errorf("identical updates: %v allocations, %d measurements", allocs, m.calls-calls)
	}
	// Hit testing and resolving measure and allocate nothing either.
	stop, _ := button(*first, ActionStop)
	allocs = testing.AllocsPerRun(100, func() {
		first.Hit(stop.Box.X, stop.Box.Y)
		first.Resolve(stop.Target, stop.Box.X, stop.Box.Y)
	})
	if allocs != 0 || m.calls != calls {
		t.Errorf("hit testing: %v allocations, %d measurements", allocs, m.calls-calls)
	}
	// Anything shown recomposes: the counter, the step title.
	v.StepCount = 8
	if f, changed := c.Update(v, b); !changed || !hasText(*f, copybook.StepN(8)) {
		t.Errorf("a new step count did not recompose: %q", texts(*f))
	}
}

func TestComposerRecomposesOnChange(t *testing.T) {
	c := newComposer(t, &mono{})
	v := fullView(core.StateWaiting)
	f1, _ := c.Update(v, Bounds{W: 1920, H: 1080})
	if f, changed := c.Update(v, Bounds{W: 800, H: 1080}); !changed || f == f1 {
		t.Error("a monitor change did not recompose")
	}
	v.Approval.ID = "a2"
	f2, changed := c.Update(v, Bounds{W: 800, H: 1080})
	if !changed {
		t.Fatal("a replaced question did not recompose")
	}
	if b, _ := button(*f2, ActionAllow); b.Target.ApprovalID != "a2" {
		t.Errorf("Allow bound to %q after replacement", b.Target.ApprovalID)
	}
	if b, _ := button(*f1, ActionAllow); b.Target.ApprovalID != "a1" {
		t.Errorf("the earlier frame changed under its holder: %q", b.Target.ApprovalID)
	}
	v.Approval.Answered = true
	if f, changed := c.Update(v, Bounds{W: 800, H: 1080}); !changed || allows(*f) {
		t.Error("answering did not take Allow away")
	}
}

func TestNilMeasurerIsRefused(t *testing.T) {
	if c, err := NewComposer(nil); err == nil || c != nil {
		t.Errorf("NewComposer(nil) = %v, %v", c, err)
	}
}
