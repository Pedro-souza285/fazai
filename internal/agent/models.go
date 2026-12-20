package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/tools"
)

const (
	catalogCommandTimeout  = 10 * time.Second
	catalogHTTPTimeout     = 5 * time.Second
	catalogMaxCommandBytes = 4 << 20
	catalogMaxMetadataSize = 32 << 20
	catalogMemoryPrefix    = "fazai-catalog-"
	// Fixed public v2 catalog and static query matching OpenCode v2.5's own catalog fetch
	// (packages/core/src/models-dev.ts:710). No per-user values are sent.
	modelsDevAPIURL = "https://models.opencode.ai/experimental/v2.0/api.json?type=chat,decision,image,video,realtime,embedding,transcription&include=openai-codex,openai-chatgpt"
)

// openCodeMinPolicyVersion is the first release enforcing every policy action used below
// (websearch.use was added after the other actions, in v2.2.6).
var openCodeMinPolicyVersion = [3]int{2, 2, 6}

// openCodeCatalogConfig is the complete user-level configuration visible to the catalog query.
// Its denies hard-block tool permissions and stop config, plugin, skill, MCP and web-search code
// supplied through integrations or config directories from running while the provider catalog is
// assembled. integration.use and integration.connect are deliberately not denied as wildcards:
// since v2.2.3 integration.use matches every provider integration, and in v2.5 integration.connect
// filters integration.list (the source of the stored-login metadata this read-only query needs)
// even though credential.list has no connect gate; denying either would hide the user's logins.
// Full sessions and credential imports keep their own connection denies elsewhere.
const openCodeCatalogConfig = `{
  "$schema": "https://opencode.ai/config.json",
  "update": "disable",
  "policies": [
    { "action": "tool.use", "resource": "*", "effect": "deny" },
    { "action": "plugin.use", "resource": "*", "effect": "deny" },
    { "action": "skill.use", "resource": "*", "effect": "deny" },
    { "action": "mcp.use", "resource": "*", "effect": "deny" },
    { "action": "websearch.use", "resource": "*", "effect": "deny" }
  ]
}
`

type catalogHTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

type catalogProcessFunc func(context.Context, tools.Cmd) (tools.CmdResult, error)

// catalogDeps keeps every external effect injectable so tests use fake executables and an
// in-process HTTP server: the real CLIs are never run in unit tests.
type catalogDeps struct {
	codexExe    string
	opencodeExe string
	env         []string
	httpDoer    catalogHTTPDoer
	metadataURL string
	runProcess  catalogProcessFunc

	commandTimeout time.Duration
	httpTimeout    time.Duration
	maxCommand     int
	maxMetadata    int64
}

func defaultCatalogDeps() catalogDeps {
	return catalogDeps{
		httpDoer:       &http.Client{Timeout: catalogHTTPTimeout},
		metadataURL:    modelsDevAPIURL,
		commandTimeout: catalogCommandTimeout,
		httpTimeout:    catalogHTTPTimeout,
		maxCommand:     catalogMaxCommandBytes,
		maxMetadata:    catalogMaxMetadataSize,
		runProcess:     tools.RunProcess,
	}
}

func (d catalogDeps) withDefaults() catalogDeps {
	if d.runProcess == nil {
		d.runProcess = tools.RunProcess
	}
	if d.httpDoer == nil {
		d.httpDoer = &http.Client{Timeout: catalogHTTPTimeout}
	}
	if d.metadataURL == "" {
		d.metadataURL = modelsDevAPIURL
	}
	if d.commandTimeout <= 0 {
		d.commandTimeout = catalogCommandTimeout
	}
	if d.httpTimeout <= 0 {
		d.httpTimeout = catalogHTTPTimeout
	}
	if d.maxCommand <= 0 {
		d.maxCommand = catalogMaxCommandBytes
	}
	if d.maxMetadata <= 0 {
		d.maxMetadata = catalogMaxMetadataSize
	}
	return d
}

func (d catalogDeps) baseEnv() []string {
	if d.env != nil {
		return d.env
	}
	return os.Environ()
}

// ListModels returns the models positively known to accept image input. For OpenCode, that
// requires explicit image input on an effective route whose protocol natively carries images in
// tool results (Responses, Messages or Interactions).
//
// The catalogs are deliberately partial evidence, not entitlement checks. Claude has no model
// listing command, so only its documented portable aliases are known and no alias is marked as
// the default. Codex --bundled is the catalog compiled into the CLI, not the caller's account
// catalog. Absence from either list therefore must not be treated by stale-model fallback as
// proof that a user-selected model is invalid. OpenCode's plain `models` output is authoritative
// for the provider/model IDs available to this installation but carries no capabilities, so each
// ID is admitted only when fresh models.dev metadata positively verifies image input on a native
// tool-result route.
//
// OpenCode has no one-shot native model.list API suitable here: a cold standalone server can
// answer before its catalog loads, and querying it still starts that server. Instead `models
// --standalone` runs with HOME, config, cache, state, runtime and temp locations in a private
// directory, project configuration disabled, and the minimal fazai config as its only user
// config. Stored CLI logins are consulted by naming the user's existing database through
// OPENCODE_DB; no turn or model request runs, and everything else OpenCode writes stays under
// the private data/state/cache/runtime directories. Providers defined only by user global
// config or plugins are intentionally absent rather than executed.
func ListModels(ctx context.Context, kind core.AgentKind) ([]core.ModelInfo, error) {
	return listModels(ctx, kind, defaultCatalogDeps())
}

