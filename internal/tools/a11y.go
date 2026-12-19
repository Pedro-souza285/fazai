package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

// a11ySnap is the retained metadata of the latest accessibility snapshot in the current
// conversation generation: enough to validate snapshot IDs, refs, actions, editability and
// logical bounds without re-querying AT-SPI, and to detect resets or newer snapshots.
type a11ySnap struct {
	id     string
	app    string
	window string
	pid    int
	nodes  map[int]desktop.A11yNode
	rev    uint64
}

// a11yGround is a prepared accessibility action's grounding: which snapshot revision, generation
// and element ref it was prepared against.
type a11yGround struct {
	id  string
	rev uint64
	gen uint64
	ref int
}

// beginA11yCapture checks the conversation generation and assigns a capture sequence number so
// a late-returning older snapshot cannot overwrite a newer one.
func (r *Registry) beginA11yCapture(gen uint64) (uint64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if gen != r.gen {
		return 0, errors.New("tools: conversation reset since this call was prepared; prepare again")
	}
	r.snapSeq++
	return r.snapSeq, nil
}

// recordA11ySnap validates and stores the latest accessibility snapshot under the registry lock.
// Canceled contexts, reset generations and late captures superseded by a newer capture are
// rejected without modifying the stored snapshot.
func (r *Registry) recordA11ySnap(ctx context.Context, gen, seq uint64, snap desktop.A11ySnapshot) error {
	if strings.TrimSpace(snap.ID) == "" {
		return errors.New("tools: elements: snapshot has empty id")
	}
	nodes := make(map[int]desktop.A11yNode, len(snap.Nodes))
	for _, n := range snap.Nodes {
		if n.Ref < 0 {
			return fmt.Errorf("tools: elements: negative element ref %d in snapshot %q", n.Ref, snap.ID)
		}
		if _, dup := nodes[n.Ref]; dup {
			return fmt.Errorf("tools: elements: duplicate element ref %d in snapshot %q", n.Ref, snap.ID)
		}
		cp := n
		cp.States = append([]string(nil), n.States...)
		cp.Actions = append([]string(nil), n.Actions...)
		nodes[n.Ref] = cp
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if gen != r.gen {
		return errors.New("tools: conversation reset during accessibility snapshot")
	}
	if seq < r.snapRec {
		return errors.New("tools: accessibility snapshot superseded by a newer capture")
	}
	r.snapRev++
	r.snapRec = seq
	r.snap = &a11ySnap{
		id:     snap.ID,
		app:    snap.App,
		window: snap.Window,
		pid:    snap.PID,
		nodes:  nodes,
		rev:    r.snapRev,
	}
	return nil
}

// groundA11y resolves (snapshot, ref) against the latest stored accessibility snapshot of the
// current generation.
func (r *Registry) groundA11y(tool, snapshotID string, ref int) (*a11ySnap, desktop.A11yNode, a11yGround, error) {
	if strings.TrimSpace(snapshotID) == "" {
		return nil, desktop.A11yNode{}, a11yGround{}, fmt.Errorf("tools: %s: \"snapshot\" must not be empty", tool)
	}
	r.mu.Lock()
	snap := r.snap
	gen := r.gen
	r.mu.Unlock()
	if snap == nil {
		return nil, desktop.A11yNode{}, a11yGround{}, errors.New("tools: no accessibility snapshot yet; call elements first")
	}
	if snap.id != snapshotID {
		return nil, desktop.A11yNode{}, a11yGround{}, fmt.Errorf("tools: %w (got %q, latest is %q)", desktop.ErrStaleSnapshot, snapshotID, snap.id)
	}
	node, ok := snap.nodes[ref]
	if !ok {
		return nil, desktop.A11yNode{}, a11yGround{}, fmt.Errorf("tools: no element ref %d in snapshot %q; call elements again", ref, snapshotID)
	}
	return snap, node, a11yGround{id: snap.id, rev: snap.rev, gen: gen, ref: ref}, nil
}

// verifyA11y confirms that a prepared accessibility call's generation, snapshot revision and
// element ref are still current at effect time.
func (r *Registry) verifyA11y(g a11yGround) error {
	r.mu.Lock()
	reset := g.gen != r.gen
	snap := r.snap
	r.mu.Unlock()
	if reset {
		return errors.New("tools: conversation reset since this call was prepared; prepare again")
	}
	if snap == nil || snap.rev != g.rev || snap.id != g.id {
		return fmt.Errorf("tools: %w (snapshot %q was superseded; call elements again)", desktop.ErrStaleSnapshot, g.id)
	}
	if _, ok := snap.nodes[g.ref]; !ok {
		return fmt.Errorf("tools: no element ref %d in snapshot %q; call elements again", g.ref, g.id)
	}
	return nil
}

// actA11y is the common effect path of accessibility action tools: verify the grounding before
// AND after the cancelable pre-input pulse/delay, then invoke the AT-SPI operation directly
// without touching virtual pointer/keyboard input.
func (r *Registry) actA11y(ctx context.Context, g a11yGround, target *desktop.Point, kind core.PulseKind, do func(ctx context.Context) error) error {
	if r.deps.A11y == nil {
		return errors.New("tools: accessibility is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.verifyA11y(g); err != nil {
		return err
	}
	if err := r.beforeInput(ctx, target, kind); err != nil {
		return err
	}
	if err := r.verifyA11y(g); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return do(ctx)
}

func elementsDef() *toolDef {
	return &toolDef{
		name: "elements",
		desc: "Inspect the accessibility tree of an application window (buttons, text fields, links, " +
			"etc.). Returns a snapshot id and numbered element refs with roles, names, values, " +
			"states, actions, hierarchy and desktop logical bounds (not screenshot image pixels). " +
			"Use the snapshot id and ref with click_element or set_text.",
		args: []argSpec{
			{name: "pid", typ: "integer", nonNegative: true, desc: "Application process id; omit or 0 for the focused window's application"},
			{name: "max_nodes", typ: "integer", nonNegative: true, desc: "Maximum number of elements to return; omit or 0 for the default"},
			{name: "filter", typ: "string", desc: "Optional case-insensitive substring filter on element name, role or value"},
		},
		prepare: prepareElements,
	}
}

func prepareElements(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
	if r.deps.A11y == nil {
		return Prepared{}, errors.New("tools: accessibility is unavailable")
	}
	q := desktop.A11yQuery{
		PID:      argInt(args, "pid"),
		MaxNodes: argInt(args, "max_nodes"),
		Filter:   argStr(args, "filter"),
	}
	title := "Inspecting UI elements"
	if q.Filter != "" {
		title = "Inspecting UI elements matching " + quoted(q.Filter, 32)
	}
	gen := r.generation()
	return Prepared{
		Step: core.Step{Tool: "elements", Title: title},
		Run: func(ctx context.Context) (mcp.CallResult, error) {
			if r.deps.A11y == nil {
				return mcp.CallResult{}, errors.New("tools: accessibility is unavailable")
			}
			if err := ctx.Err(); err != nil {
				return mcp.CallResult{}, err
			}
			seq, err := r.beginA11yCapture(gen)
			if err != nil {
				return mcp.CallResult{}, err
			}
			snap, err := r.deps.A11y.Snapshot(ctx, q)
			if err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: elements: %w", err)
			}
			if err := r.recordA11ySnap(ctx, gen, seq, snap); err != nil {
				return mcp.CallResult{}, err
			}
			return textResult(formatA11ySnapshot(snap)), nil
		},
	}, nil
}

func formatA11ySnapshot(snap desktop.A11ySnapshot) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Snapshot: %s\n", snap.ID)
	if snap.App != "" {
		fmt.Fprintf(&b, "App: %s\n", snap.App)
	}
	if snap.Window != "" {
		fmt.Fprintf(&b, "Window: %q\n", snap.Window)
	}
	if snap.PID > 0 {
		fmt.Fprintf(&b, "PID: %d\n", snap.PID)
	}
	if len(snap.Nodes) == 0 {
		b.WriteString("Elements: none.\n")
		return b.String()
	}
	b.WriteString("Elements (bounds are desktop logical coordinates, not screenshot image pixels):\n")
	for _, n := range snap.Nodes {
		fmt.Fprintf(&b, "- ref=%d parent=%d depth=%d role=%q", n.Ref, n.Parent, n.Depth, n.Role)
		if n.Name != "" {
			fmt.Fprintf(&b, " name=%q", n.Name)
		}
		if n.Value != "" {
			fmt.Fprintf(&b, " value=%q", n.Value)
		}
		if len(n.States) > 0 {
			fmt.Fprintf(&b, " states=[%s]", strings.Join(n.States, ", "))
		}
		if len(n.Actions) > 0 {
			fmt.Fprintf(&b, " actions=[%s]", strings.Join(n.Actions, ", "))
		}
		if validBounds(n.Bounds) {
			fmt.Fprintf(&b, " bounds=(%g,%g %gx%g)", n.Bounds.X, n.Bounds.Y, n.Bounds.W, n.Bounds.H)
		}
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "Use snapshot %q and an element ref with click_element or set_text. Do not pass logical bounds as screenshot pixels to pointer tools.\n", snap.ID)
	return b.String()
}

