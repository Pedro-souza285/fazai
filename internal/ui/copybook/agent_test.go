package copybook_test

import (
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// TestAgentName pins the one name mapping every page shares: the empty agent is Claude,
// the default; Claude reuses the Setup check key verbatim, so the doctor name and the
// display name cannot drift apart.
func TestAgentName(t *testing.T) {
	for agent, want := range map[core.AgentKind]copybook.Key{
		"":                  copybook.SetupCheckClaude,
		core.AgentClaude:    copybook.SetupCheckClaude,
		core.AgentCodex:     copybook.AgentNameCodex,
		core.AgentOpenCode:  copybook.AgentNameOpenCode,
		core.AgentKind("x"): copybook.AgentNameUnknown,
	} {
		if got := copybook.AgentName(agent); got != want {
			t.Errorf("AgentName(%q) = %q, want %q", agent, got, want)
		}
	}
	if copybook.Text(copybook.SetupCheckClaude) != "Claude Code" {
		t.Errorf("SetupCheckClaude = %q, want the doctor's name", copybook.SetupCheckClaude)
	}
}

// TestAgentNameCopy enforces the copy rules over the agent names: nonempty, sentence
// case material with no exclamation marks or ASCII dot dots, single line, trimmed.
func TestAgentNameCopy(t *testing.T) {
	for _, k := range []copybook.Key{copybook.SetupCheckClaude, copybook.AgentNameCodex,
		copybook.AgentNameOpenCode, copybook.AgentNameUnknown} {
		s := copybook.Text(k)
		if s == "" {
			t.Errorf("Text(%q) is empty", k)
			continue
		}
		if strings.ContainsAny(s, "!\n\t") || strings.Contains(s, "..") || s != strings.TrimSpace(s) {
			t.Errorf("Text(%q) = %q breaks the copy rules", k, s)
		}
	}
}
