package agent

import (
	"sort"
	"strings"
)

// mcpToolTimeoutMS lets one MCP tools/call block for a user approval (up to 120 s) and a long
// action without Claude giving up on it.
const mcpToolTimeoutMS = "600000"

// envAllow lists variables the Claude CLI needs for the user's subscription login, proxies and
// locale. Everything else is dropped: the allowlist is the safe default for a daemon whose
// environment may hold unrelated secrets.
var envAllow = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true,
	"LANG": true, "LANGUAGE": true, "TZ": true, "TERM": true, "COLORTERM": true,
	"TMPDIR": true, "XDG_CONFIG_HOME": true, "XDG_DATA_HOME": true, "XDG_STATE_HOME": true,
	"XDG_CACHE_HOME": true, "XDG_RUNTIME_DIR": true,
	// Subscription login: a config dir override and the long-lived `claude setup-token` token.
	"CLAUDE_CONFIG_DIR": true, "CLAUDE_CODE_OAUTH_TOKEN": true,
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "NO_PROXY": true, "ALL_PROXY": true,
	"http_proxy": true, "https_proxy": true, "no_proxy": true, "all_proxy": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true, "NODE_EXTRA_CA_CERTS": true,
}

// envDenied reports variables that must never reach Claude even if an allowlist entry or a
// future edit would let them through: API keys and provider overrides bypass subscription
// billing, so they are refused by name and by pattern.
func envDenied(key string) bool {
	k := strings.ToUpper(key)
	switch {
	case strings.HasPrefix(k, "ANTHROPIC_"):
		return true
	case strings.HasSuffix(k, "_API_KEY"), strings.HasSuffix(k, "_AUTH_TOKEN"):
		return true
	case strings.HasPrefix(k, "CLAUDE_CODE_USE_"), strings.HasPrefix(k, "CLAUDE_CODE_SKIP_"):
		return true
	case strings.HasPrefix(k, "AWS_"), strings.HasPrefix(k, "GOOGLE_"), strings.HasPrefix(k, "AZURE_"):
		return true
	case strings.HasPrefix(k, "CLOUD_ML_"), strings.HasPrefix(k, "VERTEX_"), strings.HasPrefix(k, "BEDROCK_"):
		return true
	}
	return false
}

// secretEnv names kept variables whose values are credentials (the subscription token, proxy
// URLs that may embed a password) and must never be echoed into an error message.
var secretEnv = map[string]bool{
	"CLAUDE_CODE_OAUTH_TOKEN": true,
	"HTTP_PROXY":              true, "HTTPS_PROXY": true, "ALL_PROXY": true,
	"http_proxy": true, "https_proxy": true, "all_proxy": true,
}

// secretValues returns the credential values present in env (KEY=VALUE entries).
func secretValues(env []string) []string {
	var out []string
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && secretEnv[k] && v != "" {
			out = append(out, v)
		}
	}
	return out
}

// sanitizedEnv builds the environment for the Claude process from base (KEY=VALUE entries).
// The result is deterministic (sorted) and always ends with the fazai-controlled variables.
func sanitizedEnv(base []string) []string {
	kept := map[string]string{}
	for _, kv := range base {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		if envDenied(k) {
			continue
		}
		if envAllow[k] || strings.HasPrefix(k, "LC_") {
			kept[k] = v
		}
	}
	// Fazai-controlled values win over anything inherited.
	kept["MCP_TOOL_TIMEOUT"] = mcpToolTimeoutMS
	// No update checks or telemetry round trips from a daemon child.
	kept["DISABLE_AUTOUPDATER"] = "1"

	keys := make([]string, 0, len(kept))
	for k := range kept {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+kept[k])
	}
	return out
}
