// Package takeover watches the user's own keyboard and pointer (evdev, read-only) so fazai can
// stop the moment the human touches anything. fazai's synthetic input goes through Wayland
// virtual devices inside the compositor and never reaches evdev, so every event here is human.
package takeover

import (
	"errors"
	"time"
)

// Kind is what the user did. Key codes are never kept.
type Kind int

const (
	Key     Kind = iota + 1 // any key press except Escape
	Escape                  // Escape pressed
	Pointer                 // pointer motion or a touch landing (coalesced, ~25 ms)
	Click                   // a mouse button press
	Wheel                   // scrolling (coalesced)
)

func (k Kind) String() string {
	switch k {
	case Key:
		return "key"
	case Escape:
		return "escape"
	case Pointer:
		return "pointer"
	case Click:
		return "click"
	case Wheel:
		return "wheel"
	}
	return "unknown"
}

// Event is one piece of human input.
type Event struct {
	Kind Kind
	At   time.Time
}

// Health is the watcher's state, reported on start and every 200 ms.
type Health struct {
	Alive    bool
	Keyboard bool // at least one physical keyboard is readable
	Pointer  bool // at least one physical pointing device is readable
	Fault    string
}

// OK reports whether takeover detection is fully working.
func (h Health) OK() bool { return h.Alive && h.Keyboard && h.Pointer && h.Fault == "" }

var (
	// ErrPermission means /dev/input is not readable: add the user to the `input` group.
	ErrPermission = errors.New("takeover: permission denied reading /dev/input")
	// ErrNoDevices means no physical keyboard and pointing device were found.
	ErrNoDevices = errors.New("takeover: no physical keyboard and pointing device")
)
