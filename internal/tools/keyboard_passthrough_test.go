package tools

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"slices"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop/fake"
)

// barrierOverlay records when the pass-through barrier opens and closes. enterErr fails the
// acquisition, so fn never runs; onEnter runs just before the barrier's own context check.
type barrierOverlay struct {
	core.NopOverlay
	r        *rec
	enterErr error
	onEnter  func()
}

func (o *barrierOverlay) PassThrough(ctx context.Context, fn func() error) error {
	o.r.add("pass begin")
	defer o.r.add("pass end")
	if o.onEnter != nil {
		o.onEnter()
	}
	if o.enterErr != nil {
		return o.enterErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn()
}

func newKeyboardRegistry(t *testing.T, ov core.Overlay, r *rec) (*Registry, *fake.Input) {
	t.Helper()
	in := &fake.Input{}
	reg, err := New(Dependencies{Input: ordInput{in, r}, Overlay: ov})
	if err != nil {
		t.Fatal(err)
	}
	reg.delay = 0
	return reg, in
}

// keyboardActions are the two keyboard injections, with their entry in the rec log, the fake
// input line and the tool call that sends them.
var keyboardActions = []struct {
	name, event, line, args string
	send                    func(ctx context.Context, r *Registry) error
}{
	{"type_text", "input type", `type "hi"`, `{"text":"hi"}`,
		func(ctx context.Context, r *Registry) error { return r.deps.Input.Type(ctx, "hi") }},
	{"press_keys", "input keys", "keys ctrl+l", `{"keys":["ctrl","l"]}`,
		func(ctx context.Context, r *Registry) error { return r.deps.Input.Keys(ctx, []string{"ctrl", "l"}) }},
}

func TestKeyboardInputPassThroughByPlatform(t *testing.T) {
	errInput := errors.New("input failed")
	errEnter := errors.New("barrier failed")
	for _, a := range keyboardActions {
		barrier := []string{"pass begin", a.event, "pass end"}
		for _, tc := range []struct {
			name               string
			windows            bool
			enterErr, inputErr error
			cancelOnEnter      bool
			wantErr            error
			wantOrder          []string
			wantSent           bool
		}{
			{name: "windows", windows: true, wantOrder: barrier, wantSent: true},
			{name: "windows barrier error", windows: true, enterErr: errEnter, wantErr: errEnter,
				wantOrder: []string{"pass begin", "pass end"}},
			{name: "windows input error", windows: true, inputErr: errInput, wantErr: errInput, wantOrder: barrier},
			{name: "windows canceled in barrier", windows: true, cancelOnEnter: true, wantErr: context.Canceled,
				wantOrder: []string{"pass begin", "pass end"}},
			{name: "other", wantOrder: []string{a.event}, wantSent: true},
			{name: "other ignores barrier", enterErr: errEnter, wantOrder: []string{a.event}, wantSent: true},
			{name: "other input error", inputErr: errInput, wantErr: errInput, wantOrder: []string{a.event}},
		} {
			t.Run(a.name+"/"+tc.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				r := &rec{}
				ov := &barrierOverlay{r: r, enterErr: tc.enterErr}
				if tc.cancelOnEnter {
					ov.onEnter = cancel
				}
				reg, in := newKeyboardRegistry(t, ov, r)
				in.Err = tc.inputErr
				err := reg.keyboardInput(ctx, tc.windows, func() error { return a.send(ctx, reg) })
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
				if got := r.lines(); !slices.Equal(got, tc.wantOrder) {
					t.Fatalf("order = %q, want %q", got, tc.wantOrder)
				}
				var want []string
				if tc.wantSent {
					want = []string{a.line}
				}
				if got := in.Lines(); !slices.Equal(got, want) {
					t.Fatalf("input = %q, want %q", got, want)
				}
			})
		}
	}
}

func TestKeyboardInputNilOverlay(t *testing.T) {
	for _, a := range keyboardActions {
		for _, windows := range []bool{true, false} {
			reg, in := newKeyboardRegistry(t, nil, &rec{})
			reg.deps.Overlay = nil // New installs a NopOverlay; the helper must also stand alone
			ctx := context.Background()
			if err := reg.keyboardInput(ctx, windows, func() error { return a.send(ctx, reg) }); err != nil {
				t.Fatalf("%s windows=%v: %v", a.name, windows, err)
			}
			if got := in.Lines(); !slices.Equal(got, []string{a.line}) {
				t.Fatalf("%s windows=%v: input = %q, want [%q]", a.name, windows, got, a.line)
			}
		}
	}
}

// The tools themselves pick the running platform's route.
func TestKeyboardToolsRouteOnThisPlatform(t *testing.T) {
	for _, a := range keyboardActions {
		t.Run(a.name, func(t *testing.T) {
			r := &rec{}
			reg, _ := newKeyboardRegistry(t, &barrierOverlay{r: r}, r)
			p, err := reg.Prepare(context.Background(), a.name, json.RawMessage(a.args))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			want := []string{a.event}
			if runtime.GOOS == "windows" {
				want = []string{"pass begin", a.event, "pass end"}
			}
			if got := r.lines(); !slices.Equal(got, want) {
				t.Fatalf("order = %q, want %q", got, want)
			}
		})
	}
}

// A call canceled before its effect reaches neither the barrier nor the input.
func TestKeyboardToolsCanceledBeforeInput(t *testing.T) {
	for _, a := range keyboardActions {
		t.Run(a.name, func(t *testing.T) {
			r := &rec{}
			reg, _ := newKeyboardRegistry(t, &barrierOverlay{r: r}, r)
			p, err := reg.Prepare(context.Background(), a.name, json.RawMessage(a.args))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := p.Run(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v, want %v", err, context.Canceled)
			}
			if got := r.lines(); len(got) != 0 {
				t.Fatalf("order = %q, want nothing", got)
			}
		})
	}
}
