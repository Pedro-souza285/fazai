// Package core is the contract between fazai's brain (orchestrator: voice, Claude, tools) and its
// face (the GTK UI). The UI only calls Controller and renders Events; the orchestrator only
// publishes Events and draws through Overlay. Neither imports the other.
//
// Threading: Controller methods never block on the network or Claude (they enqueue and return);
// they are safe from any goroutine, including the GTK main thread. Overlay methods are called
// from orchestrator goroutines; the UI must marshal to its main thread itself.
package core

import (
	"context"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// State is what fazai is doing right now. The HUD's look follows it.
type State string

const (
	StateIdle         State = "idle"         // nothing running; HUD hidden (or showing the last reply)
	StateListening    State = "listening"    // recording the user's voice
	StateTranscribing State = "transcribing" // voice stopped, waiting for the final text
	StateThinking     State = "thinking"     // waiting on Claude
	StateActing       State = "acting"       // a step (tool) is running
	StateWaiting      State = "waiting"      // waiting for the user to approve a step
	StatePaused       State = "paused"       // the user touched mouse/keyboard; Resume or Cancel
	StateDone         State = "done"         // the turn finished; the reply is shown
	StateError        State = "error"        // the turn failed; Event.Text says why
)

// Busy reports whether a turn is in progress.
func (s State) Busy() bool {
	switch s {
	case StateListening, StateTranscribing, StateThinking, StateActing, StateWaiting, StatePaused:
		return true
	}
	return false
}

// EventKind names an Event.
type EventKind string

const (
	EvState             EventKind = "state"              // State (+ Text: optional reason)
	EvLevel             EventKind = "level"              // Level: microphone level 0..1, ~20 Hz while listening
	EvPartial           EventKind = "partial"            // Text: stable words so far; Tentative: words that may still change
	EvUserMessage       EventKind = "user_message"       // Text: what the user asked (final transcript or typed text)
	EvAssistantDelta    EventKind = "assistant_delta"    // Text: next chunk of the reply being streamed
	EvAssistantMessage  EventKind = "assistant_message"  // Text: one complete assistant message (replaces the deltas)
	EvStepStarted       EventKind = "step_started"       // Step
	EvStepFinished      EventKind = "step_finished"      // Step (Status ok/failed/denied)
	EvApprovalRequested EventKind = "approval_requested" // Approval
	EvApprovalResolved  EventKind = "approval_resolved"  // Approval (Outcome set)
	EvNotice            EventKind = "notice"             // Text: non-fatal warning for the HUD (e.g. takeover off)
	EvError             EventKind = "error"              // Text: what failed, in plain words
	EvTurnDone          EventKind = "turn_done"          // Usage
	EvConversationReset EventKind = "conversation_reset" // Conversation: new id
	EvHealth            EventKind = "health"             // Health changed
	EvModels            EventKind = "models"             // Models: answer to Controller.ListModels
	EvSettings          EventKind = "settings"           // settings changed (UI, tray or ctl); read Controller.Settings()
)

// Event is something the UI should render. Only the fields of its Kind are set.
type Event struct {
	Kind         EventKind
	At           time.Time
	Conversation string
	Turn         int // 1-based turn within the conversation

	State     State
	Text      string
	Tentative string
	Level     float64
	Step      *Step
	Approval  *Approval
	Usage     *Usage
	Health    *Health
	Models    *ModelList
}

// StepStatus is a step's outcome.
type StepStatus string

const (
	StepRunning StepStatus = "running"
	StepOK      StepStatus = "ok"
	StepFailed  StepStatus = "failed"
	StepDenied  StepStatus = "denied"
)

// Step is one tool call, described for humans.
type Step struct {
	ID     string
	Tool   string     // tool name, e.g. "click"
	Title  string     // plain words: "Clicking “Send”", "Looking at the screen"
	Detail string     // optional extra line (the exact command, the text being typed, …)
	Status StepStatus // running until finished
	Error  string
	Start  time.Time
	End    time.Time
	// Target, when set, is where on the desktop the step acts (for the overlay and HUD).
	Target *desktop.Point
}

// Approval is a question to the user about one consequential step.
type Approval struct {
	ID      string
	StepID  string
	Title   string // "Run a command?", "Send this message?"
	Detail  string // exactly what will happen (command line, recipient + text, …)
	Risk    string // short reason it needs approval
	Expires time.Time
	Outcome ApprovalOutcome
}

// ApprovalOutcome is how an approval ended. Everything but ApprovalAllowed refuses the step.
type ApprovalOutcome string

const (
	ApprovalPending ApprovalOutcome = ""        // still waiting for an answer
	ApprovalAllowed ApprovalOutcome = "allowed" // the user said yes
	ApprovalDenied  ApprovalOutcome = "denied"  // the user said no, or the task ended first
	ApprovalExpired ApprovalOutcome = "expired" // nobody answered in time
)

// Usage summarizes a finished turn.
type Usage struct {
	Duration  time.Duration
	Steps     int
	Model     string
	CostUSD   float64 // as reported by Claude Code (0 on a subscription)
	Cancelled bool
}

// Health is the setup status shown in the Setup page and as HUD notices. Empty string = OK.
type Health struct {
	Claude   string // the selected agent CLI (Settings.Agent): "" or what's wrong ("codex isn't logged in")
	Hex      string // "" or "Hex isn't running", …
	Takeover string // "" or "add yourself to the input group", …
	Input    string // "" or "compositor has no virtual input"
	Capture  string // "" or "compositor has no screencopy"
	A11y     string // "" or "accessibility bus unavailable" (optional feature)
	Browser  string // "" when the fazai browser extension is connected, else why not (optional feature)
}

// Settings are the user's choices. The orchestrator persists them.
type Settings struct {
	Agent          AgentKind     `json:"agent"`           // which CLI does the work; "" = claude
	Model          string        `json:"model"`           // for Agent; "" = that CLI's default. OpenCode: "provider/model", vision models only
	Effort         Effort        `json:"effort"`          // for agents that support it
	Approvals      ApprovalMode  `json:"approvals"`       // when to ask before acting
	NeedTakeover   bool          `json:"need_takeover"`   // refuse to act without the evdev watcher
	ContinueWithin time.Duration `json:"continue_within"` // follow-ups within this keep the conversation
	Language       string        `json:"language"`        // dictation language hint, "" = Hex's setting
	ShowOverlay    bool          `json:"show_overlay"`    // draw click markers and annotations
	HUDEdge        HUDEdge       `json:"hud_edge"`        // where the HUD sits
	SpeakReplies   bool          `json:"speak_replies"`   // reserved (no TTS yet)
}

// Effort is how hard the model thinks, for agents that support it.
type Effort string

const (
	EffortDefault Effort = "" // the agent's own default
	EffortLow     Effort = "low"
	EffortMedium  Effort = "medium"
	EffortHigh    Effort = "high"
	EffortXHigh   Effort = "xhigh"
	EffortMax     Effort = "max"
)

// Valid reports whether e is one of the levels above.
func (e Effort) Valid() bool {
	switch e {
	case EffortDefault, EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax:
		return true
	}
	return false
}

// HUDEdge is the screen edge the HUD sits on.
type HUDEdge string

const (
	HUDTop    HUDEdge = "top"
	HUDBottom HUDEdge = "bottom"
)

// ApprovalMode is how often fazai asks before acting.
type ApprovalMode string

const (
	ApproveConsequential ApprovalMode = "consequential" // commands, sending, deleting, buying, submitting (default)
	ApproveEverything    ApprovalMode = "everything"    // every step that changes something
	ApproveNothing       ApprovalMode = "nothing"       // never ask (commands still ask)
	// ApproveYolo never asks, not even for run_command. Takeover and Esc still stop it; the HUD
	// shows it is on the whole time.
	ApproveYolo ApprovalMode = "yolo"
)

// AgentKind is the CLI that runs the conversation, always on the user's own subscription/login.
type AgentKind string

const (
	AgentClaude   AgentKind = "claude"   // Claude Code (`claude -p`), the default
	AgentCodex    AgentKind = "codex"    // OpenAI Codex CLI, ChatGPT login
	AgentOpenCode AgentKind = "opencode" // OpenCode, any provider it is logged in to
)

// ModelInfo is one model an agent can run. Only models that accept images are listed: fazai
// works from screenshots.
type ModelInfo struct {
	ID      string // what goes in Settings.Model
	Name    string // human name, e.g. "GPT-6 Astra"
	Default bool   // the model used when Settings.Model is empty (for OpenCode, the vision model fazai picks)
}

// ModelList answers Controller.ListModels.
type ModelList struct {
	Agent  AgentKind
	Models []ModelInfo
	Err    string // "" or why the list couldn't be read ("opencode isn't installed")
}

// DefaultSettings are used on first run.
func DefaultSettings() Settings {
	return Settings{
		Approvals:      ApproveConsequential,
		NeedTakeover:   true,
		ContinueWithin: 3 * time.Minute,
		ShowOverlay:    true,
		HUDEdge:        HUDTop,
	}
}

// Role is who said a Message.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleStep      Role = "step"
)

