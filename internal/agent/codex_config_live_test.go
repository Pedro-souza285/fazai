package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
	toolregistry "github.com/nathabonfim59/fazai/internal/tools"
)

const (
	liveCodexStrictConfigEnv      = "FAZAI_LIVE_CODEX"
	liveCodexFakeMCPEnv           = "FAZAI_LIVE_CODEX_FAKE_MCP"
	liveCodexFakeMCPMarkerDirEnv  = "FAZAI_LIVE_CODEX_FAKE_MCP_MARKERS"
	liveCodexLateNotificationMax  = 750 * time.Millisecond
	liveCodexMCPListMarker        = "tools/list\n"
	liveCodexMCPCallMarker        = "tools/call\n"
	liveCodexMCPListMarkerFile    = "list"
	liveCodexMCPCallMarkerFile    = "call"
	liveCodexFakeMCPCallRejection = "strict-config probe does not run tools"
	liveCodexLateDrainMax         = inboundBuffer
)

func validLiveCodexFakeMCPArgv(argv []string) bool {
	return len(argv) == 2 && argv[1] == "mcp"
}

func init() {
	if os.Getenv(liveCodexFakeMCPEnv) != "1" {
		return
	}
	if !validLiveCodexFakeMCPArgv(os.Args) {
		os.Exit(2)
	}
	os.Exit(runLiveCodexStrictMCPChild())
}

func liveCodexStrictMCPTools() ([]mcp.Tool, error) {
	registry, err := toolregistry.New(toolregistry.Dependencies{})
	if err != nil {
		return nil, fmt.Errorf("build production tool registry: %w", err)
	}
	return registry.List(), nil
}

type liveCodexStrictMCPProxy struct {
	tools      []mcp.Tool
	listMarker string
	callMarker string
	cancel     context.CancelFunc
}

func newLiveCodexStrictMCPProxy(tools []mcp.Tool, markerDir string, cancel context.CancelFunc) *liveCodexStrictMCPProxy {
	if cancel == nil {
		cancel = func() {}
	}
	return &liveCodexStrictMCPProxy{
		tools:      cloneLiveCodexMCPTools(tools),
		listMarker: filepath.Join(markerDir, liveCodexMCPListMarkerFile),
		callMarker: filepath.Join(markerDir, liveCodexMCPCallMarkerFile),
		cancel:     cancel,
	}
}

func cloneLiveCodexMCPTools(tools []mcp.Tool) []mcp.Tool {
	out := make([]mcp.Tool, len(tools))
	for i, tool := range tools {
		out[i] = tool
		out[i].InputSchema = append(json.RawMessage(nil), tool.InputSchema...)
	}
	return out
}

func writeLiveCodexMCPMarker(path, marker string) error {
	if err := os.WriteFile(path, []byte(marker), 0o600); err != nil {
		return fmt.Errorf("write fixed fake MCP marker: %w", err)
	}
	return nil
}

func (p *liveCodexStrictMCPProxy) ListTools(ctx context.Context) ([]mcp.Tool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := writeLiveCodexMCPMarker(p.listMarker, liveCodexMCPListMarker); err != nil {
		return nil, err
	}
	return cloneLiveCodexMCPTools(p.tools), nil
}

func (p *liveCodexStrictMCPProxy) CallTool(context.Context, mcp.CallParams) (mcp.CallResult, error) {
	_ = writeLiveCodexMCPMarker(p.callMarker, liveCodexMCPCallMarker)
	p.cancel()
	return mcp.CallResult{}, errors.New(liveCodexFakeMCPCallRejection)
}

func runLiveCodexStrictMCPChild() int {
	tools, err := liveCodexStrictMCPTools()
	if err != nil {
		return 2
	}
	markerDir := os.Getenv(liveCodexFakeMCPMarkerDirEnv)
	if markerDir == "" {
		return 2
	}
	serveCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proxy := newLiveCodexStrictMCPProxy(tools, markerDir, cancel)
	if err := mcp.Serve(serveCtx, os.Stdin, os.Stdout, proxy); err != nil {
		return 2
	}
	return 0
}

func newLiveCodexStrictMCPWrapper(t *testing.T) (exe, listMarker, callMarker string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	markerDir := filepath.Join(dir, "markers")
	if err := os.Mkdir(markerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	listMarker = filepath.Join(markerDir, liveCodexMCPListMarkerFile)
	callMarker = filepath.Join(markerDir, liveCodexMCPCallMarkerFile)
	exe = filepath.Join(dir, "fazai-mcp")
	script := fmt.Sprintf("#!/bin/sh\n%s=1 %s=%s exec %s \"$@\"\n",
		liveCodexFakeMCPEnv, liveCodexFakeMCPMarkerDirEnv, shellQuote(markerDir), shellQuote(self))
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe, listMarker, callMarker
}

func canonicalLiveCodexStrictTools(tools []mcp.Tool) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		out = append(out, toolPrefix+tool.Name)
	}
	sort.Strings(out)
	return out
}

