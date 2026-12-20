package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	openCodeACPFakeEnv     = "FAZAI_OPENCODE_ACP_FAKE"
	openCodeACPScenarioEnv = "FAZAI_OPENCODE_ACP_SCENARIO"
	openCodeACPLogEnv      = "FAZAI_OPENCODE_ACP_LOG"
	openCodeACPTestSession = "ses_abcdef123456ABCDEFGHIJKLMN"
)

func TestOpenCodeACPChild(t *testing.T) {
	if os.Getenv(openCodeACPFakeEnv) == "" {
		return
	}
	runOpenCodeACPChild()
	os.Exit(0)
}

type fakeOpenCodeACP struct {
	scenario string
	session  string
	model    string
	effort   string
	mode     string
}

func runOpenCodeACPChild() {
	scenario := os.Getenv(openCodeACPScenarioEnv)
	log, err := os.OpenFile(os.Getenv(openCodeACPLogEnv), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(2)
	}
	defer log.Close()
	fake := &fakeOpenCodeACP{
		scenario: scenario,
		session:  openCodeACPTestSession,
		model:    "provider/other",
		effort:   "default",
		mode:     "fazai",
	}
	in := bufio.NewReaderSize(os.Stdin, 64<<10)
	for {
		line, readErr := in.ReadBytes('\n')
		if len(line) > 0 {
			_, _ = log.Write(line)
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if json.Unmarshal(line, &req) == nil && req.Method != "" {
				fake.handle(req.ID, req.Method, req.Params)
			}
		}
		if readErr != nil {
			return
		}
	}
}

func acpFakeWrite(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		os.Exit(2)
	}
	_, _ = os.Stdout.Write(append(b, '\n'))
}

func acpFakeResult(id json.RawMessage, result any) {
	b, err := json.Marshal(result)
	if err != nil {
		os.Exit(2)
	}
	acpFakeWrite(rpcFakeMsg{JSONRPC: "2.0", ID: id, Result: b})
}

func acpFakeError(id json.RawMessage, code int, message string, data any) {
	var raw json.RawMessage
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			os.Exit(2)
		}
		raw = b
	}
	acpFakeWrite(rpcFakeMsg{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: message, Data: raw}})
}

func (f *fakeOpenCodeACP) handle(id json.RawMessage, method string, params json.RawMessage) {
	switch method {
	case "initialize":
		f.initialize(id, params)
	case "session/new":
		f.newSession(id, params)
	case "session/set_config_option":
		f.setConfig(id, params)
	default:
		acpFakeError(id, -32601, "Method not found", nil)
	}
}

func (f *fakeOpenCodeACP) initialize(id json.RawMessage, raw json.RawMessage) {
	var fields map[string]json.RawMessage
	var params struct {
		ProtocolVersion    int                        `json:"protocolVersion"`
		ClientCapabilities map[string]json.RawMessage `json:"clientCapabilities"`
	}
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 3 || fields["protocolVersion"] == nil || fields["clientCapabilities"] == nil || fields["clientInfo"] == nil ||
		json.Unmarshal(raw, &params) != nil || params.ProtocolVersion != 1 || len(params.ClientCapabilities) != 0 {
		acpFakeError(id, -32602, "unsafe initialize params", nil)
		return
	}
	switch f.scenario {
	case "permission-preinit":
		acpFakeWrite(rpcFakeMsg{
			JSONRPC: "2.0", ID: json.RawMessage(`"perm-preinit"`), Method: "session/request_permission",
			Params: json.RawMessage(`{"sessionId":"` + f.session + `","toolCall":{"toolCallId":"call-1","name":"fazai_shell"},"options":[]}`),
		})
	case "fs-preinit":
		acpFakeWrite(rpcFakeMsg{
			JSONRPC: "2.0", ID: json.RawMessage(`"fs-preinit"`), Method: "fs/read_text_file",
			Params: json.RawMessage(`{"path":"/etc/passwd"}`),
		})
	}
	protocol := 1
	image := true
	version := "2.5.0"
	switch f.scenario {
	case "protocol2":
		protocol = 2
	case "no-image":
		image = false
	case "bad-version":
		version = "2.5.0-beta"
	}
	result := map[string]any{
		"protocolVersion": protocol,
		"agentInfo":       map[string]any{"name": "OpenCode", "version": version},
		"agentCapabilities": map[string]any{
			"loadSession": false,
			"promptCapabilities": map[string]any{
				"image": image, "audio": false, "embeddedContext": true,
			},
			"mcpCapabilities": map[string]any{"http": true, "sse": false},
		},
		"authMethods": []any{},
	}
	responseID := id
	if f.scenario == "wrong-response-id" {
		responseID = json.RawMessage(`999`)
	}
	acpFakeResult(responseID, result)
}

