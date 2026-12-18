// Package fake implements the desktop contracts in memory for tests: a two-monitor layout, a
// synthetic screen, an input recorder, windows and an accessibility tree.
package fake

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"strings"
	"sync"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// Outputs is the default layout: a 1536×960 laptop panel at scale 1.25 and a 3440×1440 monitor to
// its right, 26 px higher.
func Outputs() []desktop.Output {
	return []desktop.Output{
		{Name: "eDP-1", Label: "eDP-1 laptop", Logical: desktop.Rect{X: 0, Y: 0, W: 1536, H: 960}, Scale: 1.25, Focused: true},
		{Name: "DP-7", Label: "DP-7 ultrawide", Logical: desktop.Rect{X: 1536, Y: -26, W: 3440, H: 1440}, Scale: 1},
	}
}

// Screen serves synthetic captures: a flat background with a dark 200×80 "button" at logical
// (100,100) on every output, so grounding code can find something.
type Screen struct {
	Layout []desktop.Output // defaults to Outputs()
	Err    error
	mu     sync.Mutex
	Shots  int
}

var _ desktop.Screen = (*Screen)(nil)

func (s *Screen) layout() []desktop.Output {
	if s.Layout != nil {
		return s.Layout
	}
	return Outputs()
}

// Outputs returns the layout.
func (s *Screen) Outputs(context.Context) ([]desktop.Output, error) {
	return append([]desktop.Output(nil), s.layout()...), s.Err
}

// Capture renders an output.
func (s *Screen) Capture(_ context.Context, name string) (desktop.Capture, error) {
	if s.Err != nil {
		return desktop.Capture{}, s.Err
	}
	s.mu.Lock()
	s.Shots++
	s.mu.Unlock()
	for _, o := range s.layout() {
		if (name == "" && o.Focused) || o.Name == name {
			w, h := int(o.Logical.W*o.Scale), int(o.Logical.H*o.Scale)
			img := image.NewRGBA(image.Rect(0, 0, w, h))
			bg := color.RGBA{0xf4, 0xf4, 0xf5, 0xff}
			btn := color.RGBA{0x18, 0x18, 0x1b, 0xff}
			for y := 0; y < h; y++ {
				for x := 0; x < w; x++ {
					lx, ly := float64(x)/o.Scale, float64(y)/o.Scale
					c := bg
					if lx >= 100 && lx < 300 && ly >= 100 && ly < 180 {
						c = btn
					}
					img.SetRGBA(x, y, c)
				}
			}
			return desktop.Capture{Output: o, Image: img}, nil
		}
	}
	return desktop.Capture{}, fmt.Errorf("fake: no output %q", name)
}

// Input records every call as a line, e.g. "click 120,140 left x1".
type Input struct {
	Layout []desktop.Output
	Err    error
	mu     sync.Mutex
	Log    []string
}

var _ desktop.Input = (*Input)(nil)

func (in *Input) record(format string, args ...any) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.Err != nil {
		return in.Err
	}
	in.Log = append(in.Log, fmt.Sprintf(format, args...))
	return nil
}

func (in *Input) check(ps ...desktop.Point) error {
	layout := in.Layout
	if layout == nil {
		layout = Outputs()
	}
	for _, p := range ps {
		if !p.Finite() {
			return desktop.ErrOffscreen
		}
		if _, ok := desktop.OutputAt(layout, p); !ok {
			return desktop.ErrOffscreen
		}
	}
	return nil
}

// Lines returns a copy of the log.
func (in *Input) Lines() []string {
	in.mu.Lock()
	defer in.mu.Unlock()
	return append([]string(nil), in.Log...)
}

func (in *Input) Move(ctx context.Context, p desktop.Point) error {
	if err := in.check(p); err != nil {
		return err
	}
	return in.record("move %g,%g", p.X, p.Y)
}

func (in *Input) Click(ctx context.Context, p desktop.Point, b desktop.Button, n int) error {
	if err := in.check(p); err != nil {
		return err
	}
	return in.record("click %g,%g %s x%d", p.X, p.Y, [...]string{"left", "right", "middle"}[b], n)
}

func (in *Input) Drag(ctx context.Context, from, to desktop.Point) error {
	if err := in.check(from, to); err != nil {
		return err
	}
	return in.record("drag %g,%g -> %g,%g", from.X, from.Y, to.X, to.Y)
}

func (in *Input) Scroll(ctx context.Context, p desktop.Point, dx, dy int) error {
	if err := in.check(p); err != nil {
		return err
	}
	return in.record("scroll %g,%g dx=%d dy=%d", p.X, p.Y, dx, dy)
}

func (in *Input) Keys(ctx context.Context, keys []string) error {
	return in.record("keys %s", strings.Join(keys, "+"))
}

