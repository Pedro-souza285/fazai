//go:build !windows

package health

import (
	"github.com/nathabonfim59/fazai/internal/agent"
)

// lookupAgent finds an agent CLI the way sessions do: the daemon's PATH, then the per-user install
// folders a systemd --user service's PATH usually lacks. env is unused on Linux.
func lookupAgent(name string, _ []string) (agentProgram, error) {
	p, err := agent.LookPath(name)
	if err != nil {
		return agentProgram{}, err
	}
	return agentProgram{exe: p}, nil
}

// lookupCodex is the Codex runtime resolver, so PATH shims (mise and similar) resolve exactly as
// sessions see them before the private cwd is entered.
func lookupCodex(name string, _ []string) (agentProgram, error) {
	p, err := agent.ResolveCodexExecutable(name)
	if err != nil {
		return agentProgram{}, err
	}
	return agentProgram{exe: p}, nil
}

// userHomeVar names the variable CLIs take the user's home folder from.
const userHomeVar = "HOME"

// openCodePlatformEnv adds nothing on Linux: HOME and the XDG variables already point OpenCode at
// the private tree.
func openCodePlatformEnv(env []string, _ map[string]string) []string { return env }

// envLastWins is false on Linux: envValue keeps its first-match behavior.
const envLastWins = false

// envKeyEqual compares environment keys as Linux does: exactly.
func envKeyEqual(a, b string) bool { return a == b }

// unsupportedLauncher reports a CLI found in a form fazai can't start; Linux runs any executable.
func unsupportedLauncher(error) bool { return false }
