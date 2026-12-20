package copybook

// HUD copy: status labels, notices, the entry prompt, action names and accessible names.
// Anything the backend already phrases (step titles, approval title/detail/risk, notice and
// error text, pause reasons) is shown literally and has no key here; only a fallback is kept
// for text that can be empty.
const (
	// Status labels, one per core.State. Ongoing states end in "…".
	HUDListening    Key = "Listening…"
	HUDTranscribing Key = "Transcribing…"
	HUDThinking     Key = "Thinking…"
	HUDActing       Key = "Working…"
	HUDWaiting      Key = "Approval needed"
	HUDPaused       Key = "Paused"
	HUDDone         Key = "Done"
	HUDError        Key = "Something went wrong"

	// HUDPauseFallback is the paused reason when EvState carries no text.
	HUDPauseFallback Key = "You took over the mouse or keyboard"
	// HUDTakeoverOff warns that physical-input watching is off and takeover cannot pause a turn.
	HUDTakeoverOff Key = "Takeover detection is off"
	// HUDEntryPrompt is the placeholder in the text entry.
	HUDEntryPrompt Key = "Type a request…"
	HUDYolo        Key = "Yolo mode"

	// Action names on buttons. HUDClose doubles as the close button's accessible name.
	HUDAllow    Key = "Allow"
	HUDDeny     Key = "Deny"
	HUDResume   Key = "Resume"
	HUDStop     Key = "Stop"
	HUDClose    Key = "Close"
	HUDExpand   Key = "Expand"
	HUDCollapse Key = "Collapse"

	// Accessible names for the capsule, the entry and the icon-only expand control.
	HUDA11yCapsule       Key = "fazai status"
	HUDA11yEntry         Key = "Type a request"
	HUDA11yExpandReply   Key = "Expand reply"
	HUDA11yCollapseReply Key = "Collapse reply"
)
