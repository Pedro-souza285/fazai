// Package tools implements the MCP tools fazai exposes to Claude: screenshot, pointer and
// keyboard input, and window listing/focus. A Registry validates and grounds each call into a
// Prepared step; the orchestrator decides admission, approval and takeover gating, then calls Run.
//
// Image coordinates: pointer tools take x,y as pixels in the last screenshot of an output; the
// registry maps them back to desktop logical coordinates and revalidates the output's geometry at
// effect time, so a screenshot taken before a layout change cannot steer clicks. Coordinates are
// never clamped: anything outside the image is an error.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

const (
	// maxImageEdge caps a screenshot's long edge, per the model's vision budget.
	maxImageEdge = 1280
	jpegQuality  = 80
	// pulseDelay is the pause between the overlay pulse and the injected input: the user's last
	// chance to grab the mouse or press Esc before fazai acts.
	pulseDelay = 300 * time.Millisecond
)

// CommandRunner runs a shell command for the run_command tool (M2; not registered yet).
type CommandRunner func(ctx context.Context, command string) (string, error)

// Dependencies are the desktop services tools act through. Overlay may be nil (no drawing);
// Screen, Input and Windows are required by their tools and fail clearly when absent.
type Dependencies struct {
	Screen  desktop.Screen
	Input   desktop.Input
	Windows desktop.Windows
	Overlay core.Overlay

	A11y   desktop.A11y  // reserved for M2 tools
	Runner CommandRunner // reserved for run_command (M2)

	// ShowOverlay reports whether pulse markers should be drawn (Settings.ShowOverlay).
	// Nil means always draw. The pre-input delay happens either way.
	ShowOverlay func() bool
}

// Prepared is a validated, grounded tool call. The orchestrator emits Step, gates on the flags,
// then invokes Run with a cancelable context.
type Prepared struct {
	Step              core.Step
	Mutates           bool // changes the desktop or sends input
	Consequential     bool // the model declared this sends/deletes/buys/submits/…
	MandatoryApproval bool // always ask first (e.g. run_command)
	RequiresTakeover  bool // refuse when the physical-input watcher is unhealthy
	Run               func(ctx context.Context) (mcp.CallResult, error)
}

// shot is the retained metadata of one output's last screenshot: enough to map image pixels back
// to logical coordinates and to detect geometry changes. The pixels themselves are never kept.
type shot struct {
	rect desktop.Rect // output logical rectangle at capture time
	w, h int          // scaled image pixels
}

func (s shot) toLogical(x, y float64) desktop.Point {
	return desktop.Point{
		X: s.rect.X + x*s.rect.W/float64(s.w),
		Y: s.rect.Y + y*s.rect.H/float64(s.h),
	}
}

// Registry holds the tool definitions and the per-output screenshot map.
type Registry struct {
	deps   Dependencies
	defs   []*toolDef
	byName map[string]*toolDef

	delay time.Duration // pulse → input pause; tests shorten it

	mu    sync.Mutex
	shots map[string]shot
	last  string // most recently captured output name
}

// New builds the registry. The screenshot map starts empty: input tools require a screenshot of
// the target output first.
func New(deps Dependencies) *Registry {
	if deps.Overlay == nil {
		deps.Overlay = core.NopOverlay{}
	}
	r := &Registry{
		deps:   deps,
		byName: map[string]*toolDef{},
		delay:  pulseDelay,
		shots:  map[string]shot{},
	}
	for _, d := range toolDefs() {
		r.defs = append(r.defs, d)
		r.byName[d.name] = d
	}
	return r
}

// Reset drops the screenshot map. The orchestrator calls it on conversation reset so coordinates
// from a previous conversation can never steer new input.
func (r *Registry) Reset() {
	r.mu.Lock()
	r.shots = map[string]shot{}
	r.last = ""
	r.mu.Unlock()
}

// List returns the MCP tool descriptors in registration order.
func (r *Registry) List() []mcp.Tool {
	out := make([]mcp.Tool, 0, len(r.defs))
	for _, d := range r.defs {
		out = append(out, mcp.Tool{Name: d.name, Description: d.desc, InputSchema: d.schema()})
	}
	return out
}