func listModels(ctx context.Context, kind core.AgentKind, deps catalogDeps) ([]core.ModelInfo, error) {
	deps = deps.withDefaults()
	switch NormalizeKind(kind) {
	case core.AgentClaude:
		return claudeModelAliases(), nil
	case core.AgentCodex:
		return listCodexModels(ctx, deps)
	case core.AgentOpenCode:
		return listOpenCodeModels(ctx, deps)
	default:
		return nil, fmt.Errorf("unknown agent kind %q", sanitizeDiag(string(kind)))
	}
}

// claudeModelAliases is the complete alias set exposed by Claude Code 2.1.x. Claude does not
// report which alias is its default, so Default is false everywhere rather than guessed.
func claudeModelAliases() []core.ModelInfo {
	return []core.ModelInfo{
		{ID: "opus", Name: "Opus"},
		{ID: "sonnet", Name: "Sonnet"},
		{ID: "haiku", Name: "Haiku"},
		{ID: "fable", Name: "Fable"},
	}
}

// privateSubdirs creates each named 0700 memory-backed subdirectory under priv.
func privateSubdirs(priv *privateDir, names ...string) (map[string]string, error) {
	out := make(map[string]string, len(names))
	for _, name := range names {
		dir, err := priv.mkdir(name)
		if err != nil {
			return nil, err
		}
		out[name] = dir
	}
	return out, nil
}

func listCodexModels(ctx context.Context, deps catalogDeps) ([]core.ModelInfo, error) {
	exe, err := resolveExecutable(deps.codexExe, "codex")
	if err != nil {
		return nil, fmt.Errorf("codex model catalog: %w", err)
	}
	base := deps.baseEnv()
	priv, err := newPrivateDir(base, catalogMemoryPrefix)
	if err != nil {
		return nil, fmt.Errorf("codex model catalog: %w", err)
	}
	defer priv.remove()

	// A scratch HOME and CODEX_HOME keep user config, hooks, plugins and credentials out of a
	// bundled-catalog query. Codex requires the directory to exist. The bundled answer is not
	// account-specific. The cwd starts empty so no project instruction or config is discovered.
	dirs, err := privateSubdirs(priv, "cwd", "home", "config", "data", "state", "cache", "runtime", "tmp", "codex")
	if err != nil {
		return nil, fmt.Errorf("codex model catalog: %w", err)
	}
	env := codexChildEnv(base, codexDirs{
		home:      dirs["home"],
		config:    dirs["config"],
		data:      dirs["data"],
		state:     dirs["state"],
		cache:     dirs["cache"],
		runtime:   dirs["runtime"],
		tmp:       dirs["tmp"],
		codexHome: dirs["codex"],
	})
	env = append(env, "CODEX_SQLITE_HOME="+dirs["codex"], "NO_COLOR=1")
	out, err := runCatalogProgram(ctx, deps, "codex", exe, []string{"debug", "models", "--bundled"}, env, dirs["cwd"], true)
	if err != nil {
		return nil, err
	}
	models, err := parseCodexCatalog(out)
	if err != nil {
		return nil, fmt.Errorf("parse codex model catalog: %w", err)
	}
	return models, nil
}

func listOpenCodeModels(ctx context.Context, deps catalogDeps) ([]core.ModelInfo, error) {
	exe, err := resolveExecutable(deps.opencodeExe, "opencode")
	if err != nil {
		return nil, fmt.Errorf("opencode model catalog: %w", err)
	}
	base := deps.baseEnv()
	priv, err := newPrivateDir(base, catalogMemoryPrefix)
	if err != nil {
		return nil, fmt.Errorf("opencode model catalog: %w", err)
	}
	defer priv.remove()

	env, cwd, err := prepareOpenCodeIsolation(base, priv)
	if err != nil {
		return nil, fmt.Errorf("opencode model catalog: %w", err)
	}
	versionOut, err := runCatalogProgram(ctx, deps, "opencode", exe, []string{"--version"}, env, cwd, false)
	if err != nil {
		return nil, fmt.Errorf("check opencode version for model catalog: %w", err)
	}
	version, ok := parseOpenCodeVersion(versionOut)
	if !ok || !openCodeVersionAtLeast(version, openCodeMinPolicyVersion) {
		return nil, fmt.Errorf("opencode model catalog requires OpenCode v%d.%d.%d or newer", openCodeMinPolicyVersion[0], openCodeMinPolicyVersion[1], openCodeMinPolicyVersion[2])
	}
	out, err := runCatalogProgram(ctx, deps, "opencode", exe, []string{"models", "--standalone", "--log-level", "none"}, env, cwd, false)
	if err != nil {
		return nil, err
	}
	ids, err := parseOpenCodeIDs(out)
	if err != nil {
		return nil, fmt.Errorf("parse opencode model list: %w", err)
	}
	metadata, err := fetchOpenCodeMetadata(ctx, deps)
	if err != nil {
		return nil, err
	}
	return intersectOpenCodeModels(ids, metadata), nil
}

