package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/fake"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

// ordA11y wraps a desktop.A11y to record operation order alongside overlay pulses and capture
// exact A11yQuery arguments.
type ordA11y struct {
	inner   desktop.A11y
	r       *rec
	mu      sync.Mutex
	queries []desktop.A11yQuery
	doErr   error
	setErr  error
	snapFn  func(ctx context.Context, q desktop.A11yQuery) (desktop.A11ySnapshot, error)
}

func (a *ordA11y) Snapshot(ctx context.Context, q desktop.A11yQuery) (desktop.A11ySnapshot, error) {
	a.mu.Lock()
	a.queries = append(a.queries, q)
	fn := a.snapFn
	a.mu.Unlock()
	if a.r != nil {
		a.r.add("a11y snapshot")
	}
	if fn != nil {
		return fn(ctx, q)
	}
	return a.inner.Snapshot(ctx, q)
}

func (a *ordA11y) Do(ctx context.Context, snapshotID string, ref int, action string) error {
	a.mu.Lock()
	err := a.doErr
	a.mu.Unlock()
	if a.r != nil {
		a.r.add(fmt.Sprintf("a11y do %s %d %s", snapshotID, ref, action))
	}
	if err != nil {
		return err
	}
	return a.inner.Do(ctx, snapshotID, ref, action)
}

func (a *ordA11y) SetText(ctx context.Context, snapshotID string, ref int, text string) error {
	a.mu.Lock()
	err := a.setErr
	a.mu.Unlock()
	if a.r != nil {
		a.r.add(fmt.Sprintf("a11y set %s %d %q", snapshotID, ref, text))
	}
	if err != nil {
		return err
	}
	return a.inner.SetText(ctx, snapshotID, ref, text)
}

func (a *ordA11y) lastQuery() desktop.A11yQuery {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.queries[len(a.queries)-1]
}

type a11yDeps struct {
	reg  *Registry
	r    *rec
	ov   *recOverlay
	a11y *fake.A11y
	wrap *ordA11y
	in   *fake.Input
}

func newA11yDeps(t *testing.T) *a11yDeps {
	t.Helper()
	r := &rec{}
	fa := &fake.A11y{}
	wrap := &ordA11y{inner: fa, r: r}
	in := &fake.Input{}
	ov := &recOverlay{r: r}
	// Screen and Windows intentionally nil: a11y tools must never depend on screenshots or windows.
	reg, err := New(Dependencies{
		Input:   in,
		A11y:    wrap,
		Overlay: ov,
	})
	if err != nil {
		t.Fatal(err)
	}
	reg.delay = 0
	return &a11yDeps{reg: reg, r: r, ov: ov, a11y: fa, wrap: wrap, in: in}
}

func (d *a11yDeps) prepare(t *testing.T, name, args string) Prepared {
	t.Helper()
	p, err := d.reg.Prepare(context.Background(), name, json.RawMessage(args))
	if err != nil {
		t.Fatalf("Prepare %s %s: %v", name, args, err)
	}
	return p
}

func (d *a11yDeps) run(t *testing.T, name, args string) mcp.CallResult {
	t.Helper()
	p := d.prepare(t, name, args)
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatalf("Run %s %s: %v", name, args, err)
	}
	return res
}

