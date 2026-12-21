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

// secretValues returns the credential values present in env (KEY=VALUE entries). Names are
// compared as the platform compares them (envFold), so on Windows "Https_Proxy" is a secret too.
func secretValues(env []string) []string {
	secret := make(map[string]bool, len(secretEnv))
	for k := range secretEnv {
		secret[envFold(k)] = true
	}
	var out []string
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && secret[envFold(k)] && v != "" {
			out = append(out, v)
		}
	}
	return out
}

// sanitizedEnv builds the environment for the Claude process from base (KEY=VALUE entries).
// The result is deterministic (sorted) and always ends with the fazai-controlled variables.
//
// Names are matched as the platform matches them (envFold): on Windows "Path" and "PATH" are one
// variable, the last occurrence wins as in os/exec, it is emitted under its allowlisted spelling,
// and a case variant can neither slip past envDenied nor shadow a fazai-controlled value.
func sanitizedEnv(base []string) []string {
	allow := map[string]string{} // folded name -> spelling emitted
	for k := range envAllow {
		addEnvAllow(allow, k)
	}
	for _, k := range platformEnvAllow {
		addEnvAllow(allow, k)
	}
	type entry struct{ name, value string }
	kept := map[string]entry{}
	for _, kv := range base {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		if envDenied(k) {
			continue
		}
		f := envFold(k)
		if name, ok := allow[f]; ok {
			kept[f] = entry{name, v}
		} else if strings.HasPrefix(f, envFold("LC_")) {
			kept[f] = entry{k, v}
		}
	}
	// Fazai-controlled values win over anything inherited.
	kept[envFold("MCP_TOOL_TIMEOUT")] = entry{"MCP_TOOL_TIMEOUT", mcpToolTimeoutMS}
	// No update checks or telemetry round trips from a daemon child.
	kept[envFold("DISABLE_AUTOUPDATER")] = entry{"DISABLE_AUTOUPDATER", "1"}

	entries := make([]entry, 0, len(kept))
	for _, e := range kept {
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.name+"="+e.value)
	}
	return out
}

// addEnvAllow records an allowlisted name under its folded form. When two spellings fold
// together (HTTP_PROXY and http_proxy on Windows) the upper-case one is emitted, so the result
// does not depend on map order.
func addEnvAllow(allow map[string]string, name string) {
	f := envFold(name)
	if prev, ok := allow[f]; ok && prev == strings.ToUpper(prev) {
		return
	}
	allow[f] = name
}