// prepareOpenCodeIsolation builds the only configuration and state tree the query may see:
// HOME, config, data, cache, state, runtime and temp all live in the private memory-backed
// root, the cwd is a separate empty directory, and both V2 project-config switches are off. The
// only explicit config file is the private minimal one. The single exception to private data is
// the stored-login database: when the user's existing OpenCode SQLite login database is present,
// OPENCODE_DB names its absolute path so the CLI can read stored logins (no turn or model request
// runs), while logs and newly created files go to the private data directory. If no such database
// exists the CLI uses the private default path.
func prepareOpenCodeIsolation(base []string, priv *privateDir) (env []string, cwd string, err error) {
	dirs, err := privateSubdirs(priv, "cwd", "home", "config-home", "config", "data-home", "cache-home", "state-home", "runtime", "tmp")
	if err != nil {
		return nil, "", err
	}
	configFile := filepath.Join(dirs["config"], "opencode.json")
	if err := os.WriteFile(configFile, []byte(openCodeCatalogConfig), 0o600); err != nil {
		return nil, "", fmt.Errorf("write isolated OpenCode config: %w", err)
	}
	dbPath, err := openCodeCatalogDB(base, dirs["data-home"])
	if err != nil {
		return nil, "", err
	}
	overrides := map[string]string{
		"HOME":                            dirs["home"],
		"XDG_CONFIG_HOME":                 dirs["config-home"],
		"XDG_DATA_HOME":                   dirs["data-home"],
		"XDG_CACHE_HOME":                  dirs["cache-home"],
		"XDG_STATE_HOME":                  dirs["state-home"],
		"XDG_RUNTIME_DIR":                 dirs["runtime"],
		"TMPDIR":                          dirs["tmp"],
		"OPENCODE_CONFIG_DIR":             dirs["config"],
		"OPENCODE_CONFIG":                 configFile,
		"OPENCODE_DB":                     dbPath,
		"OPENCODE_DISABLE_PROJECT_CONFIG": "1",
		"OPENCODE_CONFIG_PROJECT_DISABLE": "1",
		"OPENCODE_DISABLE_CLAUDE_CODE":    "1",
		"OPENCODE_DISABLE_AUTOUPDATE":     "1",
		"NO_COLOR":                        "1",
	}
	return catalogEnv(base, overrides), dirs["cwd"], nil
}

// openCodeCatalogDB picks OPENCODE_DB for the catalog query. A present source database is used by
// absolute path; a missing source or ":memory:" falls back to the private data directory. Access
// errors and non-regular paths are reported instead of silently hiding the user's login.
func openCodeCatalogDB(base []string, privateDataHome string) (string, error) {
	privateDB := filepath.Join(privateDataHome, "opencode", "opencode.db")
	source := openCodeSourceDB(base)
	if source == "" || source == ":memory:" {
		return privateDB, nil
	}
	abs, err := filepath.Abs(source)
	if err != nil {
		return "", fmt.Errorf("resolve OpenCode login database: %w", err)
	}
	info, statErr := os.Stat(abs)
	switch {
	case statErr == nil:
		if !info.Mode().IsRegular() {
			return "", errors.New("OpenCode login database path is not a regular file")
		}
		return abs, nil
	case errors.Is(statErr, os.ErrNotExist):
		return privateDB, nil
	default:
		return "", fmt.Errorf("cannot access OpenCode login database: %w", statErr)
	}
}

