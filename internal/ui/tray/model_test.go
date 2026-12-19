package tray

import (
	"reflect"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
)

func TestActionIDs(t *testing.T) {
	want := map[Action]int32{
		Talk:            1,
		TypeRequest:     2,
		NewConversation: 3,
		Open:            4,
		ToggleYolo:      5,
		PauseResume:     6,
		Quit:            7,
	}
	for a, id := range want {
		if int32(a) != id {
			t.Errorf("action %d = %d, want %d", id, int32(a), id)
		}
	}
}

func TestTitle(t *testing.T) {
	for _, s := range []Snapshot{{}, {State: core.StateListening}, {State: core.StateActing, Yolo: true}} {
		if got := s.Title(); got != "fazai" {
			t.Errorf("Snapshot{%+v}.Title() = %q, want fazai", s, got)
		}
	}
}

func TestItemsOrder(t *testing.T) {
	want := []Action{Talk, TypeRequest, NewConversation, Open, ToggleYolo, PauseResume, Quit}
	for _, state := range []core.State{core.StateIdle, core.StateListening, core.StateThinking, core.StatePaused} {
		items := Snapshot{State: state, Yolo: true}.Items()
		if len(items) != len(want) {
			t.Fatalf("state %q: %d items, want %d", state, len(items), len(want))
		}
		for i, a := range want {
			if items[i].Action != a {
				t.Errorf("state %q: item %d action = %d, want %d", state, i, items[i].Action, a)
			}
		}
	}
}

// TestItemLabelsEnabledAndChecked covers every state and both Yolo values: terminal states
// allow Talk and TypeRequest, listening swaps Talk to Stop listening, PauseResume follows
// the turn state, and only Yolo mode is ever checked.
func TestItemLabelsEnabledAndChecked(t *testing.T) {
	terminal := map[core.State]bool{
		core.StateIdle: true, core.StateDone: true, core.StateError: true,
	}
	states := []core.State{
		core.StateIdle, core.StateListening, core.StateTranscribing, core.StateThinking,
		core.StateActing, core.StateWaiting, core.StatePaused, core.StateDone,
		core.StateError, core.State("unrecognized"),
	}
	for _, state := range states {
		for _, yolo := range []bool{false, true} {
			items := Snapshot{State: state, Yolo: yolo}.Items()
			if len(items) != 7 {
				t.Fatalf("state %q yolo %v: %d items, want 7", state, yolo, len(items))
			}
			term := terminal[state]
			listening := state == core.StateListening

			wantTalkLabel := "Talk"
			if listening {
				wantTalkLabel = "Stop listening"
			}
			wantPauseLabel := "Pause"
			if state == core.StatePaused {
				wantPauseLabel = "Resume"
			}
			wantPauseEnabled := state == core.StateThinking || state == core.StateActing || state == core.StatePaused

			want := []Item{
				{Action: Talk, Label: wantTalkLabel, Enabled: term || listening},
				{Action: TypeRequest, Label: "Type a request", Enabled: term},
				{Action: NewConversation, Label: "New conversation", Enabled: true},
				{Action: Open, Label: "Open fazai", Enabled: true},
				{Action: ToggleYolo, Label: "Yolo mode", Enabled: true, Checked: yolo},
				{Action: PauseResume, Label: wantPauseLabel, Enabled: wantPauseEnabled},
				{Action: Quit, Label: "Quit", Enabled: true},
			}
			if !reflect.DeepEqual(items, want) {
				t.Errorf("state %q yolo %v:\n got %+v\nwant %+v", state, yolo, items, want)
			}

			for _, it := range items {
				if it.Checked && (!yolo || it.Action != ToggleYolo) {
					t.Errorf("state %q yolo %v: item %d checked; only Yolo mode may be checked", state, yolo, it.Action)
				}
			}
		}
	}
}

// TestItemsSliceIsCallers proves the returned slice cannot alias snapshot state: editing
// one result leaves later calls untouched.
func TestItemsSliceIsCallers(t *testing.T) {
	s := Snapshot{State: core.StateIdle, Yolo: true}
	first := s.Items()
	first[0] = Item{Action: Quit, Label: "mutated", Enabled: false}
	first = append(first, Item{Action: Quit, Label: "extra"})
	second := s.Items()
	if len(second) != 7 || second[0].Action != Talk || second[0].Label != "Talk" || !second[0].Enabled {
		t.Errorf("editing a returned slice changed the next call: %+v", second)
	}
	if second[4].Checked != true {
		t.Errorf("Yolo item lost its checked state: %+v", second[4])
	}
}