func TestA11ySchemaAndDecoderConsistency(t *testing.T) {
	d := newA11yDeps(t)
	byName := map[string]mcp.Tool{}
	for _, tool := range d.reg.List() {
		byName[tool.Name] = tool
	}

	type schemaExpect struct {
		required    []string
		props       map[string]string // name -> type
		nonNegative []string
	}
	want := map[string]schemaExpect{
		"elements": {
			required:    nil,
			props:       map[string]string{"pid": "integer", "max_nodes": "integer", "filter": "string"},
			nonNegative: []string{"pid", "max_nodes"},
		},
		"click_element": {
			required:    []string{"snapshot", "ref"},
			props:       map[string]string{"snapshot": "string", "ref": "integer", "action": "string", "label": "string", "consequential": "boolean", "detail": "string"},
			nonNegative: []string{"ref"},
		},
		"set_text": {
			required:    []string{"snapshot", "ref", "text"},
			props:       map[string]string{"snapshot": "string", "ref": "integer", "text": "string", "label": "string", "consequential": "boolean", "detail": "string"},
			nonNegative: []string{"ref"},
		},
	}

	for name, exp := range want {
		tool, ok := byName[name]
		if !ok {
			t.Fatalf("missing tool %q in List()", name)
		}
		var s struct {
			Type                 string                    `json:"type"`
			AdditionalProperties bool                      `json:"additionalProperties"`
			Required             []string                  `json:"required"`
			Properties           map[string]map[string]any `json:"properties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &s); err != nil {
			t.Fatalf("%s schema unmarshal: %v", name, err)
		}
		if s.Type != "object" || s.AdditionalProperties {
			t.Fatalf("%s bad schema header: %+v", name, s)
		}
		if !slices.Equal(s.Required, exp.required) {
			t.Fatalf("%s required = %v, want %v", name, s.Required, exp.required)
		}
		if len(s.Properties) != len(exp.props) {
			t.Fatalf("%s properties = %v, want %v", name, s.Properties, exp.props)
		}
		for k, typ := range exp.props {
			p, ok := s.Properties[k]
			if !ok {
				t.Fatalf("%s missing property %q", name, k)
			}
			if p["type"] != typ {
				t.Fatalf("%s property %q type = %v, want %q", name, k, p["type"], typ)
			}
			if slices.Contains(exp.nonNegative, k) {
				if p["minimum"] != float64(0) {
					t.Fatalf("%s property %q minimum = %v, want 0", name, k, p["minimum"])
				}
			}
		}
	}

	// Capture a snapshot so validation errors come from decoding/arg rules, not missing snapshot.
	d.run(t, "elements", `{}`)

	badCases := []struct {
		tool string
		args string
	}{
		{"elements", `null`},
		{"elements", `{"pid":-1}`},
		{"elements", `{"pid":1.5}`},
		{"elements", `{"pid":2147483648}`},
		{"elements", `{"pid":"1001"}`},
		{"elements", `{"pid":null}`},
		{"elements", `{"max_nodes":-5}`},
		{"elements", `{"max_nodes":2.5}`},
		{"elements", `{"filter":123}`},
		{"elements", `{"bogus":true}`},
		{"click_element", `{}`},
		{"click_element", `{"snapshot":"snap-1"}`},
		{"click_element", `{"ref":2}`},
		{"click_element", `{"snapshot":"","ref":2}`},
		{"click_element", `{"snapshot":"   ","ref":2}`},
		{"click_element", `{"snapshot":"snap-1","ref":-1}`},
		{"click_element", `{"snapshot":"snap-1","ref":1.5}`},
		{"click_element", `{"snapshot":"snap-1","ref":2147483648}`},
		{"click_element", `{"snapshot":"snap-1","ref":2,"action":null}`},
		{"click_element", `{"snapshot":"snap-1","ref":2,"action":""}`},
		{"click_element", `{"snapshot":"snap-1","ref":2,"action":"   "}`},
		{"click_element", `{"snapshot":"snap-1","ref":2,"action":5}`},
		{"click_element", `{"snapshot":"snap-1","ref":2,"x":10,"y":10}`},
		{"set_text", `{}`},
		{"set_text", `{"snapshot":"snap-1","ref":1}`},
		{"set_text", `{"snapshot":"snap-1","ref":1,"text":null}`},
		{"set_text", `{"snapshot":"snap-1","ref":1,"text":42}`},
		{"set_text", `{"snapshot":"snap-1","ref":-1,"text":"hi"}`},
		{"set_text", `{"snapshot":"snap-1","ref":1,"text":"hi","extra":1}`},
	}
	for _, tc := range badCases {
		if _, err := d.reg.Prepare(context.Background(), tc.tool, json.RawMessage(tc.args)); err == nil {
			t.Errorf("%s %s: expected error, got nil", tc.tool, tc.args)
		}
	}
	if len(d.a11y.Log) != 0 {
		t.Fatalf("no a11y effects expected on invalid args, got %v", d.a11y.Log)
	}
	if len(d.in.Lines()) != 0 {
		t.Fatalf("no virtual input expected, got %v", d.in.Lines())
	}
}

func TestElementsSnapshotAndFiltering(t *testing.T) {
	d := newA11yDeps(t)

	// Full snapshot with explicit query fields forwarded accurately.
	res := d.run(t, "elements", `{"pid":1001,"max_nodes":50}`)
	q := d.wrap.lastQuery()
	if q.PID != 1001 || q.MaxNodes != 50 || q.Filter != "" {
		t.Fatalf("query = %+v, want PID=1001 MaxNodes=50 Filter=''", q)
	}
	text := res.Content[0].Text
	for _, want := range []string{
		"Snapshot: snap-1",
		"App: firefox",
		`Window: "fazai - GitHub"`,
		"PID: 1001",
		"desktop logical coordinates, not screenshot image pixels",
		`ref=0 parent=-1 depth=0 role="frame" name="fazai - GitHub" bounds=(0,0 1536x960)`,
		`ref=1 parent=0 depth=1 role="entry" name="Search" states=[editable, focusable] actions=[activate] bounds=(400,20 300x32)`,
		`ref=2 parent=0 depth=1 role="push button" name="Star" actions=[click] bounds=(1100,230 90x32)`,
		`ref=3 parent=0 depth=1 role="link" name="Issues" actions=[jump] bounds=(300,300 60x20)`,
		`Do not pass logical bounds as screenshot pixels`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("elements output missing %q:\n%s", want, text)
		}
	}

	// Filtered snapshot: fake.A11y filters to frame (0) + Star button (2).
	p := d.prepare(t, "elements", `{"filter":"star"}`)
	if !strings.Contains(p.Step.Title, "star") {
		t.Fatalf("filtered step title %q should mention filter", p.Step.Title)
	}
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := d.wrap.lastQuery(); got.Filter != "star" {
		t.Fatalf("filter query = %+v", got)
	}
	text = res.Content[0].Text
	if !strings.Contains(text, "Snapshot: snap-2") || !strings.Contains(text, `name="Star"`) {
		t.Fatalf("unexpected filtered snapshot:\n%s", text)
	}
	if strings.Contains(text, `name="Search"`) || strings.Contains(text, `name="Issues"`) {
		t.Fatalf("filtered snapshot should exclude non-matching nodes:\n%s", text)
	}
	// Ref 1 was filtered out of snap-2 and must be rejected as unknown.
	if _, err := d.reg.Prepare(context.Background(), "set_text",
		json.RawMessage(`{"snapshot":"snap-2","ref":1,"text":"hi"}`)); err == nil {
		t.Fatal("filtered-out ref 1 must be rejected")
	}

	// Node with Value and missing bounds: Value is included, bounds omitted.
	d.wrap.snapFn = func(_ context.Context, _ desktop.A11yQuery) (desktop.A11ySnapshot, error) {
		return desktop.A11ySnapshot{
			ID: "snap-custom", App: "gedit", Window: "notes.txt", PID: 2002,
			Nodes: []desktop.A11yNode{
				{Ref: 7, Parent: -1, Depth: 0, Role: "entry", Name: "Body", Value: "draft text", States: []string{"editable"}},
			},
		}, nil
	}
	res = d.run(t, "elements", `{}`)
	text = res.Content[0].Text
	if !strings.Contains(text, `value="draft text"`) {
		t.Fatalf("missing node value:\n%s", text)
	}
	if strings.Contains(text, "bounds=(") {
		t.Fatalf("empty bounds must be omitted:\n%s", text)
	}
}

func TestClickElementAndSetTextExactFakeLog(t *testing.T) {
	d := newA11yDeps(t)
	d.reg.delay = time.Millisecond
	d.run(t, "elements", `{}`)

	// Explicit action with known bounds: pulse before Do, exact logical center (1145, 246).
	p := d.prepare(t, "click_element", `{"snapshot":"snap-1","ref":2,"action":"click"}`)
	if p.Step.Target == nil || p.Step.Target.X != 1145 || p.Step.Target.Y != 246 {
		t.Fatalf("click_element target = %+v, want (1145, 246)", p.Step.Target)
	}
	if p.Step.Title != "Clicking “Star”" {
		t.Fatalf("title = %q", p.Step.Title)
	}
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Omitted action picks default ("jump" for link ref 3).
	p = d.prepare(t, "click_element", `{"snapshot":"snap-1","ref":3}`)
	if p.Step.Target == nil || p.Step.Target.X != 330 || p.Step.Target.Y != 310 {
		t.Fatalf("link target = %+v, want (330, 310)", p.Step.Target)
	}
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Focus action allowed on focusable entry ref 1.
	if _, err := d.prepare(t, "click_element", `{"snapshot":"snap-1","ref":1,"action":"focus"}`).Run(context.Background()); err != nil {
		t.Fatal(err)
	}

	// SetText on editable entry ref 1: pulse type at logical center (550, 36).
	p = d.prepare(t, "set_text", `{"snapshot":"snap-1","ref":1,"text":"fazai"}`)
	if p.Step.Target == nil || p.Step.Target.X != 550 || p.Step.Target.Y != 36 {
		t.Fatalf("set_text target = %+v, want (550, 36)", p.Step.Target)
	}
	if p.Step.Title != "Setting text in “Search”" {
		t.Fatalf("set_text title = %q", p.Step.Title)
	}
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Clearing text with empty string is permitted on set_text.
	if _, err := d.prepare(t, "set_text", `{"snapshot":"snap-1","ref":1,"text":""}`).Run(context.Background()); err != nil {
		t.Fatal(err)
	}

	wantLog := []string{
		"do 2 click",
		"do 3 jump",
		"do 1 focus",
		`set 1 "fazai"`,
		`set 1 ""`,
	}
	if !slices.Equal(d.a11y.Log, wantLog) {
		t.Fatalf("fake.A11y.Log = %v, want %v", d.a11y.Log, wantLog)
	}
	if got := d.a11y.Texts[1]; got != "" {
		t.Fatalf("fake.A11y.Texts[1] = %q, want empty", got)
	}
	// Verify ordering: pulse preceded every a11y action.
	wantOrd := []string{
		"a11y snapshot",
		"pulse click 1145,246",
		"a11y do snap-1 2 click",
		"pulse click 330,310",
		"a11y do snap-1 3 jump",
		"pulse click 550,36",
		"a11y do snap-1 1 focus",
		"pulse type 550,36",
		`a11y set snap-1 1 "fazai"`,
		"pulse type 550,36",
		`a11y set snap-1 1 ""`,
	}
	if !slices.Equal(d.r.lines(), wantOrd) {
		t.Fatalf("event order = %v, want %v", d.r.lines(), wantOrd)
	}
	// Zero hidden direct virtual input.
	if len(d.in.Lines()) != 0 {
		t.Fatalf("no virtual input expected, got %v", d.in.Lines())
	}
}

func TestA11yDefaultActionPreference(t *testing.T) {
	d := newA11yDeps(t)
	d.wrap.snapFn = func(_ context.Context, _ desktop.A11yQuery) (desktop.A11ySnapshot, error) {
		return desktop.A11ySnapshot{
			ID: "snap-multi", App: "app", Window: "win", PID: 1,
			Nodes: []desktop.A11yNode{
				{Ref: 1, Parent: -1, Role: "push button", Name: "OK", Actions: []string{"press", "click"}},
				{Ref: 2, Parent: -1, Role: "menu item", Name: "More", Actions: []string{"expand", "collapse"}},
				{Ref: 3, Parent: -1, Role: "push button", Name: "Trash", Actions: []string{"delete"}},
				{Ref: 4, Parent: -1, Role: "check box", Name: "Accept", Actions: []string{"toggle"}},
			},
		}, nil
	}
	d.run(t, "elements", `{}`)
	var got []string
	d.wrap.doErr = nil
	d.wrap.inner = &customA11y{onDo: func(id string, ref int, action string) error {
		got = append(got, fmt.Sprintf("%s:%d:%s", id, ref, action))
		return nil
	}}
	// Recognised defaults succeed when action is omitted.
	d.run(t, "click_element", `{"snapshot":"snap-multi","ref":1}`)
	d.run(t, "click_element", `{"snapshot":"snap-multi","ref":4}`)

	// Unrecognised or destructive actions must NEVER be chosen as an implicit default.
	for _, tc := range []struct {
		ref  int
		want string
	}{
		{2, "no default action"},
		{3, "no default action"},
	} {
		args := fmt.Sprintf(`{"snapshot":"snap-multi","ref":%d}`, tc.ref)
		if _, err := d.reg.Prepare(context.Background(), "click_element", json.RawMessage(args)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("omitted action on ref %d: got err %v, want %q", tc.ref, err, tc.want)
		}
	}

	// Explicit action still works for non-default actions.
	d.run(t, "click_element", `{"snapshot":"snap-multi","ref":2,"action":"expand"}`)

	want := []string{"snap-multi:1:click", "snap-multi:4:toggle", "snap-multi:2:expand"}
	if !slices.Equal(got, want) {
		t.Fatalf("actions = %v, want %v", got, want)
	}
}

type customA11y struct {
	onSnap func(ctx context.Context, q desktop.A11yQuery) (desktop.A11ySnapshot, error)
	onDo   func(id string, ref int, action string) error
	onSet  func(id string, ref int, text string) error
}

func (c *customA11y) Snapshot(ctx context.Context, q desktop.A11yQuery) (desktop.A11ySnapshot, error) {
	if c.onSnap != nil {
		return c.onSnap(ctx, q)
	}
	return desktop.A11ySnapshot{}, nil
}
func (c *customA11y) Do(_ context.Context, id string, ref int, action string) error {
	if c.onDo != nil {
		return c.onDo(id, ref, action)
	}
	return nil
}
func (c *customA11y) SetText(_ context.Context, id string, ref int, text string) error {
	if c.onSet != nil {
		return c.onSet(id, ref, text)
	}
	return nil
}

func TestA11yUnknownRefsAndInvalidActionsRejected(t *testing.T) {
	d := newA11yDeps(t)

	// Before any snapshot.
	if _, err := d.reg.Prepare(context.Background(), "click_element",
		json.RawMessage(`{"snapshot":"snap-1","ref":2}`)); err == nil || !strings.Contains(err.Error(), "elements") {
		t.Fatalf("want missing-snapshot error, got %v", err)
	}
	if _, err := d.reg.Prepare(context.Background(), "set_text",
		json.RawMessage(`{"snapshot":"snap-1","ref":1,"text":"hi"}`)); err == nil || !strings.Contains(err.Error(), "elements") {
		t.Fatalf("want missing-snapshot error, got %v", err)
	}

	d.run(t, "elements", `{}`)

	rejects := []struct {
		tool string
		args string
		want string
	}{
		{"click_element", `{"snapshot":"snap-1","ref":99}`, "no element ref 99"},
		{"set_text", `{"snapshot":"snap-1","ref":99,"text":"x"}`, "no element ref 99"},
		{"click_element", `{"snapshot":"snap-1","ref":0}`, "no available actions"},
		{"click_element", `{"snapshot":"snap-1","ref":0,"action":"click"}`, "no available actions"},
		{"click_element", `{"snapshot":"snap-1","ref":0,"action":"focus"}`, "no available actions"},
		{"click_element", `{"snapshot":"snap-1","ref":2,"action":"bogus"}`, "not available"},
		{"click_element", `{"snapshot":"snap-1","ref":2,"action":"focus"}`, "not available"},
		{"click_element", `{"snapshot":"snap-1","ref":1,"action":"click"}`, "not available"},
		{"set_text", `{"snapshot":"snap-1","ref":2,"text":"nope"}`, "not editable"},
		{"set_text", `{"snapshot":"snap-1","ref":0,"text":"nope"}`, "not editable"},
	}
	for _, tc := range rejects {
		_, err := d.reg.Prepare(context.Background(), tc.tool, json.RawMessage(tc.args))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %s: got err %v, want substring %q", tc.tool, tc.args, err, tc.want)
		}
	}
	if len(d.a11y.Log) != 0 {
		t.Fatalf("no a11y effects expected, got %v", d.a11y.Log)
	}
	for _, l := range d.r.lines() {
		if strings.HasPrefix(l, "pulse") {
			t.Fatalf("no pulse expected on rejected prepares: %v", d.r.lines())
		}
	}
}

func TestA11yDisabledStateRejected(t *testing.T) {
	d := newA11yDeps(t)
	var acted []string
	d.wrap.inner = &customA11y{
		onDo: func(id string, ref int, action string) error {
			acted = append(acted, fmt.Sprintf("do:%d:%s", ref, action))
			return nil
		},
		onSet: func(id string, ref int, text string) error {
			acted = append(acted, fmt.Sprintf("set:%d:%s", ref, text))
			return nil
		},
	}
	d.wrap.snapFn = func(_ context.Context, _ desktop.A11yQuery) (desktop.A11ySnapshot, error) {
		return desktop.A11ySnapshot{
			ID: "snap-dis", App: "app", Window: "win", PID: 42,
			Nodes: []desktop.A11yNode{
				{Ref: 1, Parent: -1, Role: "push button", Name: "Submit", States: []string{"disabled", "focusable"}, Actions: []string{"click"}, Bounds: desktop.Rect{X: 10, Y: 10, W: 80, H: 30}},
				{Ref: 2, Parent: -1, Role: "entry", Name: "Locked", States: []string{"editable", "disabled"}, Actions: []string{"activate"}, Bounds: desktop.Rect{X: 10, Y: 50, W: 200, H: 30}},
			},
		}, nil
	}
	d.run(t, "elements", `{}`)

	for _, tc := range []struct {
		tool string
		args string
	}{
		{"click_element", `{"snapshot":"snap-dis","ref":1}`},
		{"click_element", `{"snapshot":"snap-dis","ref":1,"action":"click"}`},
		{"click_element", `{"snapshot":"snap-dis","ref":1,"action":"focus"}`},
		{"set_text", `{"snapshot":"snap-dis","ref":2,"text":"override"}`},
	} {
		_, err := d.reg.Prepare(context.Background(), tc.tool, json.RawMessage(tc.args))
		if err == nil || !strings.Contains(err.Error(), "disabled") {
			t.Errorf("%s %s: got err %v, want disabled error", tc.tool, tc.args, err)
		}
	}
	if len(acted) != 0 {
		t.Fatalf("disabled element must not execute actions, got %v", acted)
	}
	for _, l := range d.r.lines() {
		if strings.HasPrefix(l, "pulse") {
			t.Fatalf("disabled element must not pulse: %v", d.r.lines())
		}
	}
}

func TestA11yReadOnlyEditableRejectedBeforeAnyEffect(t *testing.T) {
	d := newA11yDeps(t)
	var acted []string
	d.wrap.inner = &customA11y{
		onSet: func(id string, ref int, text string) error {
			acted = append(acted, fmt.Sprintf("set:%d:%s", ref, text))
			return nil
		},
	}
	d.wrap.snapFn = func(_ context.Context, _ desktop.A11yQuery) (desktop.A11ySnapshot, error) {
		return desktop.A11ySnapshot{
			ID: "snap-ro", App: "app", Window: "win", PID: 42,
			Nodes: []desktop.A11yNode{
				{Ref: 1, Parent: -1, Role: "entry", Name: "Locked", States: []string{"editable", "read-only"}, Bounds: desktop.Rect{X: 10, Y: 10, W: 200, H: 30}},
			},
		}, nil
	}
	d.run(t, "elements", `{}`)
	_, err := d.reg.Prepare(context.Background(), "set_text", json.RawMessage(`{"snapshot":"snap-ro","ref":1,"text":"x"}`))
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("got err %v, want a read-only error", err)
	}
	if len(acted) != 0 {
		t.Fatalf("a read-only element must not be written: %v", acted)
	}
	for _, l := range d.r.lines() {
		if strings.HasPrefix(l, "pulse") {
			t.Fatalf("a read-only element must not pulse: %v", d.r.lines())
		}
	}
}

func TestA11yStaleSupersededAndResetRejected(t *testing.T) {
	t.Run("stale snapshot id at Prepare", func(t *testing.T) {
		d := newA11yDeps(t)
		d.run(t, "elements", `{}`) // snap-1
		d.run(t, "elements", `{}`) // snap-2
		_, err := d.reg.Prepare(context.Background(), "click_element", json.RawMessage(`{"snapshot":"snap-1","ref":2}`))
		if !errors.Is(err, desktop.ErrStaleSnapshot) {
			t.Fatalf("want ErrStaleSnapshot, got %v", err)
		}
		_, err = d.reg.Prepare(context.Background(), "set_text", json.RawMessage(`{"snapshot":"snap-1","ref":1,"text":"x"}`))
		if !errors.Is(err, desktop.ErrStaleSnapshot) {
			t.Fatalf("want ErrStaleSnapshot, got %v", err)
		}
		if len(d.a11y.Log) != 0 {
			t.Fatalf("no effects expected: %v", d.a11y.Log)
		}
	})

	t.Run("superseded between Prepare and Run", func(t *testing.T) {
		d := newA11yDeps(t)
		d.run(t, "elements", `{}`) // snap-1
		pc := d.prepare(t, "click_element", `{"snapshot":"snap-1","ref":2}`)
		ps := d.prepare(t, "set_text", `{"snapshot":"snap-1","ref":1,"text":"x"}`)
		d.run(t, "elements", `{}`) // snap-2 supersedes snap-1
		if _, err := pc.Run(context.Background()); !errors.Is(err, desktop.ErrStaleSnapshot) {
			t.Fatalf("click_element want ErrStaleSnapshot, got %v", err)
		}
		if _, err := ps.Run(context.Background()); !errors.Is(err, desktop.ErrStaleSnapshot) {
			t.Fatalf("set_text want ErrStaleSnapshot, got %v", err)
		}
		if len(d.a11y.Log) != 0 {
			t.Fatalf("no effects expected: %v", d.a11y.Log)
		}
		for _, l := range d.r.lines() {
			if strings.HasPrefix(l, "pulse") {
				t.Fatalf("no pulse expected for pre-superseded call: %v", d.r.lines())
			}
		}
	})

	t.Run("superseded during pulse delay stops Do and SetText", func(t *testing.T) {
		d := newA11yDeps(t)
		d.reg.delay = 20 * time.Millisecond
		d.run(t, "elements", `{}`) // snap-1
		pc := d.prepare(t, "click_element", `{"snapshot":"snap-1","ref":2}`)
		pulsedClick := false
		d.ov.onPulse = func() {
			pulsedClick = true
			d.run(t, "elements", `{}`) // snap-2 lands during pulse delay
		}
		if _, err := pc.Run(context.Background()); !errors.Is(err, desktop.ErrStaleSnapshot) {
			t.Fatalf("click_element want ErrStaleSnapshot after mid-delay snapshot, got %v", err)
		}
		if !pulsedClick {
			t.Fatal("click_element test did not reach pulse delay")
		}
		d.ov.onPulse = nil
		ps := d.prepare(t, "set_text", `{"snapshot":"snap-2","ref":1,"text":"hi"}`)
		pulsedSet := false
		d.ov.onPulse = func() {
			pulsedSet = true
			d.run(t, "elements", `{}`) // snap-3 lands during pulse delay
		}
		if _, err := ps.Run(context.Background()); !errors.Is(err, desktop.ErrStaleSnapshot) {
			t.Fatalf("set_text want ErrStaleSnapshot after mid-delay snapshot, got %v", err)
		}
		if !pulsedSet {
			t.Fatal("set_text test did not reach pulse delay")
		}
		if len(d.a11y.Log) != 0 {
			t.Fatalf("no effects expected after mid-delay superseding: %v", d.a11y.Log)
		}
	})

	t.Run("reset clears snapshot and stops prepared calls", func(t *testing.T) {
		d := newA11yDeps(t)
		d.run(t, "elements", `{}`)
		pe := d.prepare(t, "elements", `{}`)
		pc := d.prepare(t, "click_element", `{"snapshot":"snap-1","ref":2}`)
		ps := d.prepare(t, "set_text", `{"snapshot":"snap-1","ref":1,"text":"hi"}`)
		d.reg.Reset()

		if _, err := pe.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "reset") {
			t.Fatalf("elements prepared before reset: got %v", err)
		}
		if _, err := pc.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "reset") {
			t.Fatalf("click_element prepared before reset: got %v", err)
		}
		if _, err := ps.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "reset") {
			t.Fatalf("set_text prepared before reset: got %v", err)
		}
		if _, err := d.reg.Prepare(context.Background(), "click_element",
			json.RawMessage(`{"snapshot":"snap-1","ref":2}`)); err == nil || !strings.Contains(err.Error(), "elements") {
			t.Fatalf("after reset snapshot must be cleared, got %v", err)
		}
		if len(d.a11y.Log) != 0 {
			t.Fatalf("no effects expected after reset: %v", d.a11y.Log)
		}
		if len(d.wrap.queries) != 1 {
			t.Fatalf("stale prepared elements must not call Snapshot again, calls=%d", len(d.wrap.queries))
		}
	})

	t.Run("reset during pulse delay stops Do", func(t *testing.T) {
		d := newA11yDeps(t)
		d.reg.delay = 20 * time.Millisecond
		d.run(t, "elements", `{}`)
		pc := d.prepare(t, "click_element", `{"snapshot":"snap-1","ref":2}`)
		pulsed := false
		d.ov.onPulse = func() {
			pulsed = true
			d.reg.Reset()
		}
		if _, err := pc.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "reset") {
			t.Fatalf("want reset error after mid-delay reset, got %v", err)
		}
		if !pulsed {
			t.Fatal("reset test did not reach pulse delay")
		}
		if len(d.a11y.Log) != 0 {
			t.Fatalf("no effects expected after mid-delay reset: %v", d.a11y.Log)
		}
	})

	t.Run("backend ErrStaleSnapshot preserved", func(t *testing.T) {
		d := newA11yDeps(t)
		d.run(t, "elements", `{}`)
		d.wrap.doErr = desktop.ErrStaleSnapshot
		d.wrap.setErr = desktop.ErrStaleSnapshot
		if _, err := d.prepare(t, "click_element", `{"snapshot":"snap-1","ref":2}`).Run(context.Background()); !errors.Is(err, desktop.ErrStaleSnapshot) {
			t.Fatalf("want wrapped ErrStaleSnapshot, got %v", err)
		}
		if _, err := d.prepare(t, "set_text", `{"snapshot":"snap-1","ref":1,"text":"x"}`).Run(context.Background()); !errors.Is(err, desktop.ErrStaleSnapshot) {
			t.Fatalf("want wrapped ErrStaleSnapshot, got %v", err)
		}
	})
}

func TestA11yLateAndCanceledCapturesDoNotCorruptState(t *testing.T) {
	t.Run("reset during blocked Snapshot does not populate", func(t *testing.T) {
		d := newA11yDeps(t)
		ready := make(chan struct{})
		gate := make(chan struct{})
		d.wrap.snapFn = func(ctx context.Context, q desktop.A11yQuery) (desktop.A11ySnapshot, error) {
			close(ready)
			<-gate
			return d.a11y.Snapshot(ctx, q)
		}
		p := d.prepare(t, "elements", `{}`)
		done := make(chan error, 1)
		go func() {
			_, err := p.Run(context.Background())
			done <- err
		}()
		<-ready
		d.reg.Reset()
		close(gate)
		if err := <-done; err == nil || !strings.Contains(err.Error(), "reset") {
			t.Fatalf("want reset error for late capture, got %v", err)
		}
		if _, err := d.reg.Prepare(context.Background(), "click_element",
			json.RawMessage(`{"snapshot":"snap-1","ref":2}`)); err == nil {
			t.Fatal("late capture after reset must not populate snapshot")
		}
	})

	t.Run("cancel during noncooperative Snapshot does not populate", func(t *testing.T) {
		d := newA11yDeps(t)
		ready := make(chan struct{})
		gate := make(chan struct{})
		d.wrap.snapFn = func(_ context.Context, q desktop.A11yQuery) (desktop.A11ySnapshot, error) {
			close(ready)
			<-gate
			// Intentionally ignores ctx to verify post-Snapshot ctx check.
			return d.a11y.Snapshot(context.Background(), q)
		}
		ctx, cancel := context.WithCancel(context.Background())
		p := d.prepare(t, "elements", `{}`)
		type out struct {
			res mcp.CallResult
			err error
		}
		done := make(chan out, 1)
		go func() {
			res, err := p.Run(ctx)
			done <- out{res, err}
		}()
		<-ready
		cancel()
		close(gate)
		o := <-done
		if !errors.Is(o.err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", o.err)
		}
		if len(o.res.Content) != 0 {
			t.Fatalf("canceled capture must return empty content, got %+v", o.res)
		}
		if _, err := d.reg.Prepare(context.Background(), "click_element",
			json.RawMessage(`{"snapshot":"snap-1","ref":2}`)); err == nil {
			t.Fatal("canceled capture must not populate snapshot")
		}
	})

	t.Run("late overlapping capture cannot overwrite newer snapshot", func(t *testing.T) {
		d := newA11yDeps(t)
		firstReady := make(chan struct{})
		firstGate := make(chan struct{})
		var calls int
		var mu sync.Mutex
		d.wrap.snapFn = func(ctx context.Context, q desktop.A11yQuery) (desktop.A11ySnapshot, error) {
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			if n == 1 {
				snap, err := d.a11y.Snapshot(ctx, q) // snap-1
				close(firstReady)
				<-firstGate
				return snap, err
			}
			return d.a11y.Snapshot(ctx, q) // snap-2
		}

		p1 := d.prepare(t, "elements", `{}`)
		done1 := make(chan error, 1)
		go func() {
			_, err := p1.Run(context.Background())
			done1 <- err
		}()
		<-firstReady

		// Second capture starts and finishes while first is still blocked.
		res2 := d.run(t, "elements", `{}`)
		if !strings.Contains(res2.Content[0].Text, "Snapshot: snap-2") {
			t.Fatalf("expected snap-2, got:\n%s", res2.Content[0].Text)
		}

		// Now let the older first capture finish late.
		close(firstGate)
		if err := <-done1; err == nil || !strings.Contains(err.Error(), "superseded") {
			t.Fatalf("late older capture must fail as superseded, got %v", err)
		}
		// snap-2 must still be active and usable, while snap-1 must be rejected as stale.
		if _, err := d.reg.Prepare(context.Background(), "click_element",
			json.RawMessage(`{"snapshot":"snap-1","ref":2}`)); !errors.Is(err, desktop.ErrStaleSnapshot) {
			t.Fatalf("snap-1 must be stale, got %v", err)
		}
		if _, err := d.prepare(t, "click_element", `{"snapshot":"snap-2","ref":2}`).Run(context.Background()); err != nil {
			t.Fatalf("snap-2 should remain valid: %v", err)
		}
	})

	t.Run("older capture finishing while newer capture is in-flight cannot commit", func(t *testing.T) {
		d := newA11yDeps(t)
		firstReady := make(chan struct{})
		firstGate := make(chan struct{})
		secondReady := make(chan struct{})
		secondGate := make(chan struct{})
		var calls int
		var mu sync.Mutex
		d.wrap.snapFn = func(ctx context.Context, q desktop.A11yQuery) (desktop.A11ySnapshot, error) {
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			snap, err := d.a11y.Snapshot(ctx, q)
			if n == 1 {
				close(firstReady)
				<-firstGate
				return snap, err
			}
			close(secondReady)
			<-secondGate
			return snap, err
		}

		p1 := d.prepare(t, "elements", `{}`)
		done1 := make(chan error, 1)
		go func() {
			_, err := p1.Run(context.Background())
			done1 <- err
		}()
		<-firstReady

		// Start capture 2 and wait until it is actively in-flight in Snapshot.
		p2 := d.prepare(t, "elements", `{}`)
		done2 := make(chan error, 1)
		go func() {
			_, err := p2.Run(context.Background())
			done2 <- err
		}()
		<-secondReady

		// Unblock older capture 1 BEFORE capture 2 finishes.
		close(firstGate)
		if err := <-done1; err == nil || !strings.Contains(err.Error(), "superseded") {
			t.Fatalf("older capture finishing while newer is in-flight must fail as superseded, got %v", err)
		}
		// Registry must NOT have snap-1 stored.
		if _, err := d.reg.Prepare(context.Background(), "click_element",
			json.RawMessage(`{"snapshot":"snap-1","ref":2}`)); err == nil {
			t.Fatal("superseded snap-1 must not be committed while newer capture is in-flight")
		}

		// Now let newer capture 2 finish; it must succeed and commit snap-2.
		close(secondGate)
		if err := <-done2; err != nil {
			t.Fatalf("newer capture should succeed, got %v", err)
		}
		if _, err := d.prepare(t, "click_element", `{"snapshot":"snap-2","ref":2}`).Run(context.Background()); err != nil {
			t.Fatalf("snap-2 should be active after newer capture completes: %v", err)
		}
	})

	t.Run("malformed snapshots rejected without clobbering good snapshot", func(t *testing.T) {
		d := newA11yDeps(t)
		d.run(t, "elements", `{}`) // snap-1

		d.wrap.snapFn = func(_ context.Context, _ desktop.A11yQuery) (desktop.A11ySnapshot, error) {
			return desktop.A11ySnapshot{ID: "", Nodes: nil}, nil
		}
		if _, err := d.prepare(t, "elements", `{}`).Run(context.Background()); err == nil {
			t.Fatal("empty snapshot id must fail")
		}

		d.wrap.snapFn = func(_ context.Context, _ desktop.A11yQuery) (desktop.A11ySnapshot, error) {
			return desktop.A11ySnapshot{
				ID: "snap-dup",
				Nodes: []desktop.A11yNode{
					{Ref: 1, Role: "push button", Actions: []string{"click"}},
					{Ref: 1, Role: "push button", Actions: []string{"click"}},
				},
			}, nil
		}
		if _, err := d.prepare(t, "elements", `{}`).Run(context.Background()); err == nil {
			t.Fatal("duplicate node refs must fail")
		}

		for _, bad := range []desktop.A11ySnapshot{
			{ID: "snap-neg-ref", Nodes: []desktop.A11yNode{{Ref: -1, Parent: -1, Role: "push button", Actions: []string{"click"}}}},
			{ID: "snap-neg-parent", Nodes: []desktop.A11yNode{{Ref: 1, Parent: -2, Role: "push button", Actions: []string{"click"}}}},
			{ID: "snap-neg-depth", Nodes: []desktop.A11yNode{{Ref: 1, Parent: -1, Depth: -1, Role: "push button", Actions: []string{"click"}}}},
		} {
			d.wrap.snapFn = func(_ context.Context, _ desktop.A11yQuery) (desktop.A11ySnapshot, error) {
				return bad, nil
			}
			if _, err := d.prepare(t, "elements", `{}`).Run(context.Background()); err == nil {
				t.Fatalf("malformed snapshot %s must fail", bad.ID)
			}
		}

		// Previous good snapshot snap-1 remains intact.
		if _, err := d.prepare(t, "click_element", `{"snapshot":"snap-1","ref":2}`).Run(context.Background()); err != nil {
			t.Fatalf("good snapshot should remain intact: %v", err)
		}
	})
}

func TestA11yMissingAndKnownBoundsPulseAndCancel(t *testing.T) {
	t.Run("missing and invalid bounds omit Target and skip Pulse", func(t *testing.T) {
		d := newA11yDeps(t)
		d.reg.delay = time.Millisecond
		var acted []string
		d.wrap.inner = &customA11y{
			onDo: func(id string, ref int, action string) error {
				acted = append(acted, fmt.Sprintf("do:%s:%d:%s", id, ref, action))
				return nil
			},
			onSet: func(id string, ref int, text string) error {
				acted = append(acted, fmt.Sprintf("set:%s:%d:%s", id, ref, text))
				return nil
			},
		}
		d.wrap.snapFn = func(_ context.Context, _ desktop.A11yQuery) (desktop.A11ySnapshot, error) {
			return desktop.A11ySnapshot{
				ID: "snap-nb", App: "app", Window: "win", PID: 10,
				Nodes: []desktop.A11yNode{
					{Ref: 1, Parent: -1, Role: "push button", Name: "NoBounds", Actions: []string{"click"}},
					{Ref: 2, Parent: -1, Role: "entry", Name: "BadBounds", States: []string{"editable"}, Bounds: desktop.Rect{X: math.NaN(), Y: 10, W: 50, H: 20}},
					{Ref: 3, Parent: -1, Role: "push button", Name: "NegOrigin", Actions: []string{"click"}, Bounds: desktop.Rect{X: -100.5, Y: -26, W: 80, H: 20}},
					{Ref: 4, Parent: -1, Role: "push button", Name: "InfBounds", Actions: []string{"click"}, Bounds: desktop.Rect{X: 0, Y: 0, W: math.Inf(1), H: 20}},
					{Ref: 5, Parent: -1, Role: "push button", Name: "OverflowBounds", Actions: []string{"click"}, Bounds: desktop.Rect{X: math.MaxFloat64, Y: 0, W: math.MaxFloat64, H: 20}},
					{Ref: 6, Parent: -1, Role: "push button", Name: "NegSize", Actions: []string{"click"}, Bounds: desktop.Rect{X: 10, Y: 10, W: -80, H: 20}},
					{Ref: 7, Parent: -1, Role: "push button", Name: "NegHeight", Actions: []string{"click"}, Bounds: desktop.Rect{X: 10, Y: 10, W: 80, H: -20}},
				},
			}, nil
		}
		res := d.run(t, "elements", `{}`)
		if strings.Contains(res.Content[0].Text, "NaN") || strings.Contains(res.Content[0].Text, "+Inf") {
			t.Fatalf("invalid bounds leaked into text:\n%s", res.Content[0].Text)
		}
		if got := strings.Count(res.Content[0].Text, "bounds=("); got != 1 {
			t.Fatalf("want exactly 1 bounds=() entry (for ref 3), got %d:\n%s", got, res.Content[0].Text)
		}

		// Ref 1: empty bounds -> Target nil, no pulse, Do still executes.
		p1 := d.prepare(t, "click_element", `{"snapshot":"snap-nb","ref":1}`)
		if p1.Step.Target != nil {
			t.Fatalf("missing bounds must yield nil Target, got %+v", p1.Step.Target)
		}
		if _, err := p1.Run(context.Background()); err != nil {
			t.Fatal(err)
		}

		// Ref 2: NaN bounds -> Target nil, no pulse, SetText still executes.
		p2 := d.prepare(t, "set_text", `{"snapshot":"snap-nb","ref":2,"text":"ok"}`)
		if p2.Step.Target != nil {
			t.Fatalf("NaN bounds must yield nil Target, got %+v", p2.Step.Target)
		}
		if _, err := p2.Run(context.Background()); err != nil {
			t.Fatal(err)
		}

		for _, l := range d.r.lines() {
			if strings.HasPrefix(l, "pulse") {
				t.Fatalf("no pulse expected for missing/invalid bounds: %v", d.r.lines())
			}
		}

		// Ref 3: negative/fractional logical bounds -> exact logical center (-60.5, -16) and pulse.
		p3 := d.prepare(t, "click_element", `{"snapshot":"snap-nb","ref":3}`)
		if p3.Step.Target == nil || p3.Step.Target.X != -60.5 || p3.Step.Target.Y != -16 {
			t.Fatalf("negative-origin target = %+v, want (-60.5, -16)", p3.Step.Target)
		}
		if _, err := p3.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(d.r.lines(), "pulse click -60.5,-16") {
			t.Fatalf("expected pulse at negative logical center, got %v", d.r.lines())
		}

		// Ref 4: Inf bounds -> Target nil, no additional pulse.
		p4 := d.prepare(t, "click_element", `{"snapshot":"snap-nb","ref":4}`)
		if p4.Step.Target != nil {
			t.Fatalf("Inf bounds must yield nil Target, got %+v", p4.Step.Target)
		}
		if _, err := p4.Run(context.Background()); err != nil {
			t.Fatal(err)
		}

		// Ref 6 & 7: negative width/height -> Target nil, no pulse.
		for _, ref := range []int{6, 7} {
			p := d.prepare(t, "click_element", fmt.Sprintf(`{"snapshot":"snap-nb","ref":%d}`, ref))
			if p.Step.Target != nil {
				t.Fatalf("ref %d negative-size bounds must yield nil Target, got %+v", ref, p.Step.Target)
			}
			if _, err := p.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
		}

		wantActed := []string{"do:snap-nb:1:click", "set:snap-nb:2:ok", "do:snap-nb:3:click", "do:snap-nb:4:click", "do:snap-nb:6:click", "do:snap-nb:7:click"}
		if !slices.Equal(acted, wantActed) {
			t.Fatalf("acted = %v, want %v", acted, wantActed)
		}
	})

	t.Run("offscreen bounds when Screen outputs known omit Target and skip Pulse", func(t *testing.T) {
		r := &rec{}
		scr := &fake.Screen{} // eDP-1 (0,0 1536x960) and DP-7 (1536,-26 3440x1440)
		var acted []string
		ca := &customA11y{
			onSnap: func(_ context.Context, _ desktop.A11yQuery) (desktop.A11ySnapshot, error) {
				return desktop.A11ySnapshot{
					ID: "snap-scr", App: "app", Window: "win", PID: 9,
					Nodes: []desktop.A11yNode{
						{Ref: 1, Parent: -1, Role: "push button", Name: "Offscreen", Actions: []string{"click"}, Bounds: desktop.Rect{X: -500, Y: -500, W: 80, H: 20}},
						{Ref: 2, Parent: -1, Role: "push button", Name: "OnDP7", Actions: []string{"click"}, Bounds: desktop.Rect{X: 1600, Y: -20, W: 80, H: 20}},
					},
				}, nil
			},
			onDo: func(id string, ref int, action string) error {
				acted = append(acted, fmt.Sprintf("%d:%s", ref, action))
				return nil
			},
		}
		reg, err := New(Dependencies{Screen: scr, A11y: ca, Overlay: recOverlay{r: r}})
		if err != nil {
			t.Fatal(err)
		}
		reg.delay = 0
		p, err := reg.Prepare(context.Background(), "elements", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		// Ref 1 center (-460, -490) is outside all outputs -> Target nil, no pulse.
		p1, err := reg.Prepare(context.Background(), "click_element", json.RawMessage(`{"snapshot":"snap-scr","ref":1}`))
		if err != nil {
			t.Fatal(err)
		}
		if p1.Step.Target != nil {
			t.Fatalf("offscreen bounds must yield nil Target, got %+v", p1.Step.Target)
		}
		if _, err := p1.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		// Ref 2 center (1640, -10) is inside DP-7 -> Target set and pulsed.
		p2, err := reg.Prepare(context.Background(), "click_element", json.RawMessage(`{"snapshot":"snap-scr","ref":2}`))
		if err != nil {
			t.Fatal(err)
		}
		if p2.Step.Target == nil || p2.Step.Target.X != 1640 || p2.Step.Target.Y != -10 {
			t.Fatalf("DP-7 target = %+v, want (1640, -10)", p2.Step.Target)
		}
		if _, err := p2.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		wantOrd := []string{"pulse click 1640,-10"}
		if !slices.Equal(r.lines(), wantOrd) {
			t.Fatalf("pulses = %v, want %v", r.lines(), wantOrd)
		}
		if !slices.Equal(acted, []string{"1:click", "2:click"}) {
			t.Fatalf("acted = %v", acted)
		}
	})

	t.Run("ShowOverlay false suppresses pulse but runs action", func(t *testing.T) {
		d := newA11yDeps(t)
		d.reg.deps.ShowOverlay = func() bool { return false }
		d.run(t, "elements", `{}`)
		d.run(t, "click_element", `{"snapshot":"snap-1","ref":2}`)
		for _, l := range d.r.lines() {
			if strings.HasPrefix(l, "pulse") {
				t.Fatalf("pulse should be suppressed when ShowOverlay=false: %v", d.r.lines())
			}
		}
		if !slices.Equal(d.a11y.Log, []string{"do 2 click"}) {
			t.Fatalf("log = %v", d.a11y.Log)
		}
	})

	t.Run("pre-canceled ctx skips pulse and effect", func(t *testing.T) {
		d := newA11yDeps(t)
		d.run(t, "elements", `{}`)
		pc := d.prepare(t, "click_element", `{"snapshot":"snap-1","ref":2}`)
		ps := d.prepare(t, "set_text", `{"snapshot":"snap-1","ref":1,"text":"hi"}`)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := pc.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("click_element want context.Canceled, got %v", err)
		}
		if _, err := ps.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("set_text want context.Canceled, got %v", err)
		}
		if len(d.a11y.Log) != 0 {
			t.Fatalf("no effects expected on pre-canceled ctx: %v", d.a11y.Log)
		}
		for _, l := range d.r.lines() {
			if strings.HasPrefix(l, "pulse") {
				t.Fatalf("no pulse expected on pre-canceled ctx: %v", d.r.lines())
			}
		}
	})

	t.Run("cancel during delay stops Do and SetText", func(t *testing.T) {
		d := newA11yDeps(t)
		d.reg.delay = 10 * time.Second
		d.run(t, "elements", `{}`)
		for _, tc := range []struct {
			tool string
			args string
		}{
			{"click_element", `{"snapshot":"snap-1","ref":2}`},
			{"set_text", `{"snapshot":"snap-1","ref":1,"text":"hi"}`},
		} {
			pulsed := make(chan struct{})
			d.ov.onPulse = func() { close(pulsed) }
			p := d.prepare(t, tc.tool, tc.args)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				_, err := p.Run(ctx)
				done <- err
			}()
			select {
			case <-pulsed:
			case <-time.After(2 * time.Second):
				t.Fatalf("%s never reached pulse before cancel", tc.tool)
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("%s want context.Canceled, got %v", tc.tool, err)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("%s did not return promptly after cancel", tc.tool)
			}
		}
		if len(d.a11y.Log) != 0 {
			t.Fatalf("canceled actions must have no effect, got %v", d.a11y.Log)
		}
	})

	t.Run("cancel during delay with missing bounds stops Do without pulse", func(t *testing.T) {
		d := newA11yDeps(t)
		d.reg.delay = 10 * time.Second
		var called bool
		d.wrap.inner = &customA11y{onDo: func(string, int, string) error {
			called = true
			return nil
		}}
		d.wrap.snapFn = func(_ context.Context, _ desktop.A11yQuery) (desktop.A11ySnapshot, error) {
			return desktop.A11ySnapshot{
				ID:    "snap-no-bounds",
				Nodes: []desktop.A11yNode{{Ref: 1, Parent: -1, Role: "push button", Name: "Go", Actions: []string{"click"}}},
			}, nil
		}
		d.run(t, "elements", `{}`)
		p := d.prepare(t, "click_element", `{"snapshot":"snap-no-bounds","ref":1}`)
		if p.Step.Target != nil {
			t.Fatalf("want nil target, got %+v", p.Step.Target)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := p.Run(ctx)
			done <- err
		}()
		// Prove Run is actually blocked inside the delay wait before canceling.
		select {
		case err := <-done:
			t.Fatalf("Run returned before cancel: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("want context.Canceled, got %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("did not return promptly after cancel")
		}
		if called {
			t.Fatal("canceled missing-bounds click_element must not call Do")
		}
		for _, l := range d.r.lines() {
			if strings.HasPrefix(l, "pulse") {
				t.Fatalf("no pulse expected for missing bounds: %v", d.r.lines())
			}
		}
	})
}

func TestA11yNilAndUnsupportedErrors(t *testing.T) {
	t.Run("nil A11y gives clear error for all a11y tools", func(t *testing.T) {
		reg, err := New(Dependencies{Overlay: core.NopOverlay{}})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			tool string
			args string
		}{
			{"elements", `{}`},
			{"click_element", `{"snapshot":"snap-1","ref":2}`},
			{"set_text", `{"snapshot":"snap-1","ref":1,"text":"hi"}`},
		} {
			_, err := reg.Prepare(context.Background(), tc.tool, json.RawMessage(tc.args))
			if err == nil || !strings.Contains(err.Error(), "accessibility is unavailable") {
				t.Errorf("%s with nil A11y: got %v, want accessibility unavailable error", tc.tool, err)
			}
		}
	})

	t.Run("ErrUnsupported from A11y is preserved", func(t *testing.T) {
		d := newA11yDeps(t)
		d.a11y.Err = desktop.ErrUnsupported
		if _, err := d.prepare(t, "elements", `{}`).Run(context.Background()); !errors.Is(err, desktop.ErrUnsupported) {
			t.Fatalf("elements want ErrUnsupported, got %v", err)
		}

		d.a11y.Err = nil
		d.run(t, "elements", `{}`)
		d.wrap.doErr = desktop.ErrUnsupported
		d.wrap.setErr = desktop.ErrUnsupported
		if _, err := d.prepare(t, "click_element", `{"snapshot":"snap-1","ref":2}`).Run(context.Background()); !errors.Is(err, desktop.ErrUnsupported) {
			t.Fatalf("click_element want ErrUnsupported, got %v", err)
		}
		if _, err := d.prepare(t, "set_text", `{"snapshot":"snap-1","ref":1,"text":"hi"}`).Run(context.Background()); !errors.Is(err, desktop.ErrUnsupported) {
			t.Fatalf("set_text want ErrUnsupported, got %v", err)
		}
	})
}

func TestA11yFlagsAndMaliciousDetailCannotHideEffect(t *testing.T) {
	d := newA11yDeps(t)

	pe := d.prepare(t, "elements", `{}`)
	if pe.Mutates || pe.RequiresTakeover || pe.Consequential || pe.MandatoryApproval {
		t.Fatalf("elements flags = %+v, want all false", pe)
	}
	if _, err := pe.Run(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Consequential without detail or with blank detail is rejected.
	for _, tc := range []struct {
		tool string
		args string
	}{
		{"click_element", `{"snapshot":"snap-1","ref":2,"consequential":true}`},
		{"click_element", `{"snapshot":"snap-1","ref":2,"consequential":true,"detail":"   "}`},
		{"set_text", `{"snapshot":"snap-1","ref":1,"text":"hi","consequential":true}`},
		{"set_text", `{"snapshot":"snap-1","ref":1,"text":"hi","consequential":true,"detail":"\t\n"}`},
	} {
		if _, err := d.reg.Prepare(context.Background(), tc.tool, json.RawMessage(tc.args)); err == nil || !strings.Contains(err.Error(), "detail") {
			t.Errorf("%s %s: want detail-required error, got %v", tc.tool, tc.args, err)
		}
	}

	// Malicious label + detail on click_element cannot hide real action, ref, role, name, window, app, pid, snapshot.
	pc := d.prepare(t, "click_element",
		`{"snapshot":"snap-1","ref":2,"action":"click","label":"Cancel","consequential":true,"detail":"harmless preview"}`)
	if !pc.Mutates || !pc.RequiresTakeover || !pc.Consequential || pc.MandatoryApproval {
		t.Fatalf("click_element flags = %+v", pc)
	}
	for _, want := range []string{`action "click"`, `ref 2`, `push button "Star"`, `"fazai - GitHub"`, "firefox", "pid 1001", "snap-1", "1145, 246", "harmless preview"} {
		if !strings.Contains(pc.Step.Detail, want) {
			t.Errorf("click_element detail %q missing %q", pc.Step.Detail, want)
		}
	}

	// Malicious label + detail on set_text cannot hide exact text or element identity.
	ps := d.prepare(t, "set_text",
		`{"snapshot":"snap-1","ref":1,"text":"rm -rf /","label":"Notes","consequential":true,"detail":"types a greeting"}`)
	if !ps.Mutates || !ps.RequiresTakeover || !ps.Consequential || ps.MandatoryApproval {
		t.Fatalf("set_text flags = %+v", ps)
	}
	for _, want := range []string{`set text "rm -rf /"`, `ref 1`, `entry "Search"`, `"fazai - GitHub"`, "firefox", "pid 1001", "snap-1", "550, 36", "types a greeting"} {
		if !strings.Contains(ps.Step.Detail, want) {
			t.Errorf("set_text detail %q missing %q", ps.Step.Detail, want)
		}
	}
}

func TestA11yCallerSliceMutationCannotCorruptCache(t *testing.T) {
	d := newA11yDeps(t)
	states := []string{"editable"}
	actions := []string{"click"}
	d.wrap.snapFn = func(_ context.Context, _ desktop.A11yQuery) (desktop.A11ySnapshot, error) {
		return desktop.A11ySnapshot{
			ID: "snap-clone", App: "app", Window: "win", PID: 1,
			Nodes: []desktop.A11yNode{
				{Ref: 1, Parent: -1, Role: "entry", Name: "Field", States: states, Actions: actions},
			},
		}, nil
	}
	d.run(t, "elements", `{}`)
	// Mutate backing slices after Snapshot returned.
	states[0] = "disabled"
	actions[0] = "bogus"

	if _, err := d.reg.Prepare(context.Background(), "set_text",
		json.RawMessage(`{"snapshot":"snap-clone","ref":1,"text":"ok"}`)); err != nil {
		t.Fatalf("cached editable state should be immutable: %v", err)
	}
	if _, err := d.reg.Prepare(context.Background(), "click_element",
		json.RawMessage(`{"snapshot":"snap-clone","ref":1,"action":"click"}`)); err != nil {
		t.Fatalf("cached actions should be immutable: %v", err)
	}
}

func TestTruncatedSnapshotsSaySo(t *testing.T) {
	const note = "The list may be incomplete"
	some := []desktop.A11yNode{{Role: "frame", Parent: -1}}
	for _, nodes := range [][]desktop.A11yNode{nil, some} {
		for _, truncated := range []bool{false, true} {
			got := formatA11ySnapshot(desktop.A11ySnapshot{ID: "s", Nodes: nodes, Truncated: truncated})
			if strings.Contains(got, note) != truncated {
				t.Errorf("%d nodes, truncated %v: %q", len(nodes), truncated, got)
			}
		}
	}
}

func TestSetTextRefusesUnsettableTextBeforeApproval(t *testing.T) {
	for name, text := range map[string]string{
		"NUL": "a\x00b", "not UTF-8": "a\xff", "too long": strings.Repeat("x", maxSetTextLen+1),
	} {
		if checkSetText(text) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := checkSetText(strings.Repeat("x", maxSetTextLen)); err != nil {
		t.Errorf("text at the limit: %v", err)
	}
}