// openCodeSourceDB derives the source OpenCode V2 login database path from the unsanitized base
// environment: OPENCODE_DB (absolute, ":memory:", or relative to the data directory), then
// XDG_DATA_HOME, then HOME/.local/share. This is the same resolution the CLI uses for its usual
// opencode.db.
func openCodeSourceDB(base []string) string {
	dataDir := envValue(base, "XDG_DATA_HOME")
	home := envValue(base, "HOME")
	if dataDir == "" {
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if home == "" {
			return ""
		}
		dataDir = filepath.Join(home, ".local", "share")
	}
	dataDir = filepath.Join(dataDir, "opencode")
	var p string
	if db := envValue(base, "OPENCODE_DB"); db != "" {
		if db == ":memory:" || filepath.IsAbs(db) {
			return db
		}
		p = filepath.Join(dataDir, db)
	} else {
		p = filepath.Join(dataDir, "opencode.db")
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

func parseOpenCodeVersion(data []byte) (version [3]int, ok bool) {
	for _, field := range strings.Fields(string(data)) {
		field = strings.TrimPrefix(field, "v")
		parts := strings.Split(field, ".")
		if len(parts) != 3 {
			continue
		}
		valid := true
		for i, part := range parts {
			if part == "" {
				valid = false
				break
			}
			for j := 0; j < len(part); j++ {
				if part[j] < '0' || part[j] > '9' {
					valid = false
					break
				}
			}
			if !valid {
				break
			}
			n, err := strconv.Atoi(part)
			if err != nil || n < 0 {
				valid = false
				break
			}
			version[i] = n
		}
		if valid {
			return version, true
		}
	}
	return [3]int{}, false
}

func openCodeVersionAtLeast(version, minimum [3]int) bool {
	for i := range version {
		if version[i] != minimum[i] {
			return version[i] > minimum[i]
		}
	}
	return true
}

// catalogEnv starts from the session allowlist (so provider API keys and overrides are absent),
// removes Claude-only credentials and controls that other agent CLIs do not need, and adds only
// fazai-controlled isolation variables.
func catalogEnv(base []string, overrides map[string]string) []string {
	kept := map[string]string{}
	for _, kv := range sanitizedEnv(base) {
		if k, v, ok := strings.Cut(kv, "="); ok {
			switch k {
			case "CLAUDE_CONFIG_DIR", "CLAUDE_CODE_OAUTH_TOKEN", "MCP_TOOL_TIMEOUT", "DISABLE_AUTOUPDATER":
				continue
			}
			kept[k] = v
		}
	}
	for k, v := range overrides {
		kept[k] = v
	}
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

// runCatalogProgram runs one short metadata command through the reviewed shared process
// supervisor: its own process group is killed on cancellation and reaped after natural exit,
// output is bounded, and the returned error keeps both the context cause and any GroupKillError
// inspectable by callers.
func runCatalogProgram(ctx context.Context, deps catalogDeps, cli, exe string, args, env []string, dir string, includeStderr bool) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%s model catalog: %w", cli, err)
	}
	cctx, cancel := context.WithTimeout(ctx, deps.commandTimeout)
	defer cancel()

	argv := append([]string{exe}, args...)
	res, err := deps.runProcess(cctx, tools.Cmd{
		Argv:      argv,
		Env:       env,
		Dir:       dir,
		MaxOutput: deps.maxCommand,
		ReapGroup: true,
	})
	if err != nil {
		if ctx.Err() == nil && cctx.Err() != nil {
			return nil, fmt.Errorf("%s model catalog timed out: %w", cli, err)
		}
		return nil, fmt.Errorf("%s model catalog: %w", cli, err)
	}
	if res.OutputIncomplete || res.StdoutDropped > 0 {
		return nil, fmt.Errorf("%s model catalog output is incomplete or too large", cli)
	}
	if res.ExitCode != 0 {
		if includeStderr {
			if detail := sanitizeDiag(string(res.Stderr), secretValues(env)...); detail != "" {
				return nil, fmt.Errorf("%s model catalog failed: %s", cli, detail)
			}
		}
		return nil, fmt.Errorf("%s model catalog failed: exit status %d", cli, res.ExitCode)
	}
	return res.Stdout, nil
}

func decodeCatalogJSON(data []byte, v any) error {
	// json.Unmarshal validates the complete input as one JSON value without decoding trailing
	// data into interface{}, so malformed credential bytes cannot be copied there as secrets.
	return json.Unmarshal(data, v)
}

type codexCatalog struct {
	Models *[]codexCatalogEntry `json:"models"`
}

type codexCatalogEntry struct {
	Slug            string   `json:"slug"`
	DisplayName     string   `json:"display_name"`
	Visibility      string   `json:"visibility"`
	Priority        int      `json:"priority"`
	InputModalities []string `json:"input_modalities"`
	Default         bool     `json:"default"`
	IsDefault       bool     `json:"is_default"`
}

func (e codexCatalogEntry) explicitDefault() bool { return e.Default || e.IsDefault }

// parseCodexCatalog keeps picker-visible entries with explicit image input. Priority only
// preserves the catalog's picker order; it is never used to infer a default.
func parseCodexCatalog(data []byte) ([]core.ModelInfo, error) {
	var catalog codexCatalog
	if err := decodeCatalogJSON(data, &catalog); err != nil {
		return nil, err
	}
	if catalog.Models == nil {
		return nil, errors.New("missing or null models array")
	}
	entries := append([]codexCatalogEntry(nil), (*catalog.Models)...)
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Priority < entries[j].Priority })

	seen := map[string]bool{}
	defaultSeen := false
	out := make([]core.ModelInfo, 0, len(entries))
	for _, e := range entries {
		if e.Visibility != "list" || !hasImageInput(e.InputModalities) || !validToken(e.Slug) || seen[e.Slug] {
			continue
		}
		seen[e.Slug] = true
		name := sanitizeDiag(e.DisplayName)
		if name == "" {
			name = e.Slug
		}
		def := e.explicitDefault() && !defaultSeen
		defaultSeen = defaultSeen || def
		out = append(out, core.ModelInfo{ID: e.Slug, Name: name, Default: def})
	}
	return out, nil
}

