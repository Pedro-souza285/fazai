package tools

import (
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

func TestElementHintAt(t *testing.T) {
	r := &Registry{}

	// No snapshot held: no hint, whatever the point.
	if h := r.elementHintAt(desktop.Point{X: 20, Y: 15}); h != "" {
		t.Fatalf("hint without a snapshot: %q", h)
	}

	r.snap = &a11ySnap{id: "snap-1", nodes: map[int]desktop.A11yNode{
		// A covering container with no actions must be ignored.
		1: {Ref: 1, Role: "window", Bounds: desktop.Rect{X: 0, Y: 0, W: 100, H: 100}},
		2: {Ref: 2, Role: "push button", Name: "Send", Actions: []string{"click"}, Bounds: desktop.Rect{X: 10, Y: 10, W: 40, H: 20}},
		3: {Ref: 3, Role: "push button", Name: "Cancel", Actions: []string{"click"}, Bounds: desktop.Rect{X: 60, Y: 10, W: 40, H: 20}},
	}}

	h := r.elementHintAt(desktop.Point{X: 20, Y: 15})
	for _, want := range []string{"Send", "ref 2", `snapshot "snap-1"`, "click_element"} {
		if !strings.Contains(h, want) {
			t.Fatalf("hint for the Send button = %q, want it to contain %q", h, want)
		}
	}

	// A point over only the actionless container yields no hint.
	if h := r.elementHintAt(desktop.Point{X: 5, Y: 95}); h != "" {
		t.Fatalf("hint over a non-actionable area: %q", h)
	}

	// The smallest covering actionable element wins when they overlap.
	r.snap.nodes[4] = desktop.A11yNode{Ref: 4, Role: "menu item", Name: "Reply", Actions: []string{"click"}, Bounds: desktop.Rect{X: 10, Y: 10, W: 10, H: 10}}
	if h := r.elementHintAt(desktop.Point{X: 12, Y: 12}); !strings.Contains(h, "ref 4") {
		t.Fatalf("overlap did not pick the innermost element: %q", h)
	}
}
