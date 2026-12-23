package tools

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

// groundPoint resolves the (x, y) image-pixel argument of a pointer tool to logical coordinates:
// it picks the target output, requires a prior screenshot of it, validates bounds (never clamps)
// and checks the output geometry is still what the image showed.
func (r *Registry) groundPoint(ctx context.Context, args map[string]any) (ground, desktop.Point, error) {
	out, err := r.shotOutput(args)
	if err != nil {
		return ground{}, desktop.Point{}, err
	}
	s, gen, err := r.shotFor(out)
	if err != nil {
		return ground{}, desktop.Point{}, err
	}
	g := ground{out: out, s: s, gen: gen}
	p, err := groundPixel(s, out, argFloat(args, "x"), argFloat(args, "y"))
	if err != nil {
		return ground{}, desktop.Point{}, err
	}
	if err := r.verifyTarget(ctx, g); err != nil {
		return ground{}, desktop.Point{}, err
	}
	return g, p, nil
}

// inject is the common effect path of input tools: verify the grounding (reset/superseded/geometry)
// before AND after the pulse delay — the layout may move during it — then send. Any failure before
// do means no input was sent. A nil ground skips the checks (ungrounded keyboard input).
func (r *Registry) inject(ctx context.Context, g *ground, target *desktop.Point, kind core.PulseKind, do func(ctx context.Context) error) error {
	if r.deps.Input == nil {
		return errors.New("tools: input is unavailable")
	}
	if g != nil {
		if err := r.verifyTarget(ctx, *g); err != nil {
			return err
		}
	}
	if err := r.beforeInput(ctx, target, kind); err != nil {
		return err
	}
	if g != nil {
		if err := r.verifyTarget(ctx, *g); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return do(ctx)
}

// pointTitle renders e.g. `Clicking “Send”` or `Clicking at (640, 82)`.
func pointTitle(verb, label string, p desktop.Point) string {
	if label != "" {
		return fmt.Sprintf("%s “%s”", verb, label)
	}
	return fmt.Sprintf("%s at (%g, %g)", verb, p.X, p.Y)
}

func clickDef(name, verb, did, what string, kind core.PulseKind, b desktop.Button, count int, desc string) *toolDef {
	return &toolDef{
		name:    name,
		desc:    desc,
		args:    append(pointArgs(), metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, ctx context.Context, args map[string]any) (Prepared, error) {
			g, p, err := r.groundPoint(ctx, args)
			if err != nil {
				return Prepared{}, err
			}
			x, y := argFloat(args, "x"), argFloat(args, "y")
			step := core.Step{
				Tool:   name,
				Title:  pointTitle(verb, argStr(args, "label"), p),
				Detail: stepDetail(fmt.Sprintf("%s at logical (%g, %g) on %s", what, p.X, p.Y, g.out), args),
				Target: &desktop.Point{X: p.X, Y: p.Y},
			}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				// The hint describes the screen before this click, which may change it. Only a
				// single left click has a click_element counterpart.
				hint := ""
				if b == desktop.ButtonLeft && count == 1 {
					hint = r.elementHintAt(ctx, p)
				}
				err := r.inject(ctx, &g, step.Target, kind, func(ctx context.Context) error {
					return r.passThrough(ctx, func() error { return r.deps.Input.Click(ctx, p, b, count) })
				})
				if err != nil {
					return mcp.CallResult{}, err
				}
				msg := fmt.Sprintf("%s at pixel (%g, %g) of the %s screenshot.", did, x, y, g.out)
				return textResult(msg + hint), nil
			}}, nil
		},
	}
}

func moveDef() *toolDef {
	return &toolDef{
		name: "move",
		desc: "Move the pointer to a point. Coordinates are pixels in the output's last screenshot.",
		args: append(pointArgs(), metaArgs()...), mutates: true,
		prepare: func(r *Registry, ctx context.Context, args map[string]any) (Prepared, error) {
			g, p, err := r.groundPoint(ctx, args)
			if err != nil {
				return Prepared{}, err
			}
			x, y := argFloat(args, "x"), argFloat(args, "y")
			step := core.Step{
				Tool:   "move",
				Title:  pointTitle("Moving the pointer", argStr(args, "label"), p),
				Detail: stepDetail(fmt.Sprintf("move to logical (%g, %g) on %s", p.X, p.Y, g.out), args),
				Target: &desktop.Point{X: p.X, Y: p.Y},
			}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				err := r.inject(ctx, &g, step.Target, core.PulseClick, func(ctx context.Context) error {
					return r.passThrough(ctx, func() error { return r.deps.Input.Move(ctx, p) })
				})
				if err != nil {
					return mcp.CallResult{}, err
				}
				return textResult(fmt.Sprintf("Moved the pointer to pixel (%g, %g) of the %s screenshot.", x, y, g.out)), nil
			}}, nil
		},
	}
}