type openCodeID struct {
	provider string
	model    string
	full     string
}

func parseOpenCodeIDs(data []byte) ([]openCodeID, error) {
	var lines []string
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		provider, model, ok := strings.Cut(line, "/")
		if !ok || provider == "" || model == "" || !validToken(line) || strings.ContainsAny(line, " \t\r") {
			return nil, errors.New("list is not provider/model lines")
		}
		lines = append(lines, line)
	}
	sort.Strings(lines)
	ids := make([]openCodeID, 0, len(lines))
	last := ""
	for _, line := range lines {
		if line == last {
			continue
		}
		last = line
		provider, model, _ := strings.Cut(line, "/")
		ids = append(ids, openCodeID{provider: provider, model: model, full: line})
	}
	return ids, nil
}

type openCodeProviderMetadata struct {
	ID     string                           `json:"id"`
	Models map[string]openCodeModelMetadata `json:"models"`
}

// openCodeModelMetadata decodes the v2 catalog fields needed to prove one chat route. A model
// entry that fails its own shape checks is omitted without discarding the rest of the catalog,
// matching OpenCode's per-model decode (packages/core/src/models-dev.ts:218-300).
type openCodeModelMetadata struct {
	ID             string
	Name           string
	Type           string
	Modalities     *openCodeModalities
	Routes         []openCodeAPIRoute
	RecommendedAPI json.RawMessage
	valid          bool
}

type openCodeModalities struct {
	Input []string
}

// openCodeAPIRoute preserves the catalog's API key order. v2 defines the first API entry as the
// model's default (packages/core/src/models-dev.ts:120), so a Go map would lose route order.
type openCodeAPIRoute struct {
	protocol string
	entry    openCodeAPIEntry
}

type openCodeAPIEntry struct {
	SDK        openCodeAPISDK
	Modalities *openCodeModalities
}

type openCodeAPISDK struct {
	AISDK      string
	OpenCodeAI string
}

type strictJSONObject struct {
	keys   []string
	values map[string]json.RawMessage
}

func (o strictJSONObject) raw(key string) (json.RawMessage, bool) {
	value, ok := o.values[key]
	return value, ok
}

// decodeStrictJSONObject reads one complete object, preserving key order and rejecting duplicate
// keys. The metadata fields it guards decide route selection, so ambiguity must fail closed.
func decodeStrictJSONObject(raw json.RawMessage) (strictJSONObject, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return strictJSONObject{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return strictJSONObject{}, false
	}
	if open, ok := tok.(json.Delim); !ok || open != '{' {
		return strictJSONObject{}, false
	}
	obj := strictJSONObject{values: make(map[string]json.RawMessage)}
	for dec.More() {
		keyToken, err := dec.Token()
		if err != nil {
			return strictJSONObject{}, false
		}
		key, ok := keyToken.(string)
		if !ok {
			return strictJSONObject{}, false
		}
		if _, duplicate := obj.values[key]; duplicate {
			return strictJSONObject{}, false
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return strictJSONObject{}, false
		}
		obj.keys = append(obj.keys, key)
		obj.values[key] = value
	}
	tok, err = dec.Token()
	if err != nil {
		return strictJSONObject{}, false
	}
	if closeObject, ok := tok.(json.Delim); !ok || closeObject != '}' || dec.InputOffset() != int64(len(raw)) {
		return strictJSONObject{}, false
	}
	return obj, true
}

func decodeJSONString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var value string
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return "", false
	}
	return value, true
}

func decodeJSONStringArray(raw json.RawMessage) ([]string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, false
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, false
	}
	values := make([]string, 0, len(items))
	for _, item := range items {
		value, ok := decodeJSONString(item)
		if !ok {
			return nil, false
		}
		values = append(values, value)
	}
	return values, true
}

func decodeOpenCodeModalities(raw json.RawMessage, requireOutput bool) (*openCodeModalities, bool) {
	obj, ok := decodeStrictJSONObject(raw)
	if !ok {
		return nil, false
	}
	inputRaw, ok := obj.raw("input")
	if !ok {
		return nil, false
	}
	input, ok := decodeJSONStringArray(inputRaw)
	if !ok {
		return nil, false
	}
	if outputRaw, present := obj.raw("output"); present {
		if _, ok := decodeJSONStringArray(outputRaw); !ok {
			return nil, false
		}
	} else if requireOutput {
		return nil, false
	}
	return &openCodeModalities{Input: input}, true
}

func decodeJSONBool(raw json.RawMessage) (bool, bool) {
	trimmed := bytes.TrimSpace(raw)
	if !bytes.Equal(trimmed, []byte("true")) && !bytes.Equal(trimmed, []byte("false")) {
		return false, false
	}
	return bytes.Equal(trimmed, []byte("true")), true
}

