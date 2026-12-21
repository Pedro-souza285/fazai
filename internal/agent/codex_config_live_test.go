package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
	toolregistry "github.com/nathabonfim59/fazai/internal/tools"
)

const (
	liveCodexStrictConfigEnv             = "FAZAI_LIVE_CODEX"
	liveCodexFakeMCPEnv                  = "FAZAI_LIVE_CODEX_FAKE_MCP"
	liveCodexFakeMCPMarkerDirEnv         = "FAZAI_LIVE_CODEX_FAKE_MCP_MARKERS"
	liveCodexLateNotificationMax         = 750 * time.Millisecond
	liveCodexMCPListMarker               = "tools/list\n"
	liveCodexMCPWindowsCallMarker        = "windows\n"
	liveCodexMCPDuplicateCallMarker      = "duplicate windows call\n"
	liveCodexMCPUnexpectedCallMarker     = "unexpected MCP call\n"
	liveCodexMCPListMarkerFile           = "list"
	liveCodexMCPWindowsCallMarkerFile    = "call-windows-once"
	liveCodexMCPDuplicateCallMarkerFile  = "call-windows-duplicate"
	liveCodexMCPUnexpectedCallMarkerFile = "call-unexpected"
	liveCodexMCPWindowsTool              = "windows"
	liveCodexMCPWindowsResult            = "No windows.\n"
	liveCodexMCPUnexpectedRejection      = "strict-config probe rejected an unexpected MCP call"
	liveCodexMCPDuplicateRejection       = "strict-config probe rejected a duplicate MCP call"
	liveCodexMCPRecordFailure            = "strict-config probe could not record the MCP call"
	liveCodexLateDrainMax                = inboundBuffer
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
	tools   []mcp.Tool
	markers liveCodexStrictMCPMarkers
	cancel  context.CancelFunc
}

func newLiveCodexStrictMCPProxy(tools []mcp.Tool, markerDir string, cancel context.CancelFunc) *liveCodexStrictMCPProxy {
	if cancel == nil {
		cancel = func() {}
	}
	return &liveCodexStrictMCPProxy{
		tools:   cloneLiveCodexMCPTools(tools),
		markers: newLiveCodexStrictMCPMarkers(markerDir),
		cancel:  cancel,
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

func createLiveCodexMCPMarkerOnce(path, marker string) (bool, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("create fixed fake MCP marker: %w", err)
	}
	if _, err := f.Write([]byte(marker)); err != nil {
		_ = f.Close()
		return false, fmt.Errorf("write fixed fake MCP marker: %w", err)
	}
	if err := f.Close(); err != nil {
		return false, fmt.Errorf("close fixed fake MCP marker: %w", err)
	}
	return true, nil
}

func recordLiveCodexMCPViolation(path, marker string) error {
	_, err := createLiveCodexMCPMarkerOnce(path, marker)
	return err
}

func validLiveCodexWindowsArguments(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return false
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return false
	}
	return len(args) == 0
}

func (p *liveCodexStrictMCPProxy) ListTools(ctx context.Context) ([]mcp.Tool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := writeLiveCodexMCPMarker(p.markers.list, liveCodexMCPListMarker); err != nil {
		return nil, err
	}
	return cloneLiveCodexMCPTools(p.tools), nil
}