func dragDef() *toolDef {
	return &toolDef{
		name: "drag",
		desc: "Press the left button at (x1,y1), drag to (x2,y2) and release. Coordinates are pixels in the output's last screenshot; both endpoints must be inside it.",
		args: append([]argSpec{
			{name: "x1", typ: "number", required: true, desc: "Start horizontal pixel"},
			{name: "y1", typ: "number", required: true, desc: "Start vertical pixel"},
			{name: "x2", typ: "number", required: true, desc: "End horizontal pixel"},
			{name: "y2", typ: "number", required: true, desc: "End vertical pixel"},
			{name: "output", typ: "string", desc: "Output name the screenshot was taken of; default: the last output captured"},
		}, metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, ctx context.Context, args map[string]any) (Prepared, error) {
			out, err := r.shotOutput(args)
			if err != nil {
				return Prepared{}, err
			}
			s, gen, err := r.shotFor(out)
			if err != nil {
				return Prepared{}, err
			}
			g := ground{out: out, s: s, gen: gen}
			from, err := groundPixel(s, out, argFloat(args, "x1"), argFloat(args, "y1"))
			if err != nil {
				return Prepared{}, err
			}
			to, err := groundPixel(s, out, argFloat(args, "x2"), argFloat(args, "y2"))
			if err != nil {
				return Prepared{}, err
			}
			if err := r.verifyTarget(ctx, g); err != nil {
				return Prepared{}, err
			}
			title := fmt.Sprintf("Dragging from (%g, %g) to (%g, %g)", from.X, from.Y, to.X, to.Y)
			if l := argStr(args, "label"); l != "" {
				title = fmt.Sprintf("Dragging “%s”", l)
			}
			detail := fmt.Sprintf("drag logical (%g, %g) → (%g, %g) on %s", from.X, from.Y, to.X, to.Y, out)
			step := core.Step{Tool: "drag", Title: title, Detail: stepDetail(detail, args), Target: &desktop.Point{X: from.X, Y: from.Y}}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				err := r.inject(ctx, &g, step.Target, core.PulseDrag, func(ctx context.Context) error {
					return r.passThrough(ctx, func() error { return r.deps.Input.Drag(ctx, from, to) })
				})
				if err != nil {
					return mcp.CallResult{}, err
				}
				return textResult(fmt.Sprintf("Dragged from pixel (%g, %g) to (%g, %g) of the %s screenshot.",
					argFloat(args, "x1"), argFloat(args, "y1"), argFloat(args, "x2"), argFloat(args, "y2"), out)), nil
			}}, nil
		},
	}
}

func scrollDef() *toolDef {
	return &toolDef{
		name: "scroll",
		desc: "Scroll at a point: positive dy scrolls down, positive dx scrolls right (wheel steps). Coordinates are pixels in the output's last screenshot.",
		args: append(append([]argSpec{
			{name: "dx", typ: "integer", desc: "Horizontal wheel steps; positive scrolls right"},
			{name: "dy", typ: "integer", desc: "Vertical wheel steps; positive scrolls down"},
		}, pointArgs()...), metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, ctx context.Context, args map[string]any) (Prepared, error) {
			dx, dy := argInt(args, "dx"), argInt(args, "dy")
			if dx == 0 && dy == 0 {
				return Prepared{}, errors.New("tools: scroll: at least one of \"dx\" and \"dy\" must be non-zero")
			}
			g, p, err := r.groundPoint(ctx, args)
			if err != nil {
				return Prepared{}, err
			}
			dir := "down"
			if dy < 0 {
				dir = "up"
			}
			if dy == 0 {
				dir = "right"
				if dx < 0 {
					dir = "left"
				}
			}
			detail := fmt.Sprintf("scroll dx=%d dy=%d at logical (%g, %g) on %s", dx, dy, p.X, p.Y, g.out)
			step := core.Step{
				Tool:   "scroll",
				Title:  pointTitle("Scrolling "+dir, argStr(args, "label"), p),
				Detail: stepDetail(detail, args),
				Target: &desktop.Point{X: p.X, Y: p.Y},
			}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				err := r.inject(ctx, &g, step.Target, core.PulseScroll, func(ctx context.Context) error {
					return r.passThrough(ctx, func() error { return r.deps.Input.Scroll(ctx, p, dx, dy) })
				})
				if err != nil {
					return mcp.CallResult{}, err
				}
				return textResult(fmt.Sprintf("Scrolled dx=%d dy=%d at pixel (%g, %g) of the %s screenshot.",
					dx, dy, argFloat(args, "x"), argFloat(args, "y"), g.out)), nil
			}}, nil
		},
	}
}

// keyTarget optionally grounds x,y so keyboard tools can also show where they act; absent
// coordinates mean no shot grounding and no pulse marker — but the call still carries the
// current generation so a Reset before the effect lands is rejected.
func (r *Registry) keyTarget(ctx context.Context, args map[string]any) (*ground, *desktop.Point, error) {
	_, hasX := args["x"]
	_, hasY := args["y"]
	_, hasOut := args["output"]
	if !hasX && !hasY {
		if hasOut {
			return nil, nil, errors.New("tools: \"output\" requires \"x\" and \"y\"")
		}
		return &ground{gen: r.generation()}, nil, nil
	}
	if !hasX || !hasY {
		return nil, nil, errors.New("tools: \"x\" and \"y\" must be given together")
	}
	g, p, err := r.groundPoint(ctx, args)
	if err != nil {
		return nil, nil, err
	}
	return &g, &p, nil
}

