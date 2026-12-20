// Package tray is the GTK-free model and icon source for fazai's StatusNotifierItem.
// Snapshot is an immutable view of what the tray should show; Items and Pixmaps derive the
// menu and icon set from it, while the D-Bus transport lives beside this package's files.
package tray

import (
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// Action is a tray menu action id. The numeric values are shared with the D-Bus menu
// transport and must stay stable: the menu layout sends them as menu item ids.
type Action int32

const (
	Talk            Action = 1
	TypeRequest     Action = 2
	NewConversation Action = 3
	Open            Action = 4
	ToggleYolo      Action = 5
	PauseResume     Action = 6
	Quit            Action = 7
)

// Item is one menu entry. Checked marks a toggle that is currently on; Enabled false means
// the action is unavailable in this state and must not be dispatched.
type Item struct {
	Action  Action
	Label   string
	Enabled bool
	Checked bool
}

// Snapshot is what the tray currently shows. It is a value: callers may build a new one
// from controller state and settings without touching the transport.
type Snapshot struct {
	State core.State
	Yolo  bool
}

// Title is the tray item's accessible title.
func (s Snapshot) Title() string { return copybook.Text(copybook.TrayTitle) }

// Items returns the menu entries in their fixed display order. The returned slice is the
// caller's to keep; its contents never alias model state.
func (s Snapshot) Items() []Item {
	terminal := s.State == core.StateIdle || s.State == core.StateDone || s.State == core.StateError
	listening := s.State == core.StateListening

	talkLabel := copybook.Text(copybook.TrayTalk)
	if listening {
		talkLabel = copybook.Text(copybook.TrayStopListening)
	}

	pauseLabel := copybook.Text(copybook.TrayPause)
	if s.State == core.StatePaused {
		pauseLabel = copybook.Text(copybook.TrayResume)
	}
	pauseEnabled := s.State == core.StateThinking || s.State == core.StateActing || s.State == core.StatePaused

	return []Item{
		{Action: Talk, Label: talkLabel, Enabled: terminal || listening},
		{Action: TypeRequest, Label: copybook.Text(copybook.TrayTypeRequest), Enabled: terminal},
		{Action: NewConversation, Label: copybook.Text(copybook.TrayNewConversation), Enabled: true},
		{Action: Open, Label: copybook.Text(copybook.TrayOpen), Enabled: true},
		{Action: ToggleYolo, Label: copybook.Text(copybook.TrayYoloMode), Enabled: true, Checked: s.Yolo},
		{Action: PauseResume, Label: pauseLabel, Enabled: pauseEnabled},
		{Action: Quit, Label: copybook.Text(copybook.TrayQuit), Enabled: true},
	}
}
