package copybook

import "github.com/nathabonfim59/fazai/internal/core"

// Agent display names, shared by the Settings picker and the Setup page's agent check, so
// the two pages never name the same agent differently. Claude has no key of its own here:
// it reuses the Setup check key, which is already the name `fazai doctor` prints.
const (
	AgentNameCodex    Key = "Codex"
	AgentNameOpenCode Key = "OpenCode"
	// AgentNameUnknown stands in for a kind this build doesn't know — a settings file
	// edited by hand can hold one — because the raw CLI id is jargon, not copy.
	AgentNameUnknown Key = "Unknown agent"
)

// AgentName is an agent's display name. The empty agent is Claude, the default.
func AgentName(a core.AgentKind) Key {
	switch a {
	case "", core.AgentClaude:
		return SetupCheckClaude
	case core.AgentCodex:
		return AgentNameCodex
	case core.AgentOpenCode:
		return AgentNameOpenCode
	}
	return AgentNameUnknown
}