func (f *fakeOpenCodeACP) newSession(id json.RawMessage, raw json.RawMessage) {
	var fields map[string]json.RawMessage
	var params struct {
		Cwd        string `json:"cwd"`
		MCPServers []any  `json:"mcpServers"`
	}
	cwd, cwdErr := os.Getwd()
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 2 || fields["cwd"] == nil || fields["mcpServers"] == nil ||
		json.Unmarshal(raw, &params) != nil || cwdErr != nil || params.Cwd != cwd || len(params.MCPServers) != 0 {
		acpFakeError(id, -32602, "unsafe session params", nil)
		return
	}
	sessionID := f.session
	switch f.scenario {
	case "empty-session-id":
		sessionID = ""
	case "short-session-id":
		sessionID = "ses_short"
	case "uppercase-prefix-session-id":
		sessionID = "SES_abcdef123456ABCDEFGHIJKLMN"
	}
	if f.scenario == "malformed-config" {
		acpFakeWrite(rpcFakeMsg{
			JSONRPC: "2.0", ID: id,
			Result: json.RawMessage(`{"sessionId":"` + sessionID + `","configOptions":[{"id":"model","type":"select","category":"model","currentValue":true,"options":[]}]}`),
		})
		return
	}
	if f.scenario == "pre-session-update" {
		// Even with the eventually correct ID, exact v2.5 ordering makes this pre-response
		// update illegitimate; initialization must reject it rather than infer correlation.
		f.notify(map[string]any{"sessionUpdate": "available_commands_update", "availableCommands": openCodeFakeAvailableCommands()})
	}
	acpFakeResult(id, map[string]any{"sessionId": sessionID, "configOptions": f.configOptions()})
	commandSession := f.session
	if f.scenario == "post-session-wrong-id" {
		commandSession = "ses_000000000000aaaaaaaaaaaaaa"
	}
	commands := any(openCodeFakeAvailableCommands())
	switch f.scenario {
	case "commands-null":
		commands = nil
	case "commands-missing-description":
		commands = []any{map[string]any{"name": "compact"}}
	}
	f.notifySession(commandSession, map[string]any{
		"sessionUpdate":     "available_commands_update",
		"availableCommands": commands,
	})
	if f.scenario == "initial-tool-unknown" || f.scenario == "initial-tool-known" {
		name := "shell"
		if f.scenario == "initial-tool-known" {
			name = "fazai_screenshot"
		}
		f.notify(map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "call-1",
			"name":          name,
			"title":         "display title is not identity",
			"status":        "pending",
		})
	}
}

func (f *fakeOpenCodeACP) notify(update map[string]any) {
	f.notifySession(f.session, update)
}

func (f *fakeOpenCodeACP) notifySession(sessionID string, update map[string]any) {
	params := map[string]any{"sessionId": sessionID, "update": update}
	b, err := json.Marshal(params)
	if err != nil {
		os.Exit(2)
	}
	acpFakeWrite(rpcFakeMsg{JSONRPC: "2.0", Method: "session/update", Params: b})
}

func openCodeFakeAvailableCommands() []any {
	return []any{map[string]any{"name": "compact", "description": "Compact the session"}}
}

func (f *fakeOpenCodeACP) configOptions() []any {
	modelOptions := []any{
		map[string]any{"value": "provider/other", "name": "Other"},
		map[string]any{"value": "provider/good", "name": "Good"},
	}
	modeOptions := []any{map[string]any{"value": "fazai", "name": "fazai"}}
	if f.scenario == "extra-mode" {
		modeOptions = append(modeOptions, map[string]any{"value": "build", "name": "build"})
	}
	options := []any{
		map[string]any{
			"id": "model", "type": "select", "category": "model", "currentValue": f.model, "options": modelOptions,
		},
	}
	if f.scenario != "no-effort-option" {
		options = append(options, map[string]any{
			"id": "effort", "type": "select", "category": "thought_level", "currentValue": f.effort,
			"options": []any{
				map[string]any{"value": "low", "name": "low"},
				map[string]any{"value": "medium", "name": "medium"},
				map[string]any{"value": "default", "name": "default"},
			},
		})
	}
	currentMode := f.mode
	if f.scenario == "wrong-current-mode" {
		currentMode = "build"
	}
	options = append(options, map[string]any{
		"id": "mode", "type": "select", "category": "mode", "currentValue": currentMode, "options": modeOptions,
	})
	if f.scenario == "unknown-config-option" {
		options = append(options, map[string]any{
			"id": "foreign", "type": "select", "category": "foreign", "currentValue": "x",
			"options": []any{map[string]any{"value": "x", "name": "x"}},
		})
	}
	if f.scenario == "duplicate-model-value" {
		options[0] = map[string]any{
			"id": "model", "type": "select", "category": "model", "currentValue": "provider/other",
			"options": []any{
				map[string]any{"value": "provider/other", "name": "Other"},
				map[string]any{"value": "provider/other", "name": "Duplicate"},
			},
		}
	}
	return options
}