func typeTextDef() *toolDef {
	return &toolDef{
		name: "type_text",
		desc: "Type text exactly (any Unicode, newlines act as Enter) into the focused window. " +
			"Focus the right window first with focus_window or a click. Optional x,y mark where " +
			"the typing happens on the overlay.",
		args: append(append([]argSpec{
			{name: "text", typ: "string", required: true, desc: "The exact text to type"},
		}, targetArgs()...), metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, ctx context.Context, args map[string]any) (Prepared, error) {
			text := argStr(args, "text")
			if text == "" {
				return Prepared{}, errors.New("tools: type_text: \"text\" must not be empty")
			}
			// Text the desktop can't type is refused before the user is asked to approve it.
			if c, ok := r.deps.Input.(desktop.TextChecker); ok {
				if err := c.CheckText(text); err != nil {
					return Prepared{}, fmt.Errorf("tools: type_text: %w", err)
				}
			}
			g, p, err := r.keyTarget(ctx, args)
			if err != nil {
				return Prepared{}, err
			}
			title := "Typing " + quoted(text, 32)
			if l := argStr(args, "label"); l != "" {
				title = "Typing “" + oneLine(l) + "”"
			}
			step := core.Step{Tool: "type_text", Title: title, Detail: stepDetail(fmt.Sprintf("type %q", text), args), Target: p}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				err := r.inject(ctx, g, p, core.PulseType, func(ctx context.Context) error {
					return r.keyboardInput(ctx, runtime.GOOS == "windows", func() error { return r.deps.Input.Type(ctx, text) })
				})
				if err != nil {
					return mcp.CallResult{}, err
				}
				return textResult(fmt.Sprintf("Typed %d characters.", len([]rune(text)))), nil
			}}, nil
		},
	}
}

var keyNames = func() map[string]bool {
	m := map[string]bool{}
	for _, k := range []string{
		"ctrl", "shift", "alt", "super", "enter", "tab", "esc", "backspace", "delete", "space",
		"up", "down", "left", "right", "home", "end", "pageup", "pagedown", "insert",
	} {
		m[k] = true
	}
	for c := 'a'; c <= 'z'; c++ {
		m[string(c)] = true
	}
	for c := '0'; c <= '9'; c++ {
		m[string(c)] = true
	}
	for i := 1; i <= 12; i++ {
		m[fmt.Sprintf("f%d", i)] = true
	}
	return m
}()

func pressKeysDef() *toolDef {
	return &toolDef{
		name: "press_keys",
		desc: "Press a key chord in the focused window, e.g. [\"ctrl\",\"shift\",\"t\"], released in " +
			"reverse order. Key names: ctrl shift alt super enter tab esc backspace delete space " +
			"up down left right home end pageup pagedown insert f1..f12 a..z 0..9.",
		args: append(append([]argSpec{
			{name: "keys", typ: "array", items: "string", required: true, desc: "Key names to press together"},
		}, targetArgs()...), metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, ctx context.Context, args map[string]any) (Prepared, error) {
			keys := argStrs(args, "keys")
			if len(keys) == 0 {
				return Prepared{}, errors.New("tools: press_keys: \"keys\" must not be empty")
			}
			for _, k := range keys {
				if !keyNames[k] {
					return Prepared{}, fmt.Errorf("tools: press_keys: unknown key %q", k)
				}
			}
			g, p, err := r.keyTarget(ctx, args)
			if err != nil {
				return Prepared{}, err
			}
			chord := strings.Join(keys, "+")
			step := core.Step{Tool: "press_keys", Title: fmt.Sprintf("Pressing %s", chord), Detail: stepDetail("press "+chord, args), Target: p}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				err := r.inject(ctx, g, p, core.PulseType, func(ctx context.Context) error {
					return r.keyboardInput(ctx, runtime.GOOS == "windows", func() error { return r.deps.Input.Keys(ctx, keys) })
				})
				if err != nil {
					return mcp.CallResult{}, err
				}
				return textResult("Pressed " + chord + "."), nil
			}}, nil
		},
	}
}

// lineBreaks replaces every kind of line break with ⏎, for display only.
var lineBreaks = strings.NewReplacer(
	"\r\n", "⏎", "\n", "⏎", "\r", "⏎", "\v", "⏎", "\f", "⏎",
	"\u0085", "⏎", "\u2028", "⏎", "\u2029", "⏎",
)

// oneLine makes text fit a one-line step title: line breaks (CRLF counts once) show as ⏎. The
// text that is actually typed and the approval detail are never passed through it.
func oneLine(s string) string { return lineBreaks.Replace(s) }

// quoted shortens s for a one-line step title: line breaks first, so the cut counts what is shown.
func quoted(s string, max int) string {
	r := []rune(oneLine(s))
	s = string(r)
	if len(r) > max {
		s = string(r[:max-1]) + "…"
	}
	return "“" + s + "”"
}