func (p *liveCodexStrictMCPProxy) CallTool(ctx context.Context, params mcp.CallParams) (mcp.CallResult, error) {
	if err := ctx.Err(); err != nil {
		return mcp.CallResult{}, err
	}
	if params.Name != liveCodexMCPWindowsTool || !validLiveCodexWindowsArguments(params.Arguments) {
		err := recordLiveCodexMCPViolation(p.markers.unexpected, liveCodexMCPUnexpectedCallMarker)
		p.cancel()
		if err != nil {
			return mcp.CallResult{}, errors.New(liveCodexMCPRecordFailure)
		}
		return mcp.CallResult{}, errors.New(liveCodexMCPUnexpectedRejection)
	}
	created, err := createLiveCodexMCPMarkerOnce(p.markers.windows, liveCodexMCPWindowsCallMarker)
	if err != nil {
		p.cancel()
		return mcp.CallResult{}, errors.New(liveCodexMCPRecordFailure)
	}
	if !created {
		err := recordLiveCodexMCPViolation(p.markers.duplicate, liveCodexMCPDuplicateCallMarker)
		p.cancel()
		if err != nil {
			return mcp.CallResult{}, errors.New(liveCodexMCPRecordFailure)
		}
		return mcp.CallResult{}, errors.New(liveCodexMCPDuplicateRejection)
	}
	return mcp.CallResult{Content: []mcp.Content{{Type: "text", Text: liveCodexMCPWindowsResult}}}, nil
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

type liveCodexStrictMCPMarkers struct {
	dir        string
	list       string
	windows    string
	duplicate  string
	unexpected string
}

func newLiveCodexStrictMCPMarkers(markerDir string) liveCodexStrictMCPMarkers {
	return liveCodexStrictMCPMarkers{
		dir:        markerDir,
		list:       filepath.Join(markerDir, liveCodexMCPListMarkerFile),
		windows:    filepath.Join(markerDir, liveCodexMCPWindowsCallMarkerFile),
		duplicate:  filepath.Join(markerDir, liveCodexMCPDuplicateCallMarkerFile),
		unexpected: filepath.Join(markerDir, liveCodexMCPUnexpectedCallMarkerFile),
	}
}

func newLiveCodexStrictMCPWrapper(t *testing.T) (string, liveCodexStrictMCPMarkers) {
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
	markers := newLiveCodexStrictMCPMarkers(markerDir)
	exe := filepath.Join(dir, "fazai-mcp")
	script := fmt.Sprintf("#!/bin/sh\n%s=1 %s=%s exec %s \"$@\"\n",
		liveCodexFakeMCPEnv, liveCodexFakeMCPMarkerDirEnv, shellQuote(markerDir), shellQuote(self))
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe, markers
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

func requireNoLiveCodexMCPMarker(t *testing.T, path, what string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s exists or cannot be checked: %v", what, err)
	}
}

func requireNoLiveCodexMCPCallMarkers(t *testing.T, markers liveCodexStrictMCPMarkers) {
	t.Helper()
	requireNoLiveCodexMCPMarker(t, markers.windows, "windows MCP call marker")
	requireNoLiveCodexMCPMarker(t, markers.duplicate, "duplicate MCP call marker")
	requireNoLiveCodexMCPMarker(t, markers.unexpected, "unexpected MCP call marker")
}

func requireLiveCodexMCPExactlyOneWindowsCall(t *testing.T, markers liveCodexStrictMCPMarkers) {
	t.Helper()
	if err := checkLiveCodexMCPMarker(markers.windows, liveCodexMCPWindowsCallMarker); err != nil {
		t.Fatalf("invalid fixed windows MCP call marker: %v", err)
	}
	requireNoLiveCodexMCPMarker(t, markers.duplicate, "duplicate MCP call marker")
	requireNoLiveCodexMCPMarker(t, markers.unexpected, "unexpected MCP call marker")
	entries, err := os.ReadDir(markers.dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	want := []string{liveCodexMCPWindowsCallMarkerFile, liveCodexMCPListMarkerFile}
	sort.Strings(want)
	if !reflect.DeepEqual(names, want) {
		t.Fatal("fake MCP marker files differ from the expected fixed set")
	}
}

func requireLiveCodexWindowsToolSchema(t *testing.T, tools []mcp.Tool) {
	t.Helper()
	var windows *mcp.Tool
	for i := range tools {
		if tools[i].Name == liveCodexMCPWindowsTool {
			windows = &tools[i]
			break
		}
	}
	if windows == nil {
		t.Fatal("production tool registry does not contain windows")
	}
	if windows.Description == "" {
		t.Fatal("production windows tool has no description")
	}
	var schema map[string]json.RawMessage
	if err := json.Unmarshal(windows.InputSchema, &schema); err != nil {
		t.Fatalf("production windows schema is not an object: %v", err)
	}
	if len(schema) != 3 {
		t.Fatal("production windows schema does not have exactly type/properties/additionalProperties")
	}
	if got := string(schema["type"]); got != `"object"` {
		t.Fatalf("production windows schema type = %s, want object", got)
	}
	if got := string(schema["additionalProperties"]); got != "false" {
		t.Fatalf("production windows schema additionalProperties = %s, want false", got)
	}
	if _, ok := schema["required"]; ok {
		t.Fatal("production windows schema unexpectedly has required arguments")
	}
	var properties map[string]json.RawMessage
	if err := json.Unmarshal(schema["properties"], &properties); err != nil || properties == nil {
		t.Fatalf("production windows schema properties invalid: %v", err)
	}
	if len(properties) != 0 {
		t.Fatal("production windows schema has unexpected properties")
	}
	for i, raw := range []json.RawMessage{
		nil,
		json.RawMessage(`{}`),
	} {
		if !validLiveCodexWindowsArguments(raw) {
			t.Fatalf("canonical no-argument windows call case %d rejected", i)
		}
	}
	for i, raw := range []json.RawMessage{
		json.RawMessage(`null`),
		json.RawMessage(`[]`),
		json.RawMessage(`{"unexpected":true}`),
	} {
		if validLiveCodexWindowsArguments(raw) {
			t.Fatalf("non-canonical windows arguments case %d accepted", i)
		}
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

func requireLiveCodexProductionTools(t *testing.T) []mcp.Tool {
	t.Helper()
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
	requireLiveCodexWindowsToolSchema(t, production)
	return production
}

func requireLiveCodexSyntheticWindowsResult(t *testing.T, result mcp.CallResult) {
	t.Helper()
	if result.IsError || len(result.Content) != 1 {
		t.Fatal("windows call did not return exactly one synthetic content block")
	}
	if result.Content[0].Type != "text" || result.Content[0].Text != liveCodexMCPWindowsResult ||
		result.Content[0].Data != "" || result.Content[0].MimeType != "" {
		t.Fatal("windows call returned unexpected synthetic content")
	}
}

func requireLiveCodexFixedCallError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatal("MCP call unexpectedly succeeded, want fixed rejection")
	}
	if err.Error() != want {
		t.Fatal("MCP call returned a non-fixed error")
	}
}

func TestCodexStrictConfigFakeProxy(t *testing.T) {
	production := requireLiveCodexProductionTools(t)

	t.Run("list inventory", func(t *testing.T) {
		markerDir := t.TempDir()
		markers := newLiveCodexStrictMCPMarkers(markerDir)
		proxy := newLiveCodexStrictMCPProxy(production, markerDir, nil)
		for i := 0; i < 2; i++ {
			listed, err := proxy.ListTools(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(listed, production) {
				t.Fatal("fake MCP tools differ from production registry inventory")
			}
			requireLiveCodexMCPListMarker(t, markers.list)
		}
		requireNoLiveCodexMCPCallMarkers(t, markers)
	})

	t.Run("expected windows call", func(t *testing.T) {
		markerDir := t.TempDir()
		markers := newLiveCodexStrictMCPMarkers(markerDir)
		canceled := false
		proxy := newLiveCodexStrictMCPProxy(production, markerDir, func() { canceled = true })
		if _, err := proxy.ListTools(context.Background()); err != nil {
			t.Fatal(err)
		}
		result, err := proxy.CallTool(context.Background(), mcp.CallParams{Name: liveCodexMCPWindowsTool, Arguments: json.RawMessage(`{}`)})
		if err != nil {
			t.Fatal("canonical windows call rejected")
		}
		requireLiveCodexSyntheticWindowsResult(t, result)
		if canceled {
			t.Fatal("canonical windows call canceled the fake MCP child")
		}
		requireLiveCodexMCPExactlyOneWindowsCall(t, markers)
	})

	t.Run("expected omitted windows arguments", func(t *testing.T) {
		markerDir := t.TempDir()
		markers := newLiveCodexStrictMCPMarkers(markerDir)
		canceled := false
		proxy := newLiveCodexStrictMCPProxy(production, markerDir, func() { canceled = true })
		if _, err := proxy.ListTools(context.Background()); err != nil {
			t.Fatal(err)
		}
		result, err := proxy.CallTool(context.Background(), mcp.CallParams{Name: liveCodexMCPWindowsTool})
		if err != nil {
			t.Fatal("omitted-arguments windows call rejected")
		}
		requireLiveCodexSyntheticWindowsResult(t, result)
		if canceled {
			t.Fatal("omitted-arguments windows call canceled the fake MCP child")
		}
		requireLiveCodexMCPExactlyOneWindowsCall(t, markers)
	})

	t.Run("unexpected tool denied", func(t *testing.T) {
		markerDir := t.TempDir()
		markers := newLiveCodexStrictMCPMarkers(markerDir)
		canceled := false
		proxy := newLiveCodexStrictMCPProxy(production, markerDir, func() { canceled = true })
		result, err := proxy.CallTool(context.Background(), mcp.CallParams{Name: "screenshot", Arguments: json.RawMessage(`{}`)})
		requireLiveCodexFixedCallError(t, err, liveCodexMCPUnexpectedRejection)
		if len(result.Content) != 0 || result.IsError {
			t.Fatal("unexpected MCP call returned content")
		}
		if !canceled {
			t.Fatal("unexpected MCP call did not cancel the fake MCP child")
		}
		if err := checkLiveCodexMCPMarker(markers.unexpected, liveCodexMCPUnexpectedCallMarker); err != nil {
			t.Fatalf("invalid fixed unexpected-call marker: %v", err)
		}
		requireNoLiveCodexMCPMarker(t, markers.windows, "windows MCP call marker")
	})

	t.Run("unexpected arguments denied without payload logging", func(t *testing.T) {
		payload := "arguments-payload-should-never-leak"
		cases := []json.RawMessage{
			json.RawMessage(`null`),
			json.RawMessage(`[]`),
			json.RawMessage(`{"payload":"` + payload + `"}`),
		}
		for i, raw := range cases {
			t.Run(fmt.Sprintf("case%d", i), func(t *testing.T) {
				markerDir := t.TempDir()
				markers := newLiveCodexStrictMCPMarkers(markerDir)
				canceled := false
				proxy := newLiveCodexStrictMCPProxy(production, markerDir, func() { canceled = true })
				_, err := proxy.CallTool(context.Background(), mcp.CallParams{Name: liveCodexMCPWindowsTool, Arguments: raw})
				requireLiveCodexFixedCallError(t, err, liveCodexMCPUnexpectedRejection)
				if strings.Contains(err.Error(), payload) {
					t.Fatal("MCP call error contains raw arguments")
				}
				if !canceled {
					t.Fatal("unexpected windows arguments did not cancel the fake MCP child")
				}
				if err := checkLiveCodexMCPMarker(markers.unexpected, liveCodexMCPUnexpectedCallMarker); err != nil {
					t.Fatalf("invalid fixed unexpected-call marker: %v", err)
				}
				requireNoLiveCodexMCPMarker(t, markers.windows, "windows MCP call marker")
			})
		}
	})

	t.Run("duplicate denied across proxy restart", func(t *testing.T) {
		markerDir := t.TempDir()
		markers := newLiveCodexStrictMCPMarkers(markerDir)
		firstCanceled := false
		first := newLiveCodexStrictMCPProxy(production, markerDir, func() { firstCanceled = true })
		result, err := first.CallTool(context.Background(), mcp.CallParams{Name: liveCodexMCPWindowsTool, Arguments: json.RawMessage(`{}`)})
		if err != nil {
			t.Fatal("canonical windows call rejected")
		}
		requireLiveCodexSyntheticWindowsResult(t, result)
		_, err = first.CallTool(context.Background(), mcp.CallParams{Name: liveCodexMCPWindowsTool, Arguments: json.RawMessage(`{}`)})
		requireLiveCodexFixedCallError(t, err, liveCodexMCPDuplicateRejection)
		if !firstCanceled {
			t.Fatal("duplicate windows call did not cancel the first fake MCP child")
		}
		if err := checkLiveCodexMCPMarker(markers.duplicate, liveCodexMCPDuplicateCallMarker); err != nil {
			t.Fatalf("invalid fixed duplicate-call marker: %v", err)
		}

		restartCanceled := false
		restarted := newLiveCodexStrictMCPProxy(production, markerDir, func() { restartCanceled = true })
		_, err = restarted.CallTool(context.Background(), mcp.CallParams{Name: liveCodexMCPWindowsTool, Arguments: json.RawMessage(`{}`)})
		requireLiveCodexFixedCallError(t, err, liveCodexMCPDuplicateRejection)
		if !restartCanceled {
			t.Fatal("restarted fake MCP child did not reject the repeated windows call")
		}
		if err := checkLiveCodexMCPMarker(markers.windows, liveCodexMCPWindowsCallMarker); err != nil {
			t.Fatalf("invalid fixed windows-call marker after restart: %v", err)
		}
		requireNoLiveCodexMCPMarker(t, markers.unexpected, "unexpected MCP call marker")
	})
}

func TestCodexStrictConfigFakeProxyCallCancelOnMarkerFailure(t *testing.T) {
	production := requireLiveCodexProductionTools(t)
	missingMarkerDir := filepath.Join(t.TempDir(), "missing")
	canceled := false
	proxy := newLiveCodexStrictMCPProxy(production, missingMarkerDir, func() { canceled = true })
	_, err := proxy.CallTool(context.Background(), mcp.CallParams{Name: liveCodexMCPWindowsTool, Arguments: json.RawMessage(`{}`)})
	requireLiveCodexFixedCallError(t, err, liveCodexMCPRecordFailure)
	if !canceled {
		t.Fatal("windows call did not cancel the fake MCP child after marker write failure")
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
	if runtime.GOOS == "windows" {
		// The MCP wrapper is a /bin/sh script; Windows has no sh to run it.
		t.Skip("the strict-config probe's MCP wrapper is a sh script; not supported on Windows")
	}
	productionTools := requireLiveCodexProductionTools(t)
	mcpExe, markers := newLiveCodexStrictMCPWrapper(t)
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
	top := codexTOMLAssignments(t, string(rawConfig), "")
	if got := top["approval_policy"]; got != `"never"` {
		t.Fatalf("generated config global approval_policy = %q, want never", got)
	}
	mcpServer := codexTOMLAssignments(t, string(rawConfig), "[mcp_servers.fazai]")
	if got := mcpServer["default_tools_approval_mode"]; got != `"approve"` {
		t.Fatalf("generated config fazai MCP default_tools_approval_mode = %q, want approve", got)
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
	requireLiveCodexMCPListMarker(t, markers.list)
	requireNoLiveCodexMCPCallMarkers(t, markers)

	var evs turnEvents
	prompt := "This is a protocol test. Call mcp__fazai__windows exactly once with arguments {}. Do not call any other tool. After it returns, reply with exactly OK."
	res, err := sess.Turn(ctx, prompt, evs.fn)
	if err != nil {
		t.Fatalf("strict-config probe Turn failed: %v", err)
	}
	if res.Cancelled || res.SessionID != sess.ThreadID() || res.Model != sess.Model() || res.Usage.Turns != 1 {
		t.Fatal("strict-config probe returned an unexpected terminal result")
	}
	finalText := ""
	var toolUses []ToolUse
	for _, ev := range evs.snapshot() {
		switch ev := ev.(type) {
		case AssistantText:
			finalText = ev.Text
		case ToolUse:
			toolUses = append(toolUses, ev)
		}
	}
	if len(toolUses) != 1 {
		t.Fatalf("strict-config probe emitted %d tool uses, want exactly one", len(toolUses))
	}
	if toolUses[0].ID == "" || toolUses[0].Name != toolPrefix+liveCodexMCPWindowsTool || len(toolUses[0].Input) != 0 {
		t.Fatalf("strict-config probe ToolUse metadata is not the canonical windows call: %q", toolUses[0].Name)
	}
	if strings.TrimSpace(finalText) != "OK" {
		t.Fatal("strict-config probe final assistant text was not OK")
	}

	cleanup()
	requireLiveCodexMCPExactlyOneWindowsCall(t, markers)
}