func (f *fakeOpenCodeACP) setConfig(id json.RawMessage, raw json.RawMessage) {
	var fields map[string]json.RawMessage
	var params struct {
		SessionID string `json:"sessionId"`
		ConfigID  string `json:"configId"`
		Value     string `json:"value"`
	}
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 3 || json.Unmarshal(raw, &params) != nil || params.SessionID != f.session {
		acpFakeError(id, -32602, "invalid request", nil)
		return
	}
	switch params.ConfigID {
	case "model":
		if f.scenario == "model-error" || f.scenario == "model-error-wrong-provider" || f.scenario == "model-error-model-part" || f.scenario == "model-error-missing-data" || f.scenario == "model-error-extra-data" || params.Value == "provider/rejected" {
			var data any = map[string]any{"providerId": "provider", "modelId": params.Value}
			switch f.scenario {
			case "model-error-wrong-provider":
				data = map[string]any{"providerId": "other-provider", "modelId": params.Value}
			case "model-error-model-part":
				data = map[string]any{"providerId": "provider", "modelId": "good"}
			case "model-error-missing-data":
				data = nil
			case "model-error-extra-data":
				data = map[string]any{"providerId": "provider", "modelId": params.Value, "raw": "synthetic"}
			}
			acpFakeError(id, -32602, "model not found: "+params.Value, data)
			return
		}
		if params.Value != "provider/other" && params.Value != "provider/good" {
			acpFakeError(id, -32602, "model not found: "+params.Value, map[string]any{
				"providerId": "provider", "modelId": params.Value,
			})
			return
		}
		f.model = params.Value
		f.effort = "default"
	case "effort":
		if params.Value != "low" && params.Value != "medium" && params.Value != "default" {
			acpFakeError(id, -32602, "effort not found: "+params.Value, map[string]any{"effort": params.Value})
			return
		}
		f.effort = params.Value
	case "mode":
		if params.Value != "fazai" {
			acpFakeError(id, -32602, "mode not found: "+params.Value, map[string]any{"mode": params.Value})
			return
		}
		f.mode = params.Value
	default:
		acpFakeError(id, -32602, "unknown config option: "+params.ConfigID, map[string]any{"configId": params.ConfigID})
		return
	}
	if f.scenario == "config-update-target-pre-response" {
		f.notify(map[string]any{"sessionUpdate": "config_option_update", "configOptions": f.configOptions()})
	}
	responseOptions := f.configOptions()
	if f.scenario == "set-response-mismatch" {
		current := f.model
		f.model = "provider/other"
		responseOptions = f.configOptions()
		f.model = current
	}
	if f.scenario == "model-response-effort-preserved" && params.ConfigID == "model" {
		current := f.effort
		f.effort = "medium"
		responseOptions = f.configOptions()
		f.effort = current
	}
	if f.scenario == "effort-response-model-mismatch" && params.ConfigID == "effort" {
		current := f.model
		f.model = "provider/other"
		if current == f.model {
			f.model = "provider/good"
		}
		responseOptions = f.configOptions()
		f.model = current
	}
	acpFakeResult(id, map[string]any{"configOptions": responseOptions})
	updateOptions := f.configOptions()
	if f.scenario == "config-update-mismatch" {
		current := f.model
		f.model = "provider/other"
		updateOptions = f.configOptions()
		f.model = current
	}
	if f.scenario == "config-update-missing-options" {
		updateOptions = nil
	}
	updateSession := f.session
	if f.scenario == "config-update-wrong-session" {
		updateSession = "ses_000000000000aaaaaaaaaaaaaa"
	}
	f.notifySession(updateSession, map[string]any{"sessionUpdate": "config_option_update", "configOptions": updateOptions})
}

type openCodeFakeStart struct {
	session  *OpenCode
	err      error
	cleanups *atomic.Int32
	logPath  string
	cwd      string
}

func startOpenCodeFake(t *testing.T, scenario string, mutate func(*Options)) openCodeFakeStart {
	t.Helper()
	return startOpenCodeFakePrepared(t, scenario, mutate, nil)
}

func startOpenCodeFakePrepared(t *testing.T, scenario string, mutate func(*Options), prepareMutate func(*openCodeLaunchSpec)) openCodeFakeStart {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "acp.log")
	cleanups := &atomic.Int32{}
	prepare := func(_ context.Context, launchOpts Options) (*openCodeLaunchSpec, error) {
		spec := &openCodeLaunchSpec{
			exe:  self,
			args: []string{"-test.run=^TestOpenCodeACPChild$"},
			env: []string{
				"PATH=" + os.Getenv("PATH"),
				"HOME=" + t.TempDir(),
				"LANG=C",
				openCodeACPFakeEnv + "=1",
				openCodeACPScenarioEnv + "=" + scenario,
				openCodeACPLogEnv + "=" + logPath,
			},
			cwd:    cwd,
			effort: launchOpts.Effort,
			cleanup: func() error {
				cleanups.Add(1)
				return nil
			},
		}
		if prepareMutate != nil {
			prepareMutate(spec)
		}
		return spec, nil
	}
	opts := Options{
		Socket:            "socket",
		SessionCapability: "capability",
		Model:             "provider/good",
		Effort:            "medium",
		KnownTools:        []string{"screenshot", "click"},
	}
	if mutate != nil {
		mutate(&opts)
	}
	s, err := newOpenCode(context.Background(), opts, prepare)
	if s != nil {
		t.Cleanup(func() {
			_ = s.Close()
			select {
			case <-s.Done():
			case <-time.After(5 * time.Second):
			}
		})
	}
	return openCodeFakeStart{session: s, err: err, cleanups: cleanups, logPath: logPath, cwd: cwd}
}

type openCodeLoggedFrame struct {
	ID     json.RawMessage            `json:"id"`
	Method string                     `json:"method"`
	Params map[string]json.RawMessage `json:"params"`
	Result json.RawMessage            `json:"result"`
	Error  json.RawMessage            `json:"error"`
}