func checkLiveCodexMCPMarker(path, want string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("lstat fixed fake MCP marker: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("fixed fake MCP marker is not a regular file")
	}
	if info.Size() != int64(len(want)) {
		return fmt.Errorf("fixed fake MCP marker size = %d, want %d", info.Size(), len(want))
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read fixed fake MCP marker: %w", err)
	}
	if string(raw) != want {
		return errors.New("fixed fake MCP marker content mismatch")
	}
	return nil
}

func requireLiveCodexMCPListMarker(t *testing.T, path string) {
	t.Helper()
	if err := checkLiveCodexMCPMarker(path, liveCodexMCPListMarker); err != nil {
		t.Fatalf("invalid fixed MCP list marker: %v", err)
	}
}

func requireNoLiveCodexMCPCallMarker(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("forbidden MCP call marker exists or cannot be checked: %v", err)
	}
}

func validateLiveCodexLateFrame(sess *CodexSession, m rpcMessage) error {
	if m.Method == "" {
		return errors.New("late frame was a response or malformed non-notification")
	}
	startup := &codexStartup{threadID: sess.threadID, notifiedThreadID: sess.threadID}
	return startup.notification(m)
}

func drainLiveCodexLateQueue(sess *CodexSession) error {
	for i := 0; i < liveCodexLateDrainMax; i++ {
		select {
		case m, ok := <-sess.proc.inbound:
			if !ok {
				return errors.New("agent process closed output during late notification drain")
			}
			if err := validateLiveCodexLateFrame(sess, m); err != nil {
				return err
			}
		default:
			return nil
		}
	}
	select {
	case m, ok := <-sess.proc.inbound:
		if !ok {
			return errors.New("agent process closed output during late notification drain")
		}
		if err := validateLiveCodexLateFrame(sess, m); err != nil {
			return err
		}
		return errors.New("late notification queue remained non-empty after bounded drain")
	default:
		return nil
	}
}

func liveCodexLateViolation(sess *CodexSession, grace time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	for {
		m, err := sess.proc.recv(ctx)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return drainLiveCodexLateQueue(sess)
			}
			return fmt.Errorf("receive late notification: %w", err)
		}
		if err := validateLiveCodexLateFrame(sess, m); err != nil {
			return err
		}
	}
}

func observeLiveCodexLateNotifications(t *testing.T, sess *CodexSession) {
	t.Helper()
	if err := liveCodexLateViolation(sess, liveCodexLateNotificationMax); err != nil {
		t.Fatalf("late notification validation failed: %v", err)
	}
}

func TestCodexStrictConfigFakeMCPArgvGuard(t *testing.T) {
	if !validLiveCodexFakeMCPArgv([]string{"fazai", "mcp"}) {
		t.Fatal("literal mcp argv rejected")
	}
	for _, argv := range [][]string{
		nil,
		{"fazai"},
		{"fazai", "serve"},
		{"fazai", "mcp", "extra"},
	} {
		if validLiveCodexFakeMCPArgv(argv) {
			t.Fatalf("non-literal mcp argv %v accepted", argv)
		}
	}
}