func clickElementDef() *toolDef {
	return &toolDef{
		name: "click_element",
		desc: "Perform an accessibility action on an element from the latest elements snapshot " +
			"(uses snapshot id and ref, not screenshot pixels). If action is omitted, picks the " +
			"element's default action (click/press/activate/jump/toggle).",
		args: append([]argSpec{
			{name: "snapshot", typ: "string", required: true, desc: "Snapshot id from the latest elements call"},
			{name: "ref", typ: "integer", required: true, nonNegative: true, desc: "Element ref from that snapshot"},
			{name: "action", typ: "string", desc: "Action name from the element's actions list; omit for its default action"},
		}, metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
			if r.deps.A11y == nil {
				return Prepared{}, errors.New("tools: accessibility is unavailable")
			}
			snap, node, g, err := r.groundA11y("click_element", argStr(args, "snapshot"), argInt(args, "ref"))
			if err != nil {
				return Prepared{}, err
			}
			action, err := resolveA11yAction(node, args)
			if err != nil {
				return Prepared{}, err
			}
			target := nodeTarget(node)
			display := elementDisplay(node, argStr(args, "label"))
			actual := fmt.Sprintf("action %q on %s", action, elementDesc(snap, node))
			if target != nil {
				actual += fmt.Sprintf(" at logical (%g, %g)", target.X, target.Y)
			}
			step := core.Step{
				Tool:   "click_element",
				Title:  actionTitle(action, display),
				Detail: stepDetail(actual, args),
				Target: copyPoint(target),
			}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				err := r.actA11y(ctx, g, target, core.PulseClick, func(ctx context.Context) error {
					if err := r.deps.A11y.Do(ctx, g.id, g.ref, action); err != nil {
						return fmt.Errorf("tools: click_element: %w", err)
					}
					return nil
				})
				if err != nil {
					return mcp.CallResult{}, err
				}
				return textResult(fmt.Sprintf("Performed %q on ref %d (%s).", action, node.Ref, nodeSummary(node))), nil
			}}, nil
		},
	}
}