func readOpenCodeACPLog(t *testing.T, path string) []openCodeLoggedFrame {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	var data []byte
	for {
		data, _ = os.ReadFile(path)
		if len(data) != 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	var frames []openCodeLoggedFrame
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var frame openCodeLoggedFrame
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatalf("bad fake log line %q: %v", line, err)
		}
		frames = append(frames, frame)
	}
	return frames
}

func openCodeMethods(frames []openCodeLoggedFrame) []string {
	var methods []string
	for _, frame := range frames {
		if frame.Method != "" {
			methods = append(methods, frame.Method)
		}
	}
	return methods
}

type openCodeSetRequest struct {
	id    string
	value string
}

func openCodeSetRequests(t *testing.T, frames []openCodeLoggedFrame) []openCodeSetRequest {
	t.Helper()
	var out []openCodeSetRequest
	for _, frame := range frames {
		if frame.Method != "session/set_config_option" {
			continue
		}
		var req openCodeSetRequest
		if err := json.Unmarshal(frame.Params["configId"], &req.id); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(frame.Params["value"], &req.value); err != nil {
			t.Fatal(err)
		}
		out = append(out, req)
	}
	return out
}

func closeOpenCodeFake(t *testing.T, started openCodeFakeStart) {
	t.Helper()
	if started.session == nil {
		return
	}
	if err := started.session.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	waitOpenCodeDone(t, started.session, 5*time.Second)
}

func waitOpenCodeDone(t *testing.T, s *OpenCode, d time.Duration) {
	t.Helper()
	select {
	case <-s.Done():
	case <-time.After(d):
		t.Fatalf("OpenCode process did not finish within %v", d)
	}
}

func TestOpenCodeFakeHappyPath(t *testing.T) {
	var init Init
	var initCalls atomic.Int32
	started := startOpenCodeFake(t, "happy", func(o *Options) {
		o.OnInit = func(in Init) error {
			initCalls.Add(1)
			init = in
			return nil
		}
	})
	if started.err != nil {
		t.Fatalf("newOpenCode: %v", started.err)
	}
	s := started.session
	if initCalls.Load() != 1 {
		t.Fatalf("OnInit ran %d times", initCalls.Load())
	}
	if init.SessionID != openCodeACPTestSession || init.Model != "provider/good" || init.PermissionMode != "" {
		t.Fatalf("init metadata = %+v", init)
	}
	wantTools := []string{"mcp__fazai__screenshot", "mcp__fazai__click"}
	if fmt.Sprint(init.Tools) != fmt.Sprint(wantTools) || fmt.Sprint(init.Capabilities) != "[fazai]" {
		t.Fatalf("init inventory tools=%v capabilities=%v", init.Tools, init.Capabilities)
	}
	if s.sessionID != openCodeACPTestSession || s.model != "provider/good" || s.effort != "medium" || s.mode != "fazai" {
		t.Fatalf("session fields id=%q model=%q effort=%q mode=%q", s.sessionID, s.model, s.effort, s.mode)
	}

	frames := readOpenCodeACPLog(t, started.logPath)
	wantMethods := []string{"initialize", "session/new", "session/set_config_option", "session/set_config_option"}
	if fmt.Sprint(openCodeMethods(frames)) != fmt.Sprint(wantMethods) {
		t.Fatalf("methods = %v, want %v; frames %+v", openCodeMethods(frames), wantMethods, frames)
	}
	initialize := frames[0]
	if string(initialize.Params["clientCapabilities"]) != `{}` {
		t.Fatalf("clientCapabilities = %q, want exactly no fs/terminal capability", string(initialize.Params["clientCapabilities"]))
	}
	if string(initialize.Params["protocolVersion"]) != `1` {
		t.Fatalf("protocolVersion = %q", string(initialize.Params["protocolVersion"]))
	}
	newSession := frames[1]
	if string(newSession.Params["cwd"]) != strconvQuote(started.cwd) {
		t.Fatalf("session cwd = %q, want private cwd %q", string(newSession.Params["cwd"]), started.cwd)
	}
	if string(newSession.Params["mcpServers"]) != `[]` {
		t.Fatalf("mcpServers = %q, want no duplicate ACP server", string(newSession.Params["mcpServers"]))
	}
	var firstSet struct {
		ConfigID string `json:"configId"`
		Value    string `json:"value"`
	}
	if err := json.Unmarshal(frames[2].Params["configId"], &firstSet.ConfigID); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(frames[2].Params["value"], &firstSet.Value); err != nil {
		t.Fatal(err)
	}
	if firstSet.ConfigID != "model" || firstSet.Value != "provider/good" {
		t.Fatalf("first selection = %+v", firstSet)
	}
	var secondSet struct {
		ConfigID string `json:"configId"`
		Value    string `json:"value"`
	}
	if err := json.Unmarshal(frames[3].Params["configId"], &secondSet.ConfigID); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(frames[3].Params["value"], &secondSet.Value); err != nil {
		t.Fatal(err)
	}
	if secondSet.ConfigID != "effort" || secondSet.Value != "medium" {
		t.Fatalf("second selection = %+v", secondSet)
	}
	if s.Spent() {
		t.Fatal("session spent after successful initialization")
	}
	closeOpenCodeFake(t, started)
	if got := started.cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
}