func validateOpenCodeCapabilities(raw json.RawMessage) bool {
	obj, ok := decodeStrictJSONObject(raw)
	if !ok {
		return false
	}
	if toolsRaw, present := obj.raw("tools"); present {
		tools, ok := decodeStrictJSONObject(toolsRaw)
		if !ok {
			return false
		}
		if freeformRaw, present := tools.raw("freeform"); present {
			if _, ok := decodeJSONStringArray(freeformRaw); !ok {
				return false
			}
		}
	}
	for _, key := range []string{"effort_updates", "system_updates"} {
		if value, present := obj.raw(key); present {
			if _, ok := decodeJSONBool(value); !ok {
				return false
			}
		}
	}
	return true
}

func validateOpenCodeCompatibility(raw json.RawMessage) bool {
	obj, ok := decodeStrictJSONObject(raw)
	if !ok {
		return false
	}
	for _, key := range []string{"reasoning_field", "max_tokens_field", "media_input"} {
		if value, present := obj.raw(key); present {
			if _, ok := decodeJSONString(value); !ok {
				return false
			}
		}
	}
	return true
}

func decodeOpenCodeAPISDK(raw json.RawMessage) (openCodeAPISDK, bool) {
	obj, ok := decodeStrictJSONObject(raw)
	if !ok {
		return openCodeAPISDK{}, false
	}
	var sdk openCodeAPISDK
	for _, field := range []struct {
		key    string
		target *string
	}{{"aisdk", &sdk.AISDK}, {"opencodeai", &sdk.OpenCodeAI}} {
		value, present := obj.raw(field.key)
		if !present {
			continue
		}
		text, ok := decodeJSONString(value)
		if !ok {
			return openCodeAPISDK{}, false
		}
		*field.target = text
	}
	return sdk, true
}

func decodeOpenCodeAPIEntry(raw json.RawMessage) (openCodeAPIEntry, bool) {
	obj, ok := decodeStrictJSONObject(raw)
	if !ok {
		return openCodeAPIEntry{}, false
	}
	var entry openCodeAPIEntry
	if baseURLRaw, present := obj.raw("base_url"); present {
		if _, ok := decodeJSONString(baseURLRaw); !ok {
			return openCodeAPIEntry{}, false
		}
	}
	if capabilitiesRaw, present := obj.raw("capabilities"); present {
		if !validateOpenCodeCapabilities(capabilitiesRaw) {
			return openCodeAPIEntry{}, false
		}
	}
	if compatibilityRaw, present := obj.raw("compatibility"); present {
		if !validateOpenCodeCompatibility(compatibilityRaw) {
			return openCodeAPIEntry{}, false
		}
	}
	if sdkRaw, present := obj.raw("sdk"); present {
		sdk, ok := decodeOpenCodeAPISDK(sdkRaw)
		if !ok {
			return openCodeAPIEntry{}, false
		}
		entry.SDK = sdk
	}
	if modalitiesRaw, present := obj.raw("modalities"); present {
		modalities, ok := decodeOpenCodeModalities(modalitiesRaw, false)
		if !ok {
			return openCodeAPIEntry{}, false
		}
		entry.Modalities = modalities
	}
	return entry, true
}

func decodeOpenCodeAPIRoutes(raw json.RawMessage) ([]openCodeAPIRoute, bool) {
	obj, ok := decodeStrictJSONObject(raw)
	if !ok {
		return nil, false
	}
	routes := make([]openCodeAPIRoute, 0, len(obj.keys))
	for _, protocol := range obj.keys {
		entry, ok := decodeOpenCodeAPIEntry(obj.values[protocol])
		if !ok {
			return nil, false
		}
		routes = append(routes, openCodeAPIRoute{protocol: protocol, entry: entry})
	}
	return routes, true
}

func (m *openCodeModelMetadata) UnmarshalJSON(data []byte) error {
	*m = openCodeModelMetadata{}
	obj, ok := decodeStrictJSONObject(data)
	if !ok {
		return nil
	}
	idRaw, idOK := obj.raw("id")
	nameRaw, nameOK := obj.raw("name")
	typeRaw, typeOK := obj.raw("type")
	modalitiesRaw, modalitiesOK := obj.raw("modalities")
	apiRaw, apiOK := obj.raw("api")
	if !idOK || !nameOK || !typeOK || !modalitiesOK || !apiOK {
		return nil
	}
	id, ok := decodeJSONString(idRaw)
	if !ok {
		return nil
	}
	name, ok := decodeJSONString(nameRaw)
	if !ok {
		return nil
	}
	kind, ok := decodeJSONString(typeRaw)
	if !ok {
		return nil
	}
	modalities, ok := decodeOpenCodeModalities(modalitiesRaw, true)
	if !ok {
		return nil
	}
	routes, ok := decodeOpenCodeAPIRoutes(apiRaw)
	if !ok {
		return nil
	}
	m.ID, m.Name, m.Type, m.Modalities, m.Routes = id, name, kind, modalities, routes
	if recommended, present := obj.raw("recommended_api"); present {
		m.RecommendedAPI = append(json.RawMessage(nil), recommended...)
	}
	m.valid = true
	return nil
}