// Message is one entry of a conversation's history.
type Message struct {
	Role Role
	Text string
	Step *Step
	At   time.Time
}

// Conversation is a sequence of turns sharing one Claude session.
type Conversation struct {
	ID       string
	Title    string // first request, shortened
	Started  time.Time
	Updated  time.Time
	Messages []Message
}

// ConversationInfo is a history list entry.
type ConversationInfo struct {
	ID      string
	Title   string
	Started time.Time
	Updated time.Time
	Turns   int
}

// Status is everything the UI needs to draw itself from scratch.
type Status struct {
	State        State
	Conversation Conversation
	Pending      *Approval // the approval waiting for an answer, if any
	Health       Health
	Settings     Settings
}

// Controller is what the UI (and `fazai ctl`) can ask of fazai.
type Controller interface {
	Listen()          // start voice capture
	StopListening()   // stop voice capture and send what was said
	CancelListening() // stop voice capture and discard it
	Submit(text string)
	Cancel() // stop the current turn now
	Pause()  // pause a thinking or acting turn, as a takeover does (no-op otherwise)
	Resume() // continue after a pause
	Answer(approvalID string, allow bool)
	NewConversation()

	// Subscribe returns a buffered channel of events and a function to stop. Slow subscribers lose
	// EvLevel/EvPartial/EvAssistantDelta events first; other kinds are never dropped.
	Subscribe() (<-chan Event, func())
	Status() Status

	Settings() Settings
	UpdateSettings(Settings) error
	Conversations() ([]ConversationInfo, error)
	LoadConversation(id string) (Conversation, error)
	DeleteConversation(id string) error
	// Recheck re-runs the setup checks (Health); the result arrives as EvHealth.
	Recheck()
	// ListModels asks for the vision-capable models of an agent; the answer arrives as EvModels.
	ListModels(agent AgentKind)
}