func TestOpenCodeFakeCopiesTurnStateAndInitMetadata(t *testing.T) {
	continuity := []Entry{{Role: RoleUser, Text: "first"}, {Role: RoleAssistant, Text: "answer"}}
	started := startOpenCodeFake(t, "happy", func(o *Options) {
		o.Continuity = continuity
		o.InterruptTimeout = 7 * time.Second
		o.OnInit = func(in Init) error {
			in.Tools[0] = "mutated"
			in.Capabilities[0] = "mutated"
			return nil
		}
	})
	if started.err != nil {
		t.Fatalf("newOpenCode: %v", started.err)
	}
	continuity[0].Text = "mutated after start"
	s := started.session
	if len(s.continuity) != 2 || s.continuity[0].Text != "first" || s.continuity[1].Text != "answer" {
		t.Fatalf("continuity = %+v", s.continuity)
	}
	if s.interruptTimeout != 7*time.Second {
		t.Fatalf("interrupt timeout = %v", s.interruptTimeout)
	}
	if s.init.SessionID != openCodeACPTestSession || s.init.Model != "provider/good" ||
		fmt.Sprint(s.init.Tools) != "[mcp__fazai__screenshot mcp__fazai__click]" || fmt.Sprint(s.init.Capabilities) != "[fazai]" {
		t.Fatalf("stored init = %+v", s.init)
	}
	closeOpenCodeFake(t, started)
}

func TestOpenCodeFakeDefaultsNonpositiveInterruptTimeout(t *testing.T) {
	for _, value := range []time.Duration{0, -time.Second} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			started := startOpenCodeFake(t, "happy", func(o *Options) { o.InterruptTimeout = value })
			if started.err != nil {
				t.Fatalf("newOpenCode: %v", started.err)
			}
			if started.session.interruptTimeout != defaultInterruptTimeout {
				t.Fatalf("interrupt timeout = %v, want shared default %v", started.session.interruptTimeout, defaultInterruptTimeout)
			}
			closeOpenCodeFake(t, started)
		})
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestOpenCodeFakeInventoryValidation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tools []string
	}{
		{"empty", nil},
		{"unsafe uppercase", []string{"Screenshot"}},
		{"unsafe hyphen", []string{"run-command"}},
		{"unsafe space", []string{"run command"}},
		{"empty name", []string{""}},
		{"duplicate", []string{"screenshot", "screenshot"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := startOpenCodeFake(t, "happy", func(o *Options) { o.KnownTools = tc.tools })
			if started.err == nil {
				closeOpenCodeFake(t, started)
				t.Fatal("invalid KnownTools accepted")
			}
			if !strings.Contains(started.err.Error(), "tool inventory") {
				t.Fatalf("err = %v", started.err)
			}
			if started.session != nil {
				t.Fatal("session returned with invalid inventory")
			}
			if started.cleanups.Load() != 0 {
				t.Fatal("launch cleanup ran for an inventory rejected before launch")
			}
		})
	}
}

func TestOpenCodeFakeUnsupportedEffortIgnored(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Options)
	}{
		{"settings effort", func(o *Options) { o.Effort = "xhigh" }},
		{"embedded model variant", func(o *Options) {
			o.Model = "provider/good#xhigh"
			o.Effort = ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := startOpenCodeFake(t, "happy", tc.mutate)
			if started.err != nil {
				t.Fatalf("newOpenCode: %v", started.err)
			}
			for _, req := range openCodeSetRequests(t, readOpenCodeACPLog(t, started.logPath)) {
				if req.id == "effort" {
					t.Fatalf("unsupported effort was sent: %+v", req)
				}
			}
			if started.session.effort != "default" {
				t.Fatalf("effective effort = %q, want default", started.session.effort)
			}
			closeOpenCodeFake(t, started)
		})
	}
}

func TestOpenCodeFakeUnsupportedEmbeddedVariantFallsBackToSettingsEffort(t *testing.T) {
	started := startOpenCodeFake(t, "happy", func(o *Options) {
		o.Model = "provider/good#xhigh"
		o.Effort = "low"
	})
	if started.err != nil {
		t.Fatalf("newOpenCode: %v", started.err)
	}
	if started.session.effort != "low" {
		t.Fatalf("effective effort = %q, want settings fallback low", started.session.effort)
	}
	requests := openCodeSetRequests(t, readOpenCodeACPLog(t, started.logPath))
	if len(requests) != 2 || requests[0] != (openCodeSetRequest{id: "model", value: "provider/good"}) ||
		requests[1] != (openCodeSetRequest{id: "effort", value: "low"}) {
		t.Fatalf("selection requests = %+v", requests)
	}
	closeOpenCodeFake(t, started)
}

func TestOpenCodeFakeEmbeddedVariantSelected(t *testing.T) {
	started := startOpenCodeFake(t, "happy", func(o *Options) {
		o.Model = "provider/good#low"
		o.Effort = "medium"
	})
	if started.err != nil {
		t.Fatalf("newOpenCode: %v", started.err)
	}
	if started.session.effort != "low" {
		t.Fatalf("effective effort = %q, want embedded variant low", started.session.effort)
	}
	requests := openCodeSetRequests(t, readOpenCodeACPLog(t, started.logPath))
	if len(requests) != 2 || requests[0] != (openCodeSetRequest{id: "model", value: "provider/good"}) ||
		requests[1] != (openCodeSetRequest{id: "effort", value: "low"}) {
		t.Fatalf("selection requests = %+v", requests)
	}
	closeOpenCodeFake(t, started)
}