func openCodeMetadataUnavailable(reason string) error {
	return fmt.Errorf("opencode model metadata unavailable (image-capable models cannot be verified): %s", reason)
}

func openCodeMetadataTimedOut(err error) error {
	return fmt.Errorf("opencode model metadata unavailable (image-capable models cannot be verified): request timed out: %w", err)
}

func openCodeMetadataContextError(parent, child context.Context) error {
	if err := parent.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return openCodeMetadataTimedOut(err)
		}
		return fmt.Errorf("opencode model metadata unavailable (image-capable models cannot be verified): request canceled: %w", err)
	}
	if err := child.Err(); err != nil {
		return openCodeMetadataTimedOut(err)
	}
	return nil
}

func fetchOpenCodeMetadata(ctx context.Context, deps catalogDeps) (map[string]openCodeProviderMetadata, error) {
	cctx, cancel := context.WithTimeout(ctx, deps.httpTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, deps.metadataURL, nil)
	if err != nil {
		return nil, fmt.Errorf("prepare opencode metadata request: %w", err)
	}
	// No cookies, authentication or user data are sent. The public catalog is the only input.
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "fazai")
	resp, err := deps.httpDoer.Do(req)
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		if ctxErr := openCodeMetadataContextError(ctx, cctx); ctxErr != nil {
			return nil, ctxErr
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, openCodeMetadataTimedOut(context.DeadlineExceeded)
		}
		return nil, openCodeMetadataUnavailable("network request failed")
	}
	if ctxErr := openCodeMetadataContextError(ctx, cctx); ctxErr != nil {
		return nil, ctxErr
	}
	if resp == nil {
		return nil, openCodeMetadataUnavailable("network response was empty")
	}
	if resp.Body == nil {
		return nil, openCodeMetadataUnavailable("network response had no body")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, openCodeMetadataUnavailable(fmt.Sprintf("response status %d", resp.StatusCode))
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, deps.maxMetadata+1))
	if ctxErr := openCodeMetadataContextError(ctx, cctx); ctxErr != nil {
		return nil, ctxErr
	}
	if readErr != nil {
		if errors.Is(readErr, context.DeadlineExceeded) {
			return nil, openCodeMetadataTimedOut(context.DeadlineExceeded)
		}
		return nil, openCodeMetadataUnavailable("response could not be read")
	}
	if int64(len(body)) > deps.maxMetadata {
		return nil, openCodeMetadataUnavailable("response is too large")
	}
	var metadata map[string]openCodeProviderMetadata
	decodeErr := decodeCatalogJSON(body, &metadata)
	if ctxErr := openCodeMetadataContextError(ctx, cctx); ctxErr != nil {
		return nil, ctxErr
	}
	if decodeErr != nil {
		// Never quote the body: it is large upstream data and may contain long encoded values.
		return nil, openCodeMetadataUnavailable("response is not valid metadata")
	}
	if len(metadata) == 0 {
		return nil, openCodeMetadataUnavailable("response is missing or empty")
	}
	return metadata, nil
}

func intersectOpenCodeModels(ids []openCodeID, metadata map[string]openCodeProviderMetadata) []core.ModelInfo {
	out := make([]core.ModelInfo, 0, len(ids))
	for _, id := range ids {
		provider, ok := metadata[id.provider]
		if !ok || provider.ID != id.provider {
			continue
		}
		model, ok := provider.Models[id.model]
		if !ok || model.ID != id.model || !openCodeModelSupportsVision(id.provider, model) {
			continue
		}
		name := sanitizeDiag(model.Name)
		if name == "" {
			name = id.model
		}
		out = append(out, core.ModelInfo{ID: id.full, Name: name})
	}
	return out
}

// openCodeModelSupportsVision requires positive evidence from the v2 catalog: the model and the
// selected route (when it carries its own modalities) both list explicit image input, and that
// route uses a native protocol that carries tool-result images. This excludes
// opencode-go/kimi-k3.1-pro: its metadata lists image/jpeg and image/png, but its only route is
// chat-completions. That protocol's lowerToolMessages puts only text in the tool message and
// moves file parts into a later user message (packages/ai/src/protocols/openai-chat.ts:548-567,
// 637-691); in the observed real opencode-go/kimi-k3.1-pro run the screenshot tool succeeded but
// the assistant reported the image unreadable and asked for an image-enabled model.
// muse-ember-1.1 stays because its route is
// responses, which keeps media in function_call_output (open-responses.ts:574-594).
// Native carriers: anthropic-messages.ts:643-655 and 872; google-interactions.ts:446-452.
// MCP image content reaches these as inline file parts (packages/core/src/tool/mcp.ts:292-299).
func openCodeModelSupportsVision(providerID string, m openCodeModelMetadata) bool {
	if !m.valid || m.Type != "chat" || m.Modalities == nil || !hasImageInput(m.Modalities.Input) {
		return false
	}
	route, ok := openCodeEffectiveRoute(providerID, m)
	if !ok {
		return false
	}
	if route.entry.Modalities != nil && !hasImageInput(route.entry.Modalities.Input) {
		return false
	}
	return openCodeNativeToolImageEntrypoints[route.protocol][route.entry.SDK.OpenCodeAI]
}

