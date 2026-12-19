// Package layout decides what the HUD capsule shows and how big it is, without GTK: the
// scene for a hudmodel.View, the capsule's size targets and placement padding, the motion
// pose that morphs between them, and the key map. The GTK capsule in package hud applies
// these values and adds nothing of its own, so every decision here is unit-tested.
package layout

import (
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/hud/dots"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// Shape is the capsule's silhouette.
type Shape uint8

const (
	// Hidden maps nothing.
	Hidden Shape = iota
	// Island is the 40 high capsule with the lead mark and a status label.
	Island
	// Banner is the 44 high capsule carrying one line of live content: words or a step.
	Banner
	// Panel is the open capsule with rows: a decision, a reply, an entry, a notice.
	Panel
)

// Keyboard is the layer-shell keyboard interactivity the scene needs.
type Keyboard uint8

const (
	// KeyboardNone never takes focus.
	KeyboardNone Keyboard = iota
	// KeyboardOnDemand accepts focus while the entry or an approval is shown.
	KeyboardOnDemand
)

// Approval is the decision row. ID is the one the buttons answer; Enabled is false once it
// is answered or expired, so a stale click cannot reach the controller.
type Approval struct {
	ID      string
	Title   string
	Detail  string
	Risk    string
	Enabled bool
}

// Scene is everything the capsule shows. It is comparable, so an unchanged scene costs the
// GTK side nothing. Text fields hold backend and user text verbatim.
type Scene struct {
	Shape      Shape
	StateClass string // "" for idle
	Field      dots.Mode
	Accent     style.RGB

	// Header: the status label, or live words (Stable then dimmer Tentative), or the
	// running step's title, plus a tabular counter.
	Label     string
	Stable    string
	Tentative string
	Count     string
	// Yolo shows the persistent marker while Yolo approvals are active, in every state.
	Yolo bool

	Notice      string
	TakeoverOff bool
	Error       string

	Paused bool
	Reason string

	Approval    Approval
	HasApproval bool

	// Reply streams in verbatim. Whether it overflows its collapsed lines (and so earns an
	// expand control) is measured by the GTK side, where the text is laid out anyway.
	Reply    string
	Expanded bool
	// ReplyTurn and ReplyFinal identify the stream: within one turn, until the final
	// message, a reply only grows.
	ReplyTurn  int
	ReplyFinal bool

	Entry    bool
	Close    bool
	Keyboard Keyboard
}

// Answerable reports whether a control bound to question id may answer it now: the same
// question is on screen and still live (not answered, expired or paused).
func (s Scene) Answerable(id string) bool {
	return id != "" && s.HasApproval && s.Approval.Enabled && s.Approval.ID == id
}

// Present maps a view to its scene. It never trims, escapes or rewrites text, and it does
// no work proportional to text length beyond copying string headers.
func Present(v hudmodel.View) Scene {
	if !v.Visible {
		if !v.Yolo {
			return Scene{Shape: Hidden}
		}
		return Scene{Shape: Island, Field: dots.Rest, Accent: style.HUDMuted, Yolo: true}
	}
	if v.EntryOpen {
		// A new request supersedes whatever the last turn left on screen.
		return Scene{
			Shape: Panel, Field: dots.Rest, Accent: style.HUDMuted,
			Entry: true, Close: true, Keyboard: KeyboardOnDemand, Yolo: v.Yolo,
		}
	}
	s := Scene{
		StateClass: stateClass(v.State),
		Field:      fieldMode(v.State),
		Accent:     accent(v.State),
		Label:      label(v.State),
		Notice:     v.Notice,
		Error:      v.Error,
		Reply:      v.AssistantMessage,
		ReplyTurn:  v.Turn,
		ReplyFinal: v.AssistantComplete,
		Yolo:       v.Yolo,
	}
	content := false // the header carries a line of live content instead of the status
	switch v.State {
	case core.StateListening, core.StateTranscribing:
		s.Stable, s.Tentative = v.Stable, v.Tentative
		content = s.Stable != "" || s.Tentative != ""
	case core.StateActing:
		if v.HasStep && v.Step.Title != "" {
			s.Label = v.Step.Title
			content = true
		}
	case core.StatePaused:
		s.Paused = true
		s.Reason = v.Reason
		if s.Reason == "" {
			s.Reason = copybook.Text(copybook.HUDPauseFallback)
		}
	}
	switch {
	case v.StepCount > 0 && v.State.Busy():
		s.Count = copybook.StepN(v.StepCount)
	case v.State == core.StateDone && v.HasUsage && v.Usage.Steps > 0:
		s.Count = copybook.Steps(v.Usage.Steps)
	}
	if v.HasApproval {
		s.HasApproval = true
		s.Approval = Approval{
			ID: v.Approval.ID, Title: v.Approval.Title, Detail: v.Approval.Detail, Risk: v.Approval.Risk,
			// Buttons and keys exist only for a live question: never while paused, and
			// never again once answered or expired.
			Enabled: v.State == core.StateWaiting && !v.Approval.Answered && !v.Approval.Expired,
		}
	}
	s.Expanded = s.Reply != "" && v.Expanded

	switch {
	case s.HasApproval || s.Paused || s.Reply != "" || s.Notice != "" || s.Error != "":
		s.Shape = Panel
	case content:
		s.Shape = Banner
	default:
		s.Shape = Island
	}
	// The takeover warning rides along in an open panel; on its own it never opens one,
	// so a busy island stays an island.
	s.TakeoverOff = s.Shape == Panel && v.State.Busy() && v.Health.Takeover != ""
	// The close control dismisses without cancelling; it belongs to a resting panel only.
	s.Close = s.Shape == Panel && !v.State.Busy()
	if s.HasApproval && s.Approval.Enabled {
		s.Keyboard = KeyboardOnDemand
	}
	return s
}

func stateClass(s core.State) string {
	if _, ok := style.Accent(s); !ok {
		return ""
	}
	return style.StateClass(s)
}

func accent(s core.State) style.RGB {
	if c, ok := style.Accent(s); ok {
		return c.Glow
	}
	return style.HUDMuted
}

func fieldMode(s core.State) dots.Mode {
	switch s {
	case core.StateListening:
		return dots.Voice
	case core.StateTranscribing, core.StateThinking, core.StateActing:
		return dots.Work
	case core.StateDone, core.StateError:
		return dots.Settle
	default:
		return dots.Rest
	}
}

func label(s core.State) string {
	switch s {
	case core.StateListening:
		return copybook.Text(copybook.HUDListening)
	case core.StateTranscribing:
		return copybook.Text(copybook.HUDTranscribing)
	case core.StateThinking:
		return copybook.Text(copybook.HUDThinking)
	case core.StateActing:
		return copybook.Text(copybook.HUDActing)
	case core.StateWaiting:
		return copybook.Text(copybook.HUDWaiting)
	case core.StatePaused:
		return copybook.Text(copybook.HUDPaused)
	case core.StateDone:
		return copybook.Text(copybook.HUDDone)
	case core.StateError:
		return copybook.Text(copybook.HUDError)
	default:
		return ""
	}
}