// AnnotationKind is the shape of an overlay annotation.
type AnnotationKind string

const (
	AnnCircle    AnnotationKind = "circle"    // ellipse around Rect (teach mode: "click here")
	AnnRect      AnnotationKind = "rect"      // rounded rectangle around Rect
	AnnArrow     AnnotationKind = "arrow"     // arrow From → To
	AnnLabel     AnnotationKind = "label"     // text bubble at From (Text)
	AnnHighlight AnnotationKind = "highlight" // dim everything except Rect
)

// Annotation is a drawing on top of the desktop. Coordinates are desktop logical.
type Annotation struct {
	Kind  AnnotationKind
	Rect  desktop.Rect
	From  desktop.Point
	To    desktop.Point
	Text  string
	Color string        // "accent" (default), "warn", "ok"
	TTL   time.Duration // 0 = until cleared or the turn ends
}

// PulseKind is the kind of "fazai is about to act here" marker.
type PulseKind string

const (
	PulseClick  PulseKind = "click"
	PulseDouble PulseKind = "double"
	PulseRight  PulseKind = "right"
	PulseDrag   PulseKind = "drag"
	PulseScroll PulseKind = "scroll"
	PulseType   PulseKind = "type"
)

// Overlay is fazai's drawing surface over the desktop, implemented by the UI.
type Overlay interface {
	// Annotate draws an annotation and returns its id.
	Annotate(a Annotation) string
	// ClearAnnotations removes one annotation, or all with "".
	ClearAnnotations(id string)
	// Pulse shows a short marker where fazai is about to act (≈300 ms before the input is sent).
	Pulse(p desktop.Point, kind PulseKind)
	// HideForCapture hides every fazai surface (HUD, overlay, windows) so a screenshot shows only
	// the user's desktop, runs fn, then restores them. It must not return before the hidden state
	// has been presented by the compositor. Nested calls are allowed.
	HideForCapture(ctx context.Context, fn func() error) error
	// PassThrough makes every fazai surface ignore pointer input while fn runs, so a click, drag
	// or scroll aimed at something under the HUD reaches that thing (screenshots never show the
	// HUD, so the agent can't know it is there). It must not return before the compositor has
	// applied the empty input regions. Nested calls are allowed.
	PassThrough(ctx context.Context, fn func() error) error
}

// NopOverlay is an Overlay that draws nothing (tests, headless runs).
type NopOverlay struct{}

func (NopOverlay) Annotate(Annotation) string                              { return "" }
func (NopOverlay) ClearAnnotations(string)                                 {}
func (NopOverlay) Pulse(desktop.Point, PulseKind)                          {}
func (NopOverlay) HideForCapture(_ context.Context, fn func() error) error { return fn() }
func (NopOverlay) PassThrough(_ context.Context, fn func() error) error    { return fn() }
