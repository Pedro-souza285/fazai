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
		{Value: string(core.EffortDefault), Label: copybook.SettingsEffortDefault},
		{Value: string(core.EffortLow), Label: copybook.SettingsEffortLow},
		{Value: string(core.EffortMedium), Label: copybook.SettingsEffortMedium},
		{Value: string(core.EffortHigh), Label: copybook.SettingsEffortHigh},
		{Value: string(core.EffortXHigh), Label: copybook.SettingsEffortXHigh},
		{Value: string(core.EffortMax), Label: copybook.SettingsEffortMax},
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
		{Value: string(core.HUDTop), Label: copybook.SettingsEdgeTop},
		{Value: string(core.HUDBottom), Label: copybook.SettingsEdgeBottom},
	}
}
