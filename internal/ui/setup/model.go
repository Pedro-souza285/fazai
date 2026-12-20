// Package setup reduces the controller's health report into a GTK-free view for the Setup
// page. A Model is confined to the GTK main thread: the page seeds it from Status and feeds
// it EvHealth events, then renders View. Health text is the backend's own words and stays
// verbatim; titles, notes and section copy come from the copybook.
package setup

import (
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// CheckID names one setup check. The row order is fixed: the first six match `fazai
// doctor` — agent, Hex, takeover, virtual input, screen capture, accessibility — and the
// browser extension follows as the second optional check.
type CheckID int

const (
	CheckClaude CheckID = iota
	CheckHex
	CheckTakeover
	CheckInput
	CheckCapture
	CheckA11y
	CheckBrowser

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
	// Pending is neither working nor failed: the check hasn't run for the current agent
	// yet. Only the agent row ever pends, and a pending row never counts in Problems.
	Pending bool
}

// View is the page's display state, recomputed from the latest health report. A failed
// optional check leaves Healthy true: fazai works without it.
type View struct {
	// Rows are the seven checks in fixed order.
	Rows [numChecks]Row
	// Problems counts failed required checks; an optional failure never counts.
	Problems int
	// Checking is true while the agent check hasn't run for the current agent: the page
	// must not claim a health it doesn't know.
	Checking bool
	// Healthy is true while no required check fails and the agent check has run.
	Healthy        bool
	CompositorNote copybook.Key // set when virtual input or capture failed
	DoctorNote     copybook.Key // set while any check fails
}

// Model holds the latest health report and the agent the agent check speaks for. It is
// not safe for concurrent use; confine it to the GTK main thread.
type Model struct {
	health  core.Health
	agent   core.AgentKind // normalized: never ""
	pending bool           // the agent check hasn't run for the current agent yet
}

// NewModel seeds the page from the controller's Status: health and agent from the one
// snapshot, so the report is never retitled under an agent it wasn't run for.
func NewModel(status core.Status) *Model {
	return &Model{health: status.Health, agent: normAgent(status.Settings.Agent)}
}

// normAgent resolves the empty agent to Claude, the default, so a ""→"claude" write is
// never taken for an agent switch.
func normAgent(a core.AgentKind) core.AgentKind {
	if a == "" {
		return core.AgentClaude
	}
	return a
}

// SetAgent switches the agent the first row speaks for, reporting whether it changed. A
// change drops the previous agent's health text — a lie under the new name — and the row
// goes unchecked until the next health report instead of showing a false success. The
// recheck that produces that report is the settings save path's, never the page's.
func (m *Model) SetAgent(a core.AgentKind) bool {
	a = normAgent(a)
	if a == m.agent {
		return false
	}
	m.agent = a
	m.health.Claude = ""
	m.pending = true
	return true
}

// Apply reduces one event; only EvHealth matters to this page. A fresh report covers the
// current agent, so it clears the pending mark. A nil Health keeps the previous report.
func (m *Model) Apply(ev core.Event) {
	if ev.Kind == core.EvHealth && ev.Health != nil {
		m.health = *ev.Health
		m.pending = false
	}
}

// View returns the display state. Rows are in check order and carry no pointers.
func (m *Model) View() View {
	var v View
	v.Rows[CheckClaude] = row(CheckClaude, m.health.Claude, copybook.AgentName(m.agent), false)
	v.Rows[CheckHex] = row(CheckHex, m.health.Hex, copybook.SetupCheckHex, false)
	v.Rows[CheckTakeover] = row(CheckTakeover, m.health.Takeover, copybook.SetupCheckTakeover, false)
	v.Rows[CheckInput] = row(CheckInput, m.health.Input, copybook.SetupCheckInput, false)
	v.Rows[CheckCapture] = row(CheckCapture, m.health.Capture, copybook.SetupCheckCapture, false)
	v.Rows[CheckA11y] = row(CheckA11y, m.health.A11y, copybook.SetupCheckA11y, true)
	v.Rows[CheckBrowser] = row(CheckBrowser, m.health.Browser, copybook.SetupCheckBrowser, true)
	if m.pending {
		r := &v.Rows[CheckClaude]
		r.OK, r.Detail, r.Pending = false, "", true
		v.Checking = true
	}
	for _, r := range v.Rows {
		if r.OK || r.Pending {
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
	v.Healthy = v.Problems == 0 && !v.Checking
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