func TestOpenCodeFakePreResponseTargetConfigUpdateAccepted(t *testing.T) {
	started := startOpenCodeFake(t, "config-update-target-pre-response", nil)
	if started.err != nil {
		t.Fatalf("target-correlated pre-response config update rejected: %v", started.err)
	}
	if started.session.model != "provider/good" || started.session.effort != "medium" {
		t.Fatalf("selection model=%q effort=%q", started.session.model, started.session.effort)
	}
	closeOpenCodeFake(t, started)
}

func TestOpenCodeFakeNoChangeDefaultSelection(t *testing.T) {
	for _, tc := range []struct {
		name        string
		scenario    string
		wantEffort  string
		wantMethods []string
	}{
		{"default model and no requested effort", "happy", "default", []string{"initialize", "session/new"}},
		{"model without effort variants", "no-effort-option", "", []string{"initialize", "session/new"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := startOpenCodeFake(t, tc.scenario, func(o *Options) {
				o.Model = ""
				o.Effort = ""
			})
			if started.err != nil {
				t.Fatalf("newOpenCode: %v", started.err)
			}
			if started.session.model != "provider/other" || started.session.effort != tc.wantEffort || started.session.mode != "fazai" {
				t.Fatalf("selection model=%q effort=%q mode=%q", started.session.model, started.session.effort, started.session.mode)
			}
			methods := openCodeMethods(readOpenCodeACPLog(t, started.logPath))
			if fmt.Sprint(methods) != fmt.Sprint(tc.wantMethods) {
				t.Fatalf("methods = %v, want %v", methods, tc.wantMethods)
			}
			closeOpenCodeFake(t, started)
		})
	}
}

func TestOpenCodeFakeDefaultModelEffortSelectionPreservesCurrentModel(t *testing.T) {
	started := startOpenCodeFake(t, "happy", func(o *Options) {
		o.Model = ""
		o.Effort = "medium"
	})
	if started.err != nil {
		t.Fatalf("newOpenCode: %v", started.err)
	}
	if started.session.model != "provider/other" || started.session.effort != "medium" {
		t.Fatalf("selection model=%q effort=%q", started.session.model, started.session.effort)
	}
	requests := openCodeSetRequests(t, readOpenCodeACPLog(t, started.logPath))
	if len(requests) != 1 || requests[0] != (openCodeSetRequest{id: "effort", value: "medium"}) {
		t.Fatalf("selection requests = %+v", requests)
	}
	closeOpenCodeFake(t, started)
}

func TestOpenCodeFakeContradictorySetResponsesFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name     string
		scenario string
		mutate   func(*Options)
	}{
		{"changed model keeps prior effort", "model-response-effort-preserved", nil},
		{"effort switch changes default-selected model", "effort-response-model-mismatch", func(o *Options) {
			o.Model = ""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var initCalls atomic.Int32
			started := startOpenCodeFake(t, tc.scenario, func(o *Options) {
				if tc.mutate != nil {
					tc.mutate(o)
				}
				o.OnInit = func(Init) error { initCalls.Add(1); return nil }
			})
			if started.err == nil {
				closeOpenCodeFake(t, started)
				t.Fatal("contradictory set_config_option response accepted")
			}
			if !strings.Contains(started.err.Error(), "selection response contradicts request") {
				t.Fatalf("err = %v", started.err)
			}
			if initCalls.Load() != 0 {
				t.Fatal("OnInit ran for contradictory selection response")
			}
			if started.session != nil {
				t.Fatal("session returned for contradictory selection response")
			}
			if got := started.cleanups.Load(); got != 1 {
				t.Fatalf("cleanup ran %d times", got)
			}
		})
	}
}

func TestOpenCodeFakeInvalidModelFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name     string
		model    string
		scenario string
	}{
		{"absent from authoritative options", "provider/missing", "happy"},
		{"positively rejected after catalog race", "provider/good", "model-error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var initCalls atomic.Int32
			started := startOpenCodeFake(t, tc.scenario, func(o *Options) {
				o.Model = tc.model
				o.OnInit = func(Init) error { initCalls.Add(1); return nil }
			})
			if started.err == nil {
				closeOpenCodeFake(t, started)
				t.Fatal("invalid model accepted")
			}
			var unavailable *ModelUnavailableError
			if !errors.As(started.err, &unavailable) {
				t.Fatalf("err = %T %v, want ModelUnavailableError", started.err, started.err)
			}
			if unavailable.Model != tc.model {
				t.Fatalf("typed model = %q, want requested %q", unavailable.Model, tc.model)
			}
			if initCalls.Load() != 0 {
				t.Fatal("OnInit ran for invalid model")
			}
			if started.session != nil {
				t.Fatal("session returned for invalid model")
			}
			if got := started.cleanups.Load(); got != 1 {
				t.Fatalf("cleanup ran %d times", got)
			}
		})
	}
}

