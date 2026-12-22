package settings

import (
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// Option is one segment of a choice: the value it stores, its label and any extra copy its
// accessible description needs beyond the row's shared title and hint.
type Option struct {
	Value  string
	Label  copybook.Key
	Detail copybook.Key
}

// The choices every settings UI offers, in the order shown.

// AgentOptions are the agents that can run the conversation.
func AgentOptions() []Option {
	return []Option{
		{Value: string(core.AgentClaude), Label: copybook.AgentName(core.AgentClaude)},
		{Value: string(core.AgentCodex), Label: copybook.AgentName(core.AgentCodex)},
		{Value: string(core.AgentOpenCode), Label: copybook.AgentName(core.AgentOpenCode)},
	}
}

// EffortOptions are the effort levels; "" is the agent's default.
func EffortOptions() []Option {
	return []Option{
		{Value: "", Label: copybook.SettingsEffortDefault},
		{Value: "low", Label: copybook.SettingsEffortLow},
		{Value: "medium", Label: copybook.SettingsEffortMedium},
		{Value: "high", Label: copybook.SettingsEffortHigh},
		{Value: "xhigh", Label: copybook.SettingsEffortXHigh},
		{Value: "max", Label: copybook.SettingsEffortMax},
	}
}

// ApprovalOptions are when fazai asks before acting.
func ApprovalOptions() []Option {
	return []Option{
		{Value: string(core.ApproveConsequential), Label: copybook.SettingsApproveImportant},
		{Value: string(core.ApproveEverything), Label: copybook.SettingsApproveEvery},
		{Value: string(core.ApproveNothing), Label: copybook.SettingsApproveCommands},
		{Value: string(core.ApproveYolo), Label: copybook.SettingsApproveYolo, Detail: copybook.SettingsYoloWarning},
	}
}

// EdgeOptions are the screen edges the HUD can sit on.
func EdgeOptions() []Option {
	return []Option{
		{Value: "top", Label: copybook.SettingsEdgeTop},
		{Value: "bottom", Label: copybook.SettingsEdgeBottom},
	}
}
