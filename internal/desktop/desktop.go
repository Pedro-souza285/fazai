// Package desktop holds fazai's contracts with the desktop: what is on the screen, which windows
// exist, the accessibility tree, and synthetic input. Implementations live in subpackages
// (wayland, niri, atspi) and in fake for tests.
//
// Coordinates are always desktop logical coordinates: the compositor's global layout in logical
// pixels (what niri, sway and xdg-output report). A point belongs to the output whose logical
// rectangle contains it. Screenshots are taken per output in physical pixels; Capture reports the
// output so callers can map between the two.
package desktop

import (
	"context"
	"errors"
	"image"
	"math"
)

// Point is a position in desktop logical coordinates.
type Point struct {
	X, Y float64
}

// Rect is a rectangle in desktop logical coordinates.
type Rect struct {
	X, Y, W, H float64
}

// Contains reports whether p lies inside r (left/top inclusive, right/bottom exclusive).
func (r Rect) Contains(p Point) bool {
	return p.X >= r.X && p.Y >= r.Y && p.X < r.X+r.W && p.Y < r.Y+r.H
}

// Center returns the middle of r.
func (r Rect) Center() Point { return Point{X: r.X + r.W/2, Y: r.Y + r.H/2} }

// Empty reports whether r has no area.
func (r Rect) Empty() bool { return r.W <= 0 || r.H <= 0 }

// Output is one monitor.
type Output struct {
	Name    string  // connector, e.g. "DP-7"
	Label   string  // human description, e.g. "Dell U3419W"
	Logical Rect    // position and size in the desktop layout
	Scale   float64 // physical pixels per logical pixel (may be fractional)
	Focused bool    // the compositor's focused output, when known
}

// OutputAt returns the output containing p.
func OutputAt(outputs []Output, p Point) (Output, bool) {
	for _, o := range outputs {
		if o.Logical.Contains(p) {
			return o, true
		}
	}
	return Output{}, false
}

// Capture is one output's pixels.
type Capture struct {
	Output Output
	Image  *image.RGBA // physical pixels, already rotated to the displayed orientation
}

// ToLogical maps a pixel position in c.Image to desktop logical coordinates.
func (c Capture) ToLogical(px, py float64) Point {
	b := c.Image.Bounds()
	sx := c.Output.Logical.W / float64(b.Dx())
	sy := c.Output.Logical.H / float64(b.Dy())
	return Point{X: c.Output.Logical.X + px*sx, Y: c.Output.Logical.Y + py*sy}
}

// Window is a toplevel window as the compositor reports it.
type Window struct {
	ID        string // opaque, stable while the window lives (niri: "niri:<id>")
	AppID     string
	Title     string
	PID       int
	Workspace string
	Output    string
	Focused   bool
	Floating  bool
	// Bounds is the window's rectangle in desktop logical coordinates when the compositor exposes it
	// and the window is on a visible workspace; empty otherwise.
	Bounds Rect
}

// Screen reads what is displayed. It never changes anything.
type Screen interface {
	// Outputs lists the monitors in layout order.
	Outputs(ctx context.Context) ([]Output, error)
	// Capture returns the current pixels of the named output ("" means the focused output, or the
	// first one when focus is unknown). The cursor is not drawn.
	Capture(ctx context.Context, output string) (Capture, error)
}

// Windows lists and focuses toplevel windows.
type Windows interface {
	List(ctx context.Context) ([]Window, error)
	Focused(ctx context.Context) (Window, bool, error)
	// Focus raises and focuses the window, switching workspace/output as the compositor does.
	Focus(ctx context.Context, id string) error
	// FocusedOutput returns the name of the output with keyboard focus ("" when unknown).
	FocusedOutput(ctx context.Context) (string, error)
}

// Button is a mouse button.
type Button int

const (
	ButtonLeft Button = iota
	ButtonRight
	ButtonMiddle
)

// Input sends synthetic input. Every method blocks until the compositor has received the events.
// Points outside every output fail with ErrOffscreen.
type Input interface {
	// Move glides the pointer to p (a short visible path, not a jump).
	Move(ctx context.Context, p Point) error
	// Click moves to p and clicks count times (1 or 2).
	Click(ctx context.Context, p Point, b Button, count int) error
	// Drag presses the left button at from, moves to to, and releases.
	Drag(ctx context.Context, from, to Point) error
	// Scroll moves to p and scrolls by wheel steps: positive dy scrolls down, positive dx right.
	Scroll(ctx context.Context, p Point, dx, dy int) error
	// Keys presses a chord, e.g. ["ctrl","shift","t"], releasing in reverse order. Key names:
	// ctrl shift alt super enter tab esc backspace delete space up down left right home end
	// pageup pagedown insert f1..f12, a..z, 0..9.
	Keys(ctx context.Context, keys []string) error
	// Type types text exactly (any Unicode, newlines as Enter), independent of the user's layout.
	Type(ctx context.Context, text string) error
	// ReleaseAll releases any key or button fazai may still hold.
	ReleaseAll(ctx context.Context) error
}

// TextChecker is an Input that can tell, without sending anything, whether Type would refuse text.
type TextChecker interface {
	CheckText(text string) error
}

// ErrOffscreen is returned for points outside every output.
var ErrOffscreen = errors.New("desktop: point is outside every output")

// ErrUnsupported is returned when the compositor lacks what an implementation needs.
var ErrUnsupported = errors.New("desktop: not supported by this compositor")

// A11yNode is one element of an accessibility snapshot.
type A11yNode struct {
	Ref     int      // index within the snapshot, stable only for that snapshot
	Parent  int      // Ref of the parent, -1 for roots
	Depth   int      // depth below the application root
	Role    string   // "push button", "entry", "link", …
	Name    string   // accessible name
	Value   string   // text content or value, truncated
	States  []string // "focused", "checked", "selected", "editable", "disabled", …
	Actions []string // "click", "press", "activate", "toggle", …
	Bounds  Rect     // desktop logical coordinates; empty when unknown/offscreen
}

// A11ySnapshot is a pruned accessibility tree of one application window.
type A11ySnapshot struct {
	ID     string // unique per snapshot; refs from other snapshots are rejected
	App    string
	Window string // window title the tree belongs to
	PID    int
	Nodes  []A11yNode
	// Truncated: a limit cut the walk short, so the window may have elements that Nodes lacks.
	Truncated bool
}

// A11yQuery selects what to snapshot.
type A11yQuery struct {
	PID      int    // 0 = the focused window's application
	MaxNodes int    // prune to at most this many (0 = implementation default)
	Filter   string // optional case-insensitive substring on name/role/value
}

// A11y reads and acts on the accessibility (AT-SPI) tree.
type A11y interface {
	Snapshot(ctx context.Context, q A11yQuery) (A11ySnapshot, error)
	// Do performs a named action ("click", "press", "activate", "focus", …) on a node.
	Do(ctx context.Context, snapshotID string, ref int, action string) error
	// SetText replaces an editable node's text.
	SetText(ctx context.Context, snapshotID string, ref int, text string) error
}

// ErrStaleSnapshot is returned for a ref from an older or unknown snapshot.
var ErrStaleSnapshot = errors.New("desktop: accessibility snapshot is stale; take a new one")

// Finite reports whether p has finite coordinates.
func (p Point) Finite() bool {
	return !math.IsNaN(p.X) && !math.IsNaN(p.Y) && !math.IsInf(p.X, 0) && !math.IsInf(p.Y, 0)
}