func TestOpenCodeFakeInvalidModelClassifierIsNarrow(t *testing.T) {
	for _, scenario := range []string{"model-error-wrong-provider", "model-error-model-part", "model-error-missing-data", "model-error-extra-data"} {
		t.Run(scenario, func(t *testing.T) {
			started := startOpenCodeFake(t, scenario, nil)
			if started.err == nil {
				closeOpenCodeFake(t, started)
				t.Fatal("model error scenario unexpectedly succeeded")
			}
			var unavailable *ModelUnavailableError
			if errors.As(started.err, &unavailable) {
				t.Fatalf("loose invalid-model wire shape classified as fallback: %v", started.err)
			}
			if !strings.Contains(started.err.Error(), "ACP error -32602") {
				t.Fatalf("err = %v, want sanitized generic ACP error", started.err)
			}
			if strings.Contains(started.err.Error(), "model not found") || strings.Contains(started.err.Error(), "other-provider") {
				t.Fatalf("err retains raw wire message/data: %v", started.err)
			}
			if got := started.cleanups.Load(); got != 1 {
				t.Fatalf("cleanup ran %d times", got)
			}
		})
	}
}

func TestOpenCodeFakeStartupErrorJoinsCloseFailure(t *testing.T) {
	syntheticCleanupErr := errors.New("synthetic cleanup failure")
	started := startOpenCodeFakePrepared(t, "happy", func(o *Options) {
		o.Model = "provider/missing"
	}, func(spec *openCodeLaunchSpec) {
		base := spec.cleanup
		spec.cleanup = func() error {
			return errors.Join(base(), syntheticCleanupErr)
		}
	})
	if started.err == nil {
		t.Fatal("invalid model unexpectedly succeeded")
	}
	if errors.Is(started.err, ErrModelUnavailable) {
		t.Fatalf("unproven cleanup still permits stale-model fallback: %v", started.err)
	}
	var unavailable *ModelUnavailableError
	if errors.As(started.err, &unavailable) {
		t.Fatalf("unproven cleanup retains typed model unavailable: %v", started.err)
	}
	if !strings.Contains(started.err.Error(), "OpenCode model isn't available") {
		t.Fatalf("startup error lost safe stale-model diagnostic: %v", started.err)
	}
	if !errors.Is(started.err, syntheticCleanupErr) || !strings.Contains(started.err.Error(), "synthetic cleanup failure") {
		t.Fatalf("startup error hides close/cleanup failure identity or text: %v", started.err)
	}
	if got := started.cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
}

func TestOpenCodeFakeSchemaMutationsFailClosed(t *testing.T) {
	for _, tc := range []struct {
		scenario string
		wantErr  string
	}{
		{"protocol2", "initialize isolation proof invalid"},
		{"no-image", "initialize isolation proof invalid"},
		{"bad-version", "initialize isolation proof invalid"},
		{"wrong-response-id", "response ordering violation"},
		{"empty-session-id", "session ID invalid"},
		{"short-session-id", "session ID invalid"},
		{"uppercase-prefix-session-id", "session ID invalid"},
		{"malformed-config", "ACP response invalid"},
		{"unknown-config-option", "session configuration invalid"},
		{"duplicate-model-value", "session configuration invalid"},
		{"extra-mode", "session isolation invalid"},
		{"wrong-current-mode", "session configuration invalid"},
		{"pre-session-update", "unauthorized notification"},
		{"post-session-wrong-id", "session update invalid"},
		{"commands-null", "session update invalid"},
		{"commands-missing-description", "session update invalid"},
		{"config-update-wrong-session", "session update invalid"},
		{"config-update-missing-options", "config update invalid"},
		{"config-update-mismatch", "contradicts the validated selection"},
		{"set-response-mismatch", "selection response contradicts request"},
	} {
		scenario := tc.scenario
		t.Run(scenario, func(t *testing.T) {
			var initCalls atomic.Int32
			started := startOpenCodeFake(t, scenario, func(o *Options) {
				o.OnInit = func(Init) error { initCalls.Add(1); return nil }
			})
			if started.err == nil {
				closeOpenCodeFake(t, started)
				t.Fatalf("schema mutation %s accepted", scenario)
			}
			if !strings.Contains(started.err.Error(), tc.wantErr) {
				t.Fatalf("schema mutation %s err = %v, want path containing %q", scenario, started.err, tc.wantErr)
			}
			var unavailable *ModelUnavailableError
			if errors.As(started.err, &unavailable) {
				t.Fatalf("schema mutation misclassified as model unavailable: %v", started.err)
			}
			if initCalls.Load() != 0 {
				t.Fatal("OnInit ran for invalid isolation proof")
			}
			if started.session != nil {
				t.Fatal("session returned for invalid isolation proof")
			}
			if got := started.cleanups.Load(); got != 1 {
				t.Fatalf("cleanup ran %d times", got)
			}
		})
	}
}

func TestOpenCodeFakeUnauthorizedRequestsAndToolUpdatesFailClosed(t *testing.T) {
	for _, scenario := range []string{"permission-preinit", "fs-preinit", "initial-tool-unknown", "initial-tool-known"} {
		t.Run(scenario, func(t *testing.T) {
			var initCalls atomic.Int32
			started := startOpenCodeFake(t, scenario, func(o *Options) {
				o.OnInit = func(Init) error { initCalls.Add(1); return nil }
			})
			if started.err == nil {
				closeOpenCodeFake(t, started)
				t.Fatalf("%s accepted", scenario)
			}
			if initCalls.Load() != 0 {
				t.Fatal("OnInit ran after unauthorized pre-effect activity")
			}
			if started.session != nil {
				t.Fatal("session returned after unauthorized pre-effect activity")
			}
			if got := started.cleanups.Load(); got != 1 {
				t.Fatalf("cleanup ran %d times", got)
			}
		})
	}
}

