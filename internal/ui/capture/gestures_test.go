package capture_test

// Gesture tools run through the real tools.Registry and the real
// capture.Coordinator.PassThrough barrier. Each pointer tool (move, scroll,
// drag) must acquire the barrier, wait for the registered participant's held
// acknowledgment, observe suppression when the input call lands, and restore
// the participant after the tool returns.

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/fake"
	"github.com/nathabonfim59/fazai/internal/tools"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
)

const gestureTimeout = 5 * time.Second

// gestureOverlay routes the tools registry's PassThrough into the real
// coordinator; visibility and drawing stay no-ops for this pure-Go proof.
type gestureOverlay struct {
	core.NopOverlay
	coord *capture.Coordinator
}

func (o gestureOverlay) PassThrough(ctx context.Context, fn func() error) error {
	return o.coord.PassThrough(ctx, fn)
}

type heldApply struct {
	ignore bool
	done   func(error)
}

// gestureParticipant records every apply and holds its acknowledgment until
// the test releases it.
type gestureParticipant struct {
	ctx     context.Context
	applies chan heldApply
}

func (p *gestureParticipant) handle(ignore bool, done func(error)) {
	select {
	case p.applies <- heldApply{ignore: ignore, done: done}:
	case <-p.ctx.Done():
		done(p.ctx.Err())
	}
}

func (p *gestureParticipant) next(t *testing.T, ctx context.Context, want bool, result <-chan error) heldApply {
	t.Helper()
	select {
	case apply := <-p.applies:
		if apply.ignore != want {
			t.Fatalf("participant apply ignore = %v, want %v", apply.ignore, want)
		}
		return apply
	case err := <-result:
		t.Fatalf("Run returned before participant apply ignore=%v: %v", want, err)
		return heldApply{}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for participant apply ignore=%v: %v", want, ctx.Err())
		return heldApply{}
	}
}

// observingInput records the surface's suppression state at the exact moment
// the input method is entered, then delegates to fake.Input for the exact log.
type observingInput struct {
	*fake.Input
	surface *capture.Surface

	mu         sync.Mutex
	suppressed []bool
}

func (in *observingInput) observe() {
	in.mu.Lock()
	in.suppressed = append(in.suppressed, in.surface.PointerSuppressed())
	in.mu.Unlock()
}

func (in *observingInput) Move(ctx context.Context, p desktop.Point) error {
	in.observe()
	return in.Input.Move(ctx, p)
}

func (in *observingInput) Scroll(ctx context.Context, p desktop.Point, dx, dy int) error {
	in.observe()
	return in.Input.Scroll(ctx, p, dx, dy)
}

func (in *observingInput) Drag(ctx context.Context, from, to desktop.Point) error {
	in.observe()
	return in.Input.Drag(ctx, from, to)
}

func (in *observingInput) observations() []bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return append([]bool(nil), in.suppressed...)
}

func TestGestureToolsRunInsidePassThroughBarrier(t *testing.T) {
	coord, err := capture.New(func(fn func()) { fn() }, func() {})
	if err != nil {
		t.Fatalf("capture.New: %v", err)
	}
	t.Cleanup(coord.Close)

	surface, err := coord.RegisterSurface(func(bool) {})
	if err != nil {
		t.Fatalf("RegisterSurface: %v", err)
	}
	testCtx, cancelTest := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancelTest)
	participant := &gestureParticipant{ctx: testCtx, applies: make(chan heldApply, 4)}
	if err := surface.SetPointerHandler(participant.handle); err != nil {
		t.Fatalf("SetPointerHandler: %v", err)
	}

	rec := &fake.Input{}
	input := &observingInput{Input: rec, surface: surface}
	reg, err := tools.New(tools.Dependencies{
		Screen:  &fake.Screen{},
		Input:   input,
		Windows: fake.NewWindows(),
		Overlay: gestureOverlay{coord: coord},
	})
	if err != nil {
		t.Fatalf("tools.New: %v", err)
	}

	// Prime grounding with a real registry screenshot of the fake output.
	shotCtx, shotCancel := context.WithTimeout(context.Background(), gestureTimeout)
	defer shotCancel()
	shot, err := reg.Prepare(shotCtx, "screenshot", json.RawMessage(`{"output":"eDP-1"}`))
	if err != nil {
		t.Fatalf("Prepare screenshot: %v", err)
	}
	if _, err := shot.Run(shotCtx); err != nil {
		t.Fatalf("Run screenshot: %v", err)
	}

	cases := []struct {
		name     string
		args     string
		wantLine string
	}{
		{"move", `{"x":640,"y":400,"output":"eDP-1"}`, "move 768,480"},
		{"scroll", `{"x":320,"y":200,"dx":2,"dy":-3,"output":"eDP-1"}`, "scroll 384,240 dx=2 dy=-3"},
		{"drag", `{"x1":640,"y1":400,"x2":800,"y2":500,"output":"eDP-1"}`, "drag 768,480 -> 960,600"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), gestureTimeout)
			defer cancel()
			prepared, err := reg.Prepare(ctx, tc.name, json.RawMessage(tc.args))
			if err != nil {
				t.Fatalf("Prepare %s: %v", tc.name, err)
			}
			beforeLines := len(rec.Lines())
			beforeObs := len(input.observations())

			result := make(chan error, 1)
			go func() {
				_, err := prepared.Run(ctx)
				result <- err
			}()

			suppress := participant.next(t, ctx, true, result)
			if !surface.PointerSuppressed() {
				t.Fatal("participant not suppressed after suppress push")
			}
			if got := rec.Lines(); len(got) != beforeLines {
				t.Fatalf("input recorded before participant ack: %v", got[beforeLines:])
			}
			suppress.done(nil)

			restore := participant.next(t, ctx, false, result)
			if got := rec.Lines()[beforeLines:]; !slices.Equal(got, []string{tc.wantLine}) {
				t.Fatalf("input lines by restore push = %q, want [%q]", got, tc.wantLine)
			}
			if got := input.observations()[beforeObs:]; !slices.Equal(got, []bool{true}) {
				t.Fatalf("suppression observed at input = %v, want [true]", got)
			}
			if surface.PointerSuppressed() {
				t.Fatal("participant still suppressed after restore push")
			}
			restore.done(nil)

			select {
			case err := <-result:
				if err != nil {
					t.Fatalf("Run %s: %v", tc.name, err)
				}
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s to finish: %v", tc.name, ctx.Err())
			}
			if got := rec.Lines(); len(got) != beforeLines+1 {
				t.Fatalf("input lines after action = %q, want exactly one", got[beforeLines:])
			}
			if got := input.observations(); len(got) != beforeObs+1 {
				t.Fatalf("input observations after action = %v, want exactly one", got[beforeObs:])
			}
			if surface.PointerSuppressed() {
				t.Fatal("participant still suppressed after action restored")
			}
			select {
			case extra := <-participant.applies:
				t.Fatalf("unexpected extra participant apply ignore=%v", extra.ignore)
			default:
			}
		})
	}
}
