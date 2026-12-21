package copybook

import "errors"

// Tray copy: the menu title, action labels and the dynamic labels a state swaps in.
// Other controller failures stay backend text; only the Yolo refusal below has its own copy.
const (
	TrayTitle Key = "fazai"

	TrayTalk            Key = "Talk"
	TrayStopListening   Key = "Stop listening"
	TrayTypeRequest     Key = "Type a request"
	TrayNewConversation Key = "New conversation"
	TrayOpen            Key = "Open fazai"
	TrayYoloMode        Key = "Yolo mode"
	TrayPause           Key = "Pause"
	TrayResume          Key = "Resume"
	TrayQuit            Key = "Quit"
)

// YoloRequiresIdle says why Yolo mode was not turned on; the tray and the Settings page share it.
const YoloRequiresIdle Key = "Yolo mode can be turned on when fazai is idle."

// YoloRefusal is the copy for a settings error that refuses Yolo mode because a turn is
// running, or "" for nil and every other error. The backend marks that error with a
// YoloRequiresIdle method, so no UI package depends on the backend's error type.
func YoloRefusal(err error) string {
	var refusal interface{ YoloRequiresIdle() bool }
	if errors.As(err, &refusal) && refusal.YoloRequiresIdle() {
		return Text(YoloRequiresIdle)
	}
	return ""
}