func setTextDef() *toolDef {
	return &toolDef{
		name: "set_text",
		desc: "Replace the text of an editable element from the latest elements snapshot " +
			"(uses snapshot id and ref, not screenshot pixels).",
		args: append([]argSpec{
			{name: "snapshot", typ: "string", required: true, desc: "Snapshot id from the latest elements call"},
			{name: "ref", typ: "integer", required: true, nonNegative: true, desc: "Editable element ref from that snapshot"},
			{name: "text", typ: "string", required: true, desc: "Exact replacement text to set on the element"},
		}, metaArgs()...),
		mutates: true,
		prepare: func(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
			if r.deps.A11y == nil {
				return Prepared{}, errors.New("tools: accessibility is unavailable")
			}
			snap, node, g, err := r.groundA11y("set_text", argStr(args, "snapshot"), argInt(args, "ref"))
			if err != nil {
				return Prepared{}, err
			}
			if !hasState(node.States, "editable") {
				return Prepared{}, fmt.Errorf("tools: set_text: ref %d (%s) is not editable", node.Ref, nodeSummary(node))
			}
			text := argStr(args, "text")
			target := nodeTarget(node)
			display := elementDisplay(node, argStr(args, "label"))
			actual := fmt.Sprintf("set text %q on %s", text, elementDesc(snap, node))
			if target != nil {
				actual += fmt.Sprintf(" at logical (%g, %g)", target.X, target.Y)
			}
			step := core.Step{
				Tool:   "set_text",
				Title:  "Setting text in " + quoted(display, 40),
				Detail: stepDetail(actual, args),
				Target: copyPoint(target),
			}
			return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
				err := r.actA11y(ctx, g, target, core.PulseType, func(ctx context.Context) error {
					if err := r.deps.A11y.SetText(ctx, g.id, g.ref, text); err != nil {
						return fmt.Errorf("tools: set_text: %w", err)
					}
					return nil
				})
				if err != nil {
					return mcp.CallResult{}, err
				}
				return textResult(fmt.Sprintf("Set text (%d characters) on ref %d (%s).", len([]rune(text)), node.Ref, nodeSummary(node))), nil
			}}, nil
		},
	}
}