func TestOpenCodeFakeOnInitErrorKillsSession(t *testing.T) {
	started := startOpenCodeFake(t, "happy", func(o *Options) {
		o.OnInit = func(Init) error { return errors.New("capability revoked") }
	})
	if started.err == nil || !strings.Contains(started.err.Error(), "capability revoked") {
		t.Fatalf("err = %v", started.err)
	}
	if started.session != nil {
		t.Fatal("session returned after OnInit rejection")
	}
	if got := started.cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
}

func TestOpenCodeACPRefusalWireShape(t *testing.T) {
	permission := openCodeACPRefusal(rpcMessage{
		ID: json.RawMessage(`"perm-1"`), Method: "session/request_permission",
	})
	if permission.JSONRPC != "2.0" || string(permission.ID) != `"perm-1"` || permission.Error != nil {
		t.Fatalf("permission refusal frame = %+v", permission)
	}
	if string(permission.Result) != `{"outcome":{"outcome":"cancelled"}}` {
		t.Fatalf("permission refusal result = %q", string(permission.Result))
	}
	fs := openCodeACPRefusal(rpcMessage{ID: json.RawMessage(`"fs-1"`), Method: "fs/read_text_file"})
	if fs.Error == nil || fs.Error.Code != -32601 || fs.Error.Message != "Method not found" || len(fs.Result) != 0 {
		t.Fatalf("fs refusal frame = %+v", fs)
	}
}

func TestOpenCodeToolTrackerIdentity(t *testing.T) {
	index, err := newOpenCodeToolIndex([]string{"screenshot", "click"})
	if err != nil {
		t.Fatal(err)
	}
	tracker := newOpenCodeToolTracker(index)
	canonical, err := tracker.start("call-1", "fazai_screenshot")
	if err != nil || canonical != "mcp__fazai__screenshot" {
		t.Fatalf("start canonical=%q err=%v", canonical, err)
	}
	if _, err := tracker.start("call-1", "fazai_click"); err == nil {
		t.Fatal("duplicate active toolCallId accepted")
	}
	for _, bad := range []struct {
		name string
		id   string
		tool string
	}{
		{"unknown server tool", "call-2", "shell"},
		{"foreign MCP spelling", "call-2", "mcp__fazai__screenshot"},
		{"unknown fazai tool", "call-2", "fazai_run_command"},
	} {
		t.Run(bad.name, func(t *testing.T) {
			if _, err := tracker.start(bad.id, bad.tool); err == nil {
				t.Fatal("unknown initial tool call accepted")
			}
		})
	}
	if _, err := tracker.permission("missing", "fazai_screenshot"); err == nil {
		t.Fatal("permission for an inactive toolCallId accepted")
	}
	if _, err := tracker.permission("call-1", "fazai_click"); err == nil {
		t.Fatal("permission with a mismatched tool name accepted")
	}
	if _, err := tracker.permission("call-1", ""); err == nil {
		t.Fatal("permission with omitted tool name accepted")
	}
	got, err := tracker.permission("call-1", "fazai_screenshot")
	if err != nil || got != "mcp__fazai__screenshot" {
		t.Fatalf("permission canonical=%q err=%v", got, err)
	}
	if _, err := tracker.permission("call-1", "fazai_screenshot"); err == nil {
		t.Fatal("duplicate permission for one tool call accepted")
	}
	if err := tracker.finish("missing"); err == nil {
		t.Fatal("completion for an inactive toolCallId accepted")
	}
	if err := tracker.finish("call-1"); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if _, err := tracker.permission("call-1", "fazai_screenshot"); err == nil {
		t.Fatal("permission accepted after the tool call finished")
	}
	if _, err := tracker.start("call-1", "fazai_screenshot"); err == nil {
		t.Fatal("completed toolCallId replay accepted")
	}
	tracker.reset()
	if _, err := tracker.start("call-1", "fazai_screenshot"); err != nil {
		t.Fatalf("per-turn tracker reset rejected a new generation of the same ID: %v", err)
	}
}

func TestOpenCodeToolTrackerBoundsToolCallID(t *testing.T) {
	index, err := newOpenCodeToolIndex([]string{"screenshot"})
	if err != nil {
		t.Fatal(err)
	}
	tracker := newOpenCodeToolTracker(index)
	if _, err := tracker.start(strings.Repeat("x", maxOpenCodeToolCallIDBytes), "fazai_screenshot"); err != nil {
		t.Fatalf("boundary-length toolCallId rejected: %v", err)
	}
	if _, err := tracker.start(strings.Repeat("x", maxOpenCodeToolCallIDBytes+1), "fazai_screenshot"); err == nil {
		t.Fatal("oversized toolCallId accepted")
	}
	if len(tracker.active) != 1 {
		t.Fatalf("oversized toolCallId changed tracker identity map: %d active", len(tracker.active))
	}
}