func TestCodexStrictConfigFakeProxy(t *testing.T) {
	production, err := liveCodexStrictMCPTools()
	if err != nil {
		t.Fatal(err)
	}
	if len(production) == 0 {
		t.Fatal("production tool registry is empty")
	}
	for _, tool := range production {
		if tool.Name == "" || tool.Description == "" || !rawObject(tool.InputSchema) {
			t.Fatalf("production tool descriptor is incomplete: %q", tool.Name)
		}
	}

	markerDir := t.TempDir()
	callCanceled := false
	proxy := newLiveCodexStrictMCPProxy(production, markerDir, func() { callCanceled = true })
	for i := 0; i < 2; i++ {
		listed, err := proxy.ListTools(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(listed, production) {
			t.Fatalf("fake MCP tools differ from production registry inventory")
		}
		requireLiveCodexMCPListMarker(t, filepath.Join(markerDir, liveCodexMCPListMarkerFile))
	}
	result, err := proxy.CallTool(context.Background(), mcp.CallParams{Name: production[0].Name, Arguments: json.RawMessage(`{}`)})
	if err == nil || !strings.Contains(err.Error(), liveCodexFakeMCPCallRejection) {
		t.Fatalf("forbidden CallTool error = %v, want fixed rejection", err)
	}
	if len(result.Content) != 0 || result.IsError {
		t.Fatalf("forbidden CallTool result = %+v, want empty", result)
	}
	if !callCanceled {
		t.Fatal("forbidden CallTool did not invoke the fake MCP child cancel callback")
	}
	if err := checkLiveCodexMCPMarker(filepath.Join(markerDir, liveCodexMCPCallMarkerFile), liveCodexMCPCallMarker); err != nil {
		t.Fatalf("invalid fixed MCP call marker: %v", err)
	}
	entries, err := os.ReadDir(markerDir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	if !reflect.DeepEqual(names, []string{liveCodexMCPCallMarkerFile, liveCodexMCPListMarkerFile}) {
		t.Fatalf("fake MCP marker files = %v, want only fixed list/call markers", names)
	}
}

func TestCodexStrictConfigFakeProxyCallCancelOnMarkerFailure(t *testing.T) {
	production, err := liveCodexStrictMCPTools()
	if err != nil {
		t.Fatal(err)
	}
	if len(production) == 0 {
		t.Fatal("production tool registry is empty")
	}
	missingMarkerDir := filepath.Join(t.TempDir(), "missing")
	canceled := false
	proxy := newLiveCodexStrictMCPProxy(production, missingMarkerDir, func() { canceled = true })
	_, err = proxy.CallTool(context.Background(), mcp.CallParams{Name: production[0].Name, Arguments: json.RawMessage(`{}`)})
	if err == nil || !strings.Contains(err.Error(), liveCodexFakeMCPCallRejection) {
		t.Fatalf("forbidden CallTool error = %v, want fixed rejection", err)
	}
	if !canceled {
		t.Fatal("forbidden CallTool did not cancel the fake MCP child after marker write failure")
	}
}

func liveCodexGuardParams(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestCodexStrictConfigLateFrameGuard(t *testing.T) {
	sess := &CodexSession{threadID: fakeCodexThreadID}
	validStatus := liveCodexGuardParams(t, map[string]any{
		"threadId": fakeCodexThreadID,
		"status":   map[string]any{"type": "idle"},
	})
	if err := validateLiveCodexLateFrame(sess, rpcMessage{Method: "thread/status/changed", Params: validStatus}); err != nil {
		t.Fatalf("valid verified-thread status rejected: %v", err)
	}

	payload := "late-payload-should-never-leak"
	wrongStatus := liveCodexGuardParams(t, map[string]any{
		"threadId": "018f4d74-0000-7000-8000-000000000000",
		"status":   map[string]any{"type": "idle"},
	})
	warningParams := liveCodexGuardParams(t, map[string]any{"summary": payload})
	cases := []struct {
		name string
		m    rpcMessage
	}{
		{"response", rpcMessage{ID: json.RawMessage("1"), Result: json.RawMessage(`{}`)}},
		{"server request", rpcMessage{ID: json.RawMessage("1"), Method: "warning", Params: warningParams}},
		{"warning", rpcMessage{Method: "warning", Params: warningParams}},
		{"config warning", rpcMessage{Method: "configWarning", Params: warningParams}},
		{"deprecation notice", rpcMessage{Method: "deprecationNotice", Params: warningParams}},
		{"unknown", rpcMessage{Method: "vendorProbe/status/changed", Params: warningParams}},
		{"native malformed", rpcMessage{Method: "thread/started", Params: json.RawMessage(`{}`)}},
		{"wrong thread", rpcMessage{Method: "thread/status/changed", Params: wrongStatus}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateLiveCodexLateFrame(sess, tc.m)
			if err == nil {
				t.Fatal("late frame was accepted, want fatal rejection")
			}
			if strings.Contains(err.Error(), payload) {
				t.Fatalf("late frame payload leaked in error %q", err.Error())
			}
		})
	}
}

func newLiveCodexLateTestSession() *CodexSession {
	return &CodexSession{
		threadID: fakeCodexThreadID,
		proc:     &rpcProcess{inbound: make(chan rpcMessage, liveCodexLateDrainMax+1)},
	}
}

func liveCodexLateIdleMessage(t *testing.T) rpcMessage {
	t.Helper()
	return rpcMessage{Method: "thread/status/changed", Params: liveCodexGuardParams(t, map[string]any{
		"threadId": fakeCodexThreadID,
		"status":   map[string]any{"type": "idle"},
	})}
}

func TestCodexStrictConfigLateDrainAtDeadline(t *testing.T) {
	t.Run("queued warning is fatal", func(t *testing.T) {
		sess := newLiveCodexLateTestSession()
		payload := "queued-warning-payload-should-never-leak"
		sess.proc.inbound <- rpcMessage{Method: "warning", Params: liveCodexGuardParams(t, map[string]any{"summary": payload})}
		err := liveCodexLateViolation(sess, 0)
		if err == nil {
			t.Fatal("queued warning at the grace deadline was accepted")
		}
		if strings.Contains(err.Error(), payload) {
			t.Fatalf("queued warning payload leaked in error %q", err.Error())
		}
	})

	t.Run("bounded valid queue drains", func(t *testing.T) {
		sess := newLiveCodexLateTestSession()
		for i := 0; i < liveCodexLateDrainMax; i++ {
			sess.proc.inbound <- liveCodexLateIdleMessage(t)
		}
		if err := liveCodexLateViolation(sess, 0); err != nil {
			t.Fatalf("bounded queued safe frames rejected: %v", err)
		}
	})

	t.Run("residual queue is fatal", func(t *testing.T) {
		sess := newLiveCodexLateTestSession()
		for i := 0; i < liveCodexLateDrainMax+1; i++ {
			sess.proc.inbound <- liveCodexLateIdleMessage(t)
		}
		err := liveCodexLateViolation(sess, 0)
		if err == nil || !strings.Contains(err.Error(), "remained non-empty after bounded drain") {
			t.Fatalf("residual queue error = %v, want bounded-drain rejection", err)
		}
	})
}

func TestLiveCodexStrictConfig(t *testing.T) {
	if os.Getenv(liveCodexStrictConfigEnv) != "1" {
		t.Skip("set FAZAI_LIVE_CODEX=1 to run the installed-Codex strict-config probe")
	}
	productionTools, err := liveCodexStrictMCPTools()
	if err != nil {
		t.Fatal(err)
	}
	mcpExe, listMarker, callMarker := newLiveCodexStrictMCPWrapper(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	opts := Options{
		Kind:              core.AgentCodex,
		MCPExecutable:     mcpExe,
		Socket:            filepath.Join(t.TempDir(), "fazai.sock"),
		SessionCapability: "strict-config-probe-capability",
	}
	sess, err := NewCodex(ctx, opts)
	if err != nil {
		t.Fatalf("NewCodex strict-config probe failed: %v", err)
	}
	if sess == nil {
		t.Fatal("NewCodex strict-config probe returned no session")
	}
	privateRoot := filepath.Dir(sess.cwd)
	cleaned := false
	cleanup := func() {
		if cleaned {
			return
		}
		cleaned = true
		if err := sess.Close(); err != nil {
			t.Errorf("close strict-config probe session: %v", err)
		}
		select {
		case <-sess.Done():
		case <-time.After(2 * time.Second):
			t.Error("strict-config probe session was not reaped")
		}
		if _, err := os.Lstat(privateRoot); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("strict-config probe private tree remains after cleanup: %v", err)
		}
	}
	t.Cleanup(cleanup)

	configPath := filepath.Join(privateRoot, "codex", "config.toml")
	rawConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read generated strict config: %v", err)
	}
	features := codexTOMLAssignments(t, string(rawConfig), "[features]")
	for _, alias := range codexDeprecatedFeatureAliases {
		if _, ok := features[alias]; ok {
			t.Fatalf("generated config still contains deprecated [features].%s", alias)
		}
	}
	if _, ok := features["multi_agent"]; ok {
		t.Fatal("generated config re-added deprecated [features].multi_agent")
	}

	if got, want := sess.Init().Tools, canonicalLiveCodexStrictTools(productionTools); !reflect.DeepEqual(got, want) {
		t.Fatalf("verified MCP tools = %v, want exact production inventory %v", got, want)
	}
	if sess.Model() == "" {
		t.Fatal("verified effective model is empty")
	}

	observeLiveCodexLateNotifications(t, sess)
	requireLiveCodexMCPListMarker(t, listMarker)

	var evs turnEvents
	res, err := sess.Turn(ctx, "Reply with OK", evs.fn)
	if err != nil {
		t.Fatalf("strict-config probe Turn failed: %v", err)
	}
	if res.Cancelled || res.SessionID != sess.ThreadID() || res.Model != sess.Model() || res.Usage.Turns != 1 {
		t.Fatal("strict-config probe returned an unexpected terminal result")
	}
	finalText := ""
	for _, ev := range evs.snapshot() {
		switch ev := ev.(type) {
		case AssistantText:
			finalText = ev.Text
		case ToolUse:
			t.Fatal("strict-config probe emitted unexpected tool use")
		}
	}
	if strings.TrimSpace(finalText) != "OK" {
		t.Fatal("strict-config probe final assistant text was not OK")
	}

	cleanup()
	requireNoLiveCodexMCPCallMarker(t, callMarker)
}
