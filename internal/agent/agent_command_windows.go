package agent

import (
	"fmt"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// resolveAgentCommand resolves an agent CLI with winsys.ResolveAgent: an absolute .exe, or an
// npm .cmd shim turned into node.exe plus its script, looked up in env's PATH (never the
// current directory). The prefix's first element is always an absolute .exe.
func resolveAgentCommand(name, fallback string, env []string) ([]string, error) {
	if name == "" {
		name = fallback
	}
	cmd, err := winsys.ResolveAgent(name, env)
	if err != nil {
		return nil, fmt.Errorf("agent: %w", err)
	}
	return cmd.Argv(), nil
}