func (in *Input) Type(ctx context.Context, text string) error { return in.record("type %q", text) }

func (in *Input) ReleaseAll(ctx context.Context) error { return in.record("release-all") }

// Windows is an in-memory window list.
type Windows struct {
	mu     sync.Mutex
	Items  []desktop.Window
	Output string
}

var _ desktop.Windows = (*Windows)(nil)

// NewWindows returns a browser (focused), a terminal and a hidden mail client.
func NewWindows() *Windows {
	return &Windows{Output: "eDP-1", Items: []desktop.Window{
		{ID: "niri:1", AppID: "firefox", Title: "fazai - GitHub — Mozilla Firefox", PID: 1001, Workspace: "1", Output: "eDP-1", Focused: true},
		{ID: "niri:2", AppID: "com.mitchellh.ghostty", Title: "~/Work", PID: 1002, Workspace: "1", Output: "eDP-1"},
		{ID: "niri:3", AppID: "org.gnome.Evolution", Title: "Inbox", PID: 1003, Workspace: "2", Output: "DP-7"},
	}}
}

func (w *Windows) List(context.Context) ([]desktop.Window, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]desktop.Window(nil), w.Items...), nil
}

func (w *Windows) Focused(context.Context) (desktop.Window, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, x := range w.Items {
		if x.Focused {
			return x, true, nil
		}
	}
	return desktop.Window{}, false, nil
}

func (w *Windows) Focus(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	found := false
	for i := range w.Items {
		w.Items[i].Focused = w.Items[i].ID == id
		if w.Items[i].Focused {
			found = true
			w.Output = w.Items[i].Output
		}
	}
	if !found {
		return fmt.Errorf("fake: no window %s", id)
	}
	return nil
}

func (w *Windows) FocusedOutput(context.Context) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.Output, nil
}

// A11y serves one fixed snapshot of a small form and records actions.
type A11y struct {
	mu    sync.Mutex
	seq   int
	last  string
	Log   []string
	Err   error
	Texts map[int]string
}

var _ desktop.A11y = (*A11y)(nil)

// Snapshot returns a form: window > [entry "Search", button "Star", link "Issues"].
func (a *A11y) Snapshot(_ context.Context, q desktop.A11yQuery) (desktop.A11ySnapshot, error) {
	if a.Err != nil {
		return desktop.A11ySnapshot{}, a.Err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.seq++
	a.last = fmt.Sprintf("snap-%d", a.seq)
	nodes := []desktop.A11yNode{
		{Ref: 0, Parent: -1, Role: "frame", Name: "fazai - GitHub", Bounds: desktop.Rect{X: 0, Y: 0, W: 1536, H: 960}},
		{Ref: 1, Parent: 0, Depth: 1, Role: "entry", Name: "Search", States: []string{"editable", "focusable"}, Actions: []string{"activate"}, Bounds: desktop.Rect{X: 400, Y: 20, W: 300, H: 32}},
		{Ref: 2, Parent: 0, Depth: 1, Role: "push button", Name: "Star", Actions: []string{"click"}, Bounds: desktop.Rect{X: 1100, Y: 230, W: 90, H: 32}},
		{Ref: 3, Parent: 0, Depth: 1, Role: "link", Name: "Issues", Actions: []string{"jump"}, Bounds: desktop.Rect{X: 300, Y: 300, W: 60, H: 20}},
	}
	if f := strings.ToLower(q.Filter); f != "" {
		kept := nodes[:1]
		for _, n := range nodes[1:] {
			if strings.Contains(strings.ToLower(n.Name+" "+n.Role), f) {
				kept = append(kept, n)
			}
		}
		nodes = kept
	}
	return desktop.A11ySnapshot{ID: a.last, App: "firefox", Window: "fazai - GitHub", PID: 1001, Nodes: nodes}, nil
}

func (a *A11y) check(id string, ref int) error {
	if id != a.last {
		return desktop.ErrStaleSnapshot
	}
	if ref < 0 || ref > 3 {
		return fmt.Errorf("fake: no node %d", ref)
	}
	return nil
}

func (a *A11y) Do(_ context.Context, id string, ref int, action string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.check(id, ref); err != nil {
		return err
	}
	a.Log = append(a.Log, fmt.Sprintf("do %d %s", ref, action))
	return nil
}

func (a *A11y) SetText(_ context.Context, id string, ref int, text string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.check(id, ref); err != nil {
		return err
	}
	if a.Texts == nil {
		a.Texts = map[int]string{}
	}
	a.Texts[ref] = text
	a.Log = append(a.Log, fmt.Sprintf("set %d %q", ref, text))
	return nil
}