var defaultA11yActions = []string{"click", "press", "activate", "jump", "toggle"}

func resolveA11yAction(node desktop.A11yNode, args map[string]any) (string, error) {
	avail := make([]string, 0, len(node.Actions))
	for _, a := range node.Actions {
		if a != "" {
			avail = append(avail, a)
		}
	}
	if raw, ok := args["action"]; ok {
		act, _ := raw.(string)
		if strings.TrimSpace(act) == "" {
			return "", errors.New("tools: click_element: \"action\" must not be empty")
		}
		for _, a := range avail {
			if a == act {
				return act, nil
			}
		}
		if act == "focus" && hasState(node.States, "focusable") {
			return act, nil
		}
		if len(avail) == 0 {
			return "", fmt.Errorf("tools: click_element: ref %d has no available actions", node.Ref)
		}
		return "", fmt.Errorf("tools: click_element: action %q is not available on ref %d (available: %s)",
			act, node.Ref, strings.Join(avail, ", "))
	}
	if len(avail) == 0 {
		return "", fmt.Errorf("tools: click_element: ref %d has no available actions", node.Ref)
	}
	for _, pref := range defaultA11yActions {
		for _, a := range avail {
			if a == pref {
				return a, nil
			}
		}
	}
	return avail[0], nil
}

func validBounds(r desktop.Rect) bool {
	return finiteAll(r.X, r.Y, r.W, r.H) && r.W > 0 && r.H > 0 && r.Center().Finite()
}

func nodeTarget(n desktop.A11yNode) *desktop.Point {
	if !validBounds(n.Bounds) {
		return nil
	}
	c := n.Bounds.Center()
	return &c
}

func copyPoint(p *desktop.Point) *desktop.Point {
	if p == nil {
		return nil
	}
	cp := *p
	return &cp
}

func hasState(states []string, want string) bool {
	for _, s := range states {
		if s == want {
			return true
		}
	}
	return false
}

func elementDisplay(n desktop.A11yNode, label string) string {
	if label != "" {
		return label
	}
	if n.Name != "" {
		return n.Name
	}
	if n.Role != "" {
		return n.Role
	}
	return fmt.Sprintf("element %d", n.Ref)
}

func nodeSummary(n desktop.A11yNode) string {
	switch {
	case n.Role != "" && n.Name != "":
		return fmt.Sprintf("%s %q", n.Role, n.Name)
	case n.Role != "":
		return n.Role
	case n.Name != "":
		return fmt.Sprintf("%q", n.Name)
	default:
		return fmt.Sprintf("ref %d", n.Ref)
	}
}

func elementDesc(snap *a11ySnap, n desktop.A11yNode) string {
	var b strings.Builder
	fmt.Fprintf(&b, "ref %d", n.Ref)
	if n.Role != "" || n.Name != "" {
		fmt.Fprintf(&b, " (%s)", nodeSummary(n))
	}
	if snap.app != "" || snap.window != "" {
		b.WriteString(" in ")
		if snap.window != "" {
			fmt.Fprintf(&b, "%q", snap.window)
			if snap.app != "" {
				fmt.Fprintf(&b, " (%s)", snap.app)
			}
		} else {
			b.WriteString(snap.app)
		}
	}
	fmt.Fprintf(&b, " [snapshot %s]", snap.id)
	return b.String()
}

func actionTitle(action, display string) string {
	q := quoted(display, 40)
	switch action {
	case "click":
		return "Clicking " + q
	case "press":
		return "Pressing " + q
	case "activate":
		return "Activating " + q
	case "toggle":
		return "Toggling " + q
	default:
		return fmt.Sprintf("Running %s on %s", action, q)
	}
}
