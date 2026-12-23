package winhud

import "github.com/nathabonfim59/fazai/internal/core"

// hudSettings is what the HUD shows of the settings: the edge the capsule hangs from, whether
// the overlay draws, and the Yolo marker. A save and its EvSettings echo both arrive, so the
// loop compares against the last applied values before touching anything.
type hudSettings struct {
	edge    core.HUDEdge
	overlay bool
	yolo    bool
}

func settingsOf(s core.Settings) hudSettings {
	edge := s.HUDEdge
	if edge == "" {
		edge = core.DefaultSettings().HUDEdge
	}
	return hudSettings{edge: edge, overlay: s.ShowOverlay, yolo: s.Approvals == core.ApproveYolo}
}

// turnEnds reports the events that end a turn for the overlay: its pulses and annotations go.
func turnEnds(ev core.Event) bool {
	switch ev.Kind {
	case core.EvTurnDone, core.EvError, core.EvConversationReset:
		return true
	case core.EvState:
		return ev.State == core.StateIdle || ev.State == core.StateDone || ev.State == core.StateError
	}
	return false
}
