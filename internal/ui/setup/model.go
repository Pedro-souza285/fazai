// Package setup reduces the controller's health report into a GTK-free view for the Setup
// page. A Model is confined to the GTK main thread: the page seeds it from Status and feeds
// it EvHealth events, then renders View. Health text is the backend's own words and stays
// verbatim; titles, notes and section copy come from the copybook.
package setup

import (
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// CheckID names one setup check. The row order is fixed and matches `fazai doctor`:
// Claude, Hex, takeover, virtual input, screen capture, accessibility.
type CheckID int

const (
	CheckClaude CheckID = iota
	CheckHex
	CheckTakeover
	CheckInput
	CheckCapture
	CheckA11y

	numChecks
)

// Row is one check's display state. Detail is the backend's own text, verbatim, and empty
// while the check works. Optional rows never count in View.Problems.
type Row struct {
	ID       CheckID
	Title    copybook.Key
	Detail   string
	Optional bool
	OK       bool
}

// View is the page's display state, recomputed from the latest health report. A failed
// optional check leaves Healthy true: fazai works without it.
type View struct {
	// Rows are the six checks in fixed order.
	Rows [numChecks]Row
	// Problems counts failed required checks; an optional failure never counts.
	Problems int
	// Healthy is true while no required check fails.
	Healthy        bool
	CompositorNote copybook.Key // set when virtual input or capture failed
	DoctorNote     copybook.Key // set while any check fails
}

// Model holds the latest health report. It is not safe for concurrent use; confine it to
// the GTK main thread.
type Model struct {
	health core.Health
}

// NewModel seeds the page from the controller's Status.
func NewModel(status core.Status) *Model {
	return &Model{health: status.Health}
}

// Apply reduces one event; only EvHealth matters to this page. A nil Health keeps the
// previous report.
func (m *Model) Apply(ev core.Event) {
	if ev.Kind == core.EvHealth && ev.Health != nil {
		m.health = *ev.Health
	}
}

// View returns the display state. Rows are in check order and carry no pointers.
func (m *Model) View() View {
	var v View
	v.Rows[CheckClaude] = row(CheckClaude, m.health.Claude, copybook.SetupCheckClaude, false)
	v.Rows[CheckHex] = row(CheckHex, m.health.Hex, copybook.SetupCheckHex, false)
	v.Rows[CheckTakeover] = row(CheckTakeover, m.health.Takeover, copybook.SetupCheckTakeover, false)
	v.Rows[CheckInput] = row(CheckInput, m.health.Input, copybook.SetupCheckInput, false)
	v.Rows[CheckCapture] = row(CheckCapture, m.health.Capture, copybook.SetupCheckCapture, false)
	v.Rows[CheckA11y] = row(CheckA11y, m.health.A11y, copybook.SetupCheckA11y, true)
	for _, r := range v.Rows {
		if r.OK {
			continue
		}
		v.DoctorNote = copybook.SetupDoctorNote
		if r.Optional {
			continue
		}
		v.Problems++
		if r.ID == CheckInput || r.ID == CheckCapture {
			v.CompositorNote = copybook.SetupCompositorNote
		}
	}
	v.Healthy = v.Problems == 0
	return v
}

func row(id CheckID, text string, title copybook.Key, optional bool) Row {
	r := Row{ID: id, Title: title, Optional: optional, OK: text == ""}
	if !r.OK {
		r.Detail = text
	}
	return r
}

// Binds is the niri keymap the Setup page offers for copying: it goes inside the binds {}
// section of ~/.config/niri/config.kdl. Its lines are byte-identical to the active bindings
// in packaging/niri-binds.kdl — the test pins that — and fazai never reads it back.
const Binds = `Mod+Alt+Space hotkey-overlay-title="fazai: talk" { spawn "fazai" "ctl" "talk"; }
Mod+Alt+Return hotkey-overlay-title="fazai: type" { spawn "fazai" "ctl" "show" "hud"; }
`
