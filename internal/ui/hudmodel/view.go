package hudmodel

import (
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

// View is an immutable-by-value snapshot for the HUD. HasStep and HasApproval
// distinguish absent values from their zero values.
type View struct {
	Visible      bool
	State        core.State
	Conversation string
	Turn         int
	Reason       string

	Level     float64
	Stable    string
	Tentative string

	UserMessage       string
	AssistantMessage  string
	AssistantComplete bool

	Step      Step
	HasStep   bool
	StepCount int

	Approval    Approval
	HasApproval bool

	Notice string
	Error  string
	Usage  core.Usage
	// HasUsage is false until the turn reports usage.
	HasUsage bool
	Health   core.Health

	EntryOpen bool
	Expanded  bool
	Hovered   bool
	Yolo      bool

	// NextDeadline is when the host should call Tick. HasDeadline is false when
	// no timeout is needed. Approval expiry never causes an automatic approval.
	NextDeadline time.Time
	HasDeadline  bool
}

// Step is the HUD-relevant, pointer-free snapshot of a core.Step.
type Step struct {
	ID     string
	Tool   string
	Title  string
	Detail string
	Status core.StepStatus
	Error  string
}

// Approval is the HUD-relevant, pointer-free snapshot of a core.Approval.
type Approval struct {
	ID       string
	StepID   string
	Title    string
	Detail   string
	Risk     string
	Expires  time.Time
	Answered bool
	Expired  bool
}
