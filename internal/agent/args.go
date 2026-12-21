package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"
)

// allowedToolPattern is the only tool family Claude may use; the init check enforces it again.
const allowedToolPattern = "mcp__fazai__*"

// toolPrefix is the namespace of fazai's MCP tools as Claude names them.
const toolPrefix = "mcp__fazai__"

const mcpServerName = "fazai"

var validEfforts = map[string]bool{"low": true, "medium": true, "high": true, "xhigh": true, "max": true}

// validate rejects option values that could change the shape of the command line.
func (o *Options) validate() error {
	if o.Socket == "" {
		return fmt.Errorf("agent: no fazai socket")
	}
	if o.SessionCapability == "" {
		return fmt.Errorf("agent: no session capability")
	}
	if o.Model != "" && !validToken(o.Model) {
		return fmt.Errorf("agent: invalid model %q", o.Model)
	}
	if o.Effort != "" && !validEfforts[o.Effort] {
		return fmt.Errorf("agent: invalid effort %q", o.Effort)
	}
	return nil
}

func validToken(s string) bool {
	if s == "" || strings.HasPrefix(s, "-") {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// resolveExecutable returns an absolute path for name, so a later change of working directory
// cannot change which binary runs.
func resolveExecutable(name, fallback string) (string, error) {
	if name == "" {
		name = fallback
	}
	if name == "" {
		return "", fmt.Errorf("agent: no executable")
	}
	// A slash makes a path on every platform; Windows also takes its own separator.
	if strings.ContainsRune(name, '/') || strings.ContainsRune(name, os.PathSeparator) {
		abs, err := filepath.Abs(name)
		if err != nil {
			return "", fmt.Errorf("resolve %s: %w", name, err)
		}
		return abs, nil
	}
	p, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("find %s: %w", name, err)
	}
	return filepath.Abs(p)
}

// mcpConfig is the --mcp-config JSON: one stdio server, the fazai binary in `mcp` mode. The
// socket and capability go in the server's own environment, so only that child sees them.
func mcpConfig(mcpExe, socket, capability string) (string, error) {
	cfg := map[string]any{
		"mcpServers": map[string]any{
			mcpServerName: map[string]any{
				"type":    "stdio",
				"command": mcpExe,
				"args":    []string{"mcp"},
				"env": map[string]string{
					"FAZAI_SOCKET":      socket,
					"FAZAI_MCP_SESSION": capability,
				},
			},
		},
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return "", fmt.Errorf("encode MCP config: %w", err)
	}
	return string(b), nil
}

// buildArgs returns the exact CLI flags: stream-json both ways with partial messages, no
// built-in tools, only fazai's MCP server, default permission mode, and nothing persisted.
func buildArgs(o Options, mcpJSON string) []string {
	args := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		"--tools", "",
		"--strict-mcp-config",
		"--mcp-config", mcpJSON,
		"--allowedTools", allowedToolPattern,
		"--permission-mode", "default",
		"--append-system-prompt", systemPromptWithSuffix(o.PromptSuffix),
		"--no-session-persistence",
	}
	if o.Model != "" {
		args = append(args, "--model", o.Model)
	}
	if o.Effort != "" {
		args = append(args, "--effort", o.Effort)
	}
	return args
}