// Prepare validates name and arguments and grounds the target. It performs no overlay or desktop
// side effects beyond reads needed for grounding (output geometry, window titles).
func (r *Registry) Prepare(ctx context.Context, name string, raw json.RawMessage) (Prepared, error) {
	d, ok := r.byName[name]
	if !ok {
		return Prepared{}, fmt.Errorf("tools: unknown tool %q", name)
	}
	args, err := d.decode(raw)
	if err != nil {
		return Prepared{}, err
	}
	if argBool(args, "consequential") && argStr(args, "detail") == "" {
		return Prepared{}, fmt.Errorf("tools: %s: \"detail\" is required when \"consequential\" is true", name)
	}
	p, err := d.prepare(r, ctx, args)
	if err != nil {
		return Prepared{}, err
	}
	p.Mutates = d.mutates
	p.RequiresTakeover = d.mutates
	p.Consequential = argBool(args, "consequential")
	return p, nil
}

// shotOutput resolves which captured output an input tool refers to: the explicit "output"
// argument, else the output of the most recent screenshot.
func (r *Registry) shotOutput(args map[string]any) (string, error) {
	if s := argStr(args, "output"); s != "" {
		return s, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == "" {
		return "", errors.New("tools: no screenshot yet; call screenshot first")
	}
	return r.last, nil
}

// shotFor returns the stored screenshot of output name.
func (r *Registry) shotFor(name string) (shot, error) {
	r.mu.Lock()
	s, ok := r.shots[name]
	r.mu.Unlock()
	if !ok {
		return shot{}, fmt.Errorf("tools: no screenshot of output %q yet; call screenshot first", name)
	}
	return s, nil
}

// ground maps image pixel (x,y) of the stored screenshot of output name to logical coordinates.
func ground(s shot, name string, x, y float64) (desktop.Point, error) {
	if math.IsNaN(x) || math.IsNaN(y) || math.IsInf(x, 0) || math.IsInf(y, 0) {
		return desktop.Point{}, fmt.Errorf("tools: coordinates must be finite, got (%v, %v)", x, y)
	}
	if x < 0 || x >= float64(s.w) || y < 0 || y >= float64(s.h) {
		return desktop.Point{}, fmt.Errorf("tools: point (%v, %v) is outside the %s screenshot (%dx%d)", x, y, name, s.w, s.h)
	}
	return s.toLogical(x, y), nil
}

// checkGeom confirms the output still exists and its logical rectangle matches the screenshot's;
// a mismatch means the image is stale and must not steer input.
func (r *Registry) checkGeom(ctx context.Context, name string, want desktop.Rect) error {
	if r.deps.Screen == nil {
		return errors.New("tools: screen is unavailable")
	}
	outs, err := r.deps.Screen.Outputs(ctx)
	if err != nil {
		return fmt.Errorf("tools: list outputs: %w", err)
	}
	for _, o := range outs {
		if o.Name == name {
			if o.Logical != want {
				return fmt.Errorf("tools: output %q moved since the screenshot; take a new one", name)
			}
			return nil
		}
	}
	return fmt.Errorf("tools: output %q is gone; take a new screenshot", name)
}

// beforeInput shows the pulse marker (when enabled) and waits the pre-input delay, cancelable by
// ctx. It is the last checkpoint before any effect: after it returns nil the input is sent.
func (r *Registry) beforeInput(ctx context.Context, target *desktop.Point, kind core.PulseKind) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if target != nil && r.showOverlay() {
		r.deps.Overlay.Pulse(*target, kind)
	}
	if r.delay <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(r.delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (r *Registry) showOverlay() bool {
	return r.deps.ShowOverlay == nil || r.deps.ShowOverlay()
}

func (r *Registry) recordShot(name string, s shot) {
	r.mu.Lock()
	r.shots[name] = s
	r.last = name
	r.mu.Unlock()
}

// textResult wraps a single text block.
func textResult(s string) mcp.CallResult {
	return mcp.CallResult{Content: []mcp.Content{{Type: "text", Text: s}}}
}