// openCodeEffectiveRoute mirrors route() in packages/core/src/models-dev.ts:320-382 for chat
// models, conservatively: when recommended_api is present it must be a string naming a readable,
// eligible route; unknown, malformed or ineligible recommendations omit the model instead of
// falling through to another route. Without recommended_api, the first eligible API in catalog
// order is used. google-vertex ignores recommended_api (prefer=false at line 238). Eligibility
// is sdk.opencodeai or sdk.aisdk at line 348. We only admit sdk.opencodeai entries whose exact
// native entrypoint is known below: AI SDK-only routes need AISDKNative.native's host-specific
// mapping (aisdk-native.ts:120-202) and may fall back to the generic AI SDK adapter, so they are
// omitted rather than guessed. Unknown or mismatched routes are omitted.
func openCodeEffectiveRoute(providerID string, m openCodeModelMetadata) (openCodeAPIRoute, bool) {
	eligible := func(route openCodeAPIRoute) bool {
		return route.entry.SDK.OpenCodeAI != "" || route.entry.SDK.AISDK != ""
	}
	recommendedRaw := bytes.TrimSpace(m.RecommendedAPI)
	var recommended string
	if len(recommendedRaw) > 0 {
		var ok bool
		recommended, ok = decodeJSONString(recommendedRaw)
		if !ok {
			return openCodeAPIRoute{}, false
		}
	}
	if providerID != "google-vertex" && len(recommendedRaw) > 0 {
		for _, route := range m.Routes {
			if route.protocol == recommended {
				if !eligible(route) {
					return openCodeAPIRoute{}, false
				}
				return route, true
			}
		}
		return openCodeAPIRoute{}, false
	}
	for _, route := range m.Routes {
		if eligible(route) {
			return route, true
		}
	}
	return openCodeAPIRoute{}, false
}

// openCodeNativeToolImageEntrypoints are OpenCode v2.5's built-in entrypoints for the three
// protocols that lower tool-result media as provider-native content instead of stringifying it
// or detaching it into a user message. Each value is an actual provider entrypoint under
// packages/ai/src/providers (or an alias exported by packages/core/src/provider.ts). Generic
// entrypoints whose model() dispatches by modelID across protocols (cloudflare-ai-gateway) are
// ambiguous and omitted; unknown entrypoints are omitted conservatively.
var openCodeNativeToolImageEntrypoints = map[string]map[string]bool{
	"responses": {
		"@opencode/ai/providers/alibaba/responses":               true,
		"@opencode/ai/providers/amazon-bedrock/mantle/responses": true,
		"@opencode/ai/providers/azure/responses":                 true,
		"@opencode/ai/providers/digitalocean/responses":          true,
		"@opencode/ai/providers/google-vertex/responses":         true,
		"@opencode/ai/providers/meta/responses":                  true,
		"@opencode/ai/providers/minimax/responses":               true,
		"@opencode/ai/providers/moonshot/responses":              true,
		"@opencode/ai/providers/openai-compatible/responses":     true,
		"@opencode/ai/providers/openai-compatible-responses":     true,
		"@opencode/ai/providers/openai/responses":                true,
		"@opencode/ai/providers/openrouter/responses":            true,
		"@opencode/ai/providers/venice/responses":                true,
		"@opencode/ai/providers/vercel-ai-gateway/responses":     true,
		"@opencode/ai/providers/xai":                             true,
		"@opencode/ai/providers/zai-coding-plan/responses":       true,
	},
	"messages": {
		"@opencode/ai/providers/alibaba/messages":               true,
		"@opencode/ai/providers/amazon-bedrock/mantle/messages": true,
		"@opencode/ai/providers/anthropic":                      true,
		"@opencode/ai/providers/anthropic-compatible":           true,
		"@opencode/ai/providers/azure/messages":                 true,
		"@opencode/ai/providers/google-vertex/messages":         true,
		"@opencode/ai/providers/google-vertex-messages":         true,
		"@opencode/ai/providers/meta/messages":                  true,
		"@opencode/ai/providers/minimax/messages":               true,
		"@opencode/ai/providers/moonshot/messages":              true,
		"@opencode/ai/providers/vercel-ai-gateway/messages":     true,
		"@opencode/ai/providers/zai-coding-plan/messages":       true,
	},
	"interactions": {
		"@opencode/ai/providers/google/interactions":        true,
		"@opencode/ai/providers/google-vertex/interactions": true,
	},
}

func hasImageInput(values []string) bool {
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "image" || strings.HasPrefix(value, "image/") {
			return true
		}
	}
	return false
}
