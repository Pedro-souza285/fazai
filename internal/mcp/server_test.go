package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// rpcResp decodes one server reply line for assertions.
type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type fakeProxy struct {
	mu      sync.Mutex
	tools   []Tool
	listErr error
	callFn  func(ctx context.Context, p CallParams) (CallResult, error)
	calls   []CallParams
}

func (f *fakeProxy) ListTools(context.Context) ([]Tool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tools, f.listErr
}

func (f *fakeProxy) CallTool(ctx context.Context, p CallParams) (CallResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, p)
	f.mu.Unlock()
	if f.callFn != nil {
		return f.callFn(ctx, p)
	}
	return CallResult{Content: []Content{{Type: "text", Text: "ok"}}}, nil
}

func (f *fakeProxy) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeProxy) waitCalls(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for f.callCount() < n && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if f.callCount() != n {
		t.Fatalf("proxy saw %d calls, want %d", f.callCount(), n)
	}
}

// client is the test side of the stdio pipe pair.
type client struct {
	w      *io.PipeWriter
	r      *io.PipeReader
	ch     chan rpcResp
	closed bool
}

type rawResp struct {
	line []byte
	err  error
}

func newClient(t *testing.T, proxy Proxy) (*client, context.CancelFunc, chan error) {
	t.Helper()
	srvIn, cliOut := io.Pipe()
	cliIn, srvOut := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		done <- Serve(ctx, srvIn, srvOut, proxy)
		close(finished)
	}()
	c := &client{w: cliOut, r: cliIn, ch: make(chan rpcResp, 64)}
	raw := make(chan rawResp, 64)
	go func() {
		defer close(raw)
		r := bufio.NewReader(cliIn)
		for {
			line, err := r.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				raw <- rawResp{line: bytes.TrimSpace(line)}
			}
			if err != nil {
				return
			}
		}
	}()
	go func() {
		for r := range raw {
			var resp rpcResp
			if err := json.Unmarshal(r.line, &resp); err != nil {
				resp.Error = &struct {
					Code    int    `json:"code"`
					Message string `json:"message"`
				}{Code: 1, Message: "test: response is not valid JSON: " + string(r.line)}
			}
			c.ch <- resp
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = cliOut.Close()
		_ = cliIn.Close()
		select {
		case <-finished:
		case <-time.After(5 * time.Second):
			t.Error("Serve did not return after cleanup")
		}
	})
	return c, cancel, done
}

func (c *client) send(t *testing.T, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	c.sendRaw(t, string(b))
}

func (c *client) sendRaw(t *testing.T, line string) {
	t.Helper()
	if _, err := c.w.Write([]byte(line + "\n")); err != nil {
		t.Fatal(err)
	}
}

func (c *client) recv(t *testing.T) rpcResp {
	t.Helper()
	select {
	case r, ok := <-c.ch:
		if !ok || c.closed {
			t.Fatal("client stream ended")
		}
		if r.JSONRPC != jsonrpcVersion {
			t.Fatalf("jsonrpc = %q, want %q", r.JSONRPC, jsonrpcVersion)
		}
		if r.Error != nil && r.Error.Code == 1 {
			t.Fatal(r.Error.Message)
		}
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for response")
		return rpcResp{}
	}
}

// noReply asserts the server stays silent for a short window.
func (c *client) noReply(t *testing.T) {
	t.Helper()
	select {
	case r := <-c.ch:
		t.Fatalf("unexpected response: %s", r.ID)
	case <-time.After(100 * time.Millisecond):
	}
}

// handshake performs the normal MCP opening: initialize + initialized.
func (c *client) handshake(t *testing.T) {
	t.Helper()
	c.send(t, map[string]any{
		"jsonrpc": "2.0", "id": "hs", "method": "initialize",
		"params": map[string]any{
			"protocolVersion": ProtocolVersion,
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "test", "version": "0"},
		},
	})
	if r := c.recv(t); r.Error != nil {
		t.Fatalf("handshake: %+v", r.Error)
	}
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
}

func (c *client) callTool(t *testing.T, id any, name string, args map[string]any) rpcResp {
	t.Helper()
	params := map[string]any{"name": name}
	if args != nil {
		params["arguments"] = args
	}
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": params})
	return c.recv(t)
}

func TestHandshakeTranscript(t *testing.T) {
	fp := &fakeProxy{tools: []Tool{{
		Name:        "screenshot",
		Description: "Take a screenshot",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"output":{"type":"string"}}}`),
	}}}
	c, _, _ := newClient(t, fp)

	c.send(t, map[string]any{
		"jsonrpc": "2.0", "id": "init-1", "method": "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "claude-code", "version": "2.0"},
		},
	})
	r := c.recv(t)
	if string(r.ID) != `"init-1"` {
		t.Fatalf("id = %s, want init-1", r.ID)
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools map[string]any `json:"tools"`
		} `json:"capabilities"`
		ServerInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(r.Result, &init); err != nil {
		t.Fatal(err)
	}
	if init.ProtocolVersion != "2025-06-18" {
		t.Fatalf("protocolVersion = %q, want supported client version echoed", init.ProtocolVersion)
	}
	if init.Capabilities.Tools == nil {
		t.Fatal("capabilities.tools missing")
	}
	if init.ServerInfo.Name != "fazai" || init.ServerInfo.Version != "dev" {
		t.Fatalf("serverInfo = %+v", init.ServerInfo)
	}

	// Initialized notification: no reply; the next response must be ping's.
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "ping"})
	r = c.recv(t)
	if string(r.ID) != "2" || string(r.Result) != "{}" {
		t.Fatalf("ping reply = id %s result %s", r.ID, r.Result)
	}
	c.noReply(t)
}

func TestVersionNegotiation(t *testing.T) {
	for _, tc := range []struct {
		requested, want string
	}{
		{"2025-11-25", "2025-11-25"},
		{"2025-06-18", "2025-06-18"},
		{"2025-03-26", "2025-03-26"},
		{"2024-11-05", "2024-11-05"},
		{"1999-01-01", ProtocolVersion}, // unknown revision: advertise latest supported
		{"draft", ProtocolVersion},
	} {
		c, _, _ := newClient(t, &fakeProxy{})
		c.send(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize",
			"params": map[string]any{"protocolVersion": tc.requested, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "x", "version": "0"}}})
		r := c.recv(t)
		var res struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if err := json.Unmarshal(r.Result, &res); err != nil {
			t.Fatal(err)
		}
		if res.ProtocolVersion != tc.want {
			t.Fatalf("requested %q: protocolVersion = %q, want %q", tc.requested, res.ProtocolVersion, tc.want)
		}
	}
}

func TestInitializeValidation(t *testing.T) {
	for _, params := range []string{``, `42`, `null`, `{"capabilities":{}}`, `{"protocolVersion":""}`, `{"protocolVersion":42}`} {
		c, _, _ := newClient(t, &fakeProxy{})
		line := `{"jsonrpc":"2.0","id":1,"method":"initialize"`
		if params != "" {
			line += `,"params":` + params
		}
		c.sendRaw(t, line+`}`)
		if r := c.recv(t); r.Error == nil || r.Error.Code != codeInvalidParams {
			t.Fatalf("params %s: error = %+v", params, r.Error)
		}
	}

	// A second initialize after a successful one is rejected.
	c, _, _ := newClient(t, &fakeProxy{})
	c.handshake(t)
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 9, "method": "initialize",
		"params": map[string]any{"protocolVersion": ProtocolVersion, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "x", "version": "0"}}})
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeInvalidRequest || string(r.ID) != "9" {
		t.Fatalf("re-initialize: error = %+v id %s", r.Error, r.ID)
	}
}

func TestResponseCarriesResultXORError(t *testing.T) {
	c, _, _ := newClient(t, &fakeProxy{})
	c.sendRaw(t, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	r := c.recv(t)
	if r.Error == nil {
		t.Fatal("expected error")
	}
	if len(r.Result) != 0 {
		t.Fatalf("error response also carried result: %s", r.Result)
	}
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "initialize",
		"params": map[string]any{"protocolVersion": ProtocolVersion, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "x", "version": "0"}}})
	if r := c.recv(t); r.Error != nil || len(r.Result) == 0 {
		t.Fatalf("success response: error = %+v result = %s", r.Error, r.Result)
	}
}

func TestToolsRequireInitialized(t *testing.T) {
	fp := &fakeProxy{tools: []Tool{{Name: "click", InputSchema: json.RawMessage(`{}`)}}}
	c, _, _ := newClient(t, fp)

	// Before the initialized notification, tools/* requests are rejected but
	// ping still works.
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeNotInitialized {
		t.Fatalf("tools/list pre-init: %+v", r.Error)
	}
	r := c.callTool(t, 2, "click", map[string]any{})
	if r.Error == nil || r.Error.Code != codeNotInitialized {
		t.Fatalf("tools/call pre-init: %+v", r.Error)
	}
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "ping"})
	if r := c.recv(t); r.Error != nil {
		t.Fatalf("ping pre-init: %+v", r.Error)
	}
	if fp.callCount() != 0 {
		t.Fatal("proxy ran before initialized")
	}

	// An initialized notification sent before initialize unlocks nothing.
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if r := c.callTool(t, 4, "click", map[string]any{}); r.Error == nil || r.Error.Code != codeNotInitialized {
		t.Fatalf("tools/call after premature initialized: %+v", r.Error)
	}

	c.handshake(t)
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 5, "method": "tools/list"})
	if r := c.recv(t); r.Error != nil {
		t.Fatalf("tools/list post-init: %+v", r.Error)
	}
}

func TestNotificationMethodWithIDRejected(t *testing.T) {
	c, _, _ := newClient(t, &fakeProxy{})
	c.handshake(t)

	// A notification method carrying an id is an invalid request and is never
	// executed.
	c.sendRaw(t, `{"jsonrpc":"2.0","id":77,"method":"notifications/initialized"}`)
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeInvalidRequest || string(r.ID) != "77" {
		t.Fatalf("id-bearing notification: error = %+v id %s", r.Error, r.ID)
	}
	c.sendRaw(t, `{"jsonrpc":"2.0","id":78,"method":"notifications/cancelled","params":{"requestId":78}}`)
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeInvalidRequest {
		t.Fatalf("id-bearing cancelled: error = %+v", r.Error)
	}
	c.sendRaw(t, `{"jsonrpc":"2.0","id":{},"method":"notifications/initialized"}`)
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeInvalidRequest || string(r.ID) != "null" {
		t.Fatalf("invalid-id notification: error = %+v id %s", r.Error, r.ID)
	}

	// On a fresh client, an id-bearing initialized still unlocks nothing.
	c2, _, _ := newClient(t, &fakeProxy{})
	c2.sendRaw(t, `{"jsonrpc":"2.0","id":1,"method":"notifications/initialized"}`)
	if r := c2.recv(t); r.Error == nil || r.Error.Code != codeInvalidRequest {
		t.Fatalf("fresh client: error = %+v", r.Error)
	}
	if r := c2.callTool(t, 2, "click", map[string]any{}); r.Error == nil || r.Error.Code != codeNotInitialized {
		t.Fatalf("tools/call: %+v", r.Error)
	}
}

func TestNotificationsHaveNoEffect(t *testing.T) {
	fp := &fakeProxy{tools: []Tool{{Name: "click", InputSchema: json.RawMessage(`{}`)}}}
	c, _, _ := newClient(t, fp)
	c.handshake(t)

	// Request-shaped methods sent without an id never reach the proxy and
	// never get a response.
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": "tools/call",
		"params": map[string]any{"name": "click", "arguments": map[string]any{}}})
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": "tools/list"})
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": "notifications/progress", "params": map[string]any{"x": 1}})
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 9, "method": "ping"})
	if r := c.recv(t); string(r.ID) != "9" {
		t.Fatalf("id = %s", r.ID)
	}
	c.noReply(t)
	if fp.callCount() != 0 {
		t.Fatalf("notification tools/call reached the proxy: %d calls", fp.callCount())
	}
}

func TestMalformedAndInvalidIDs(t *testing.T) {
	c, _, _ := newClient(t, &fakeProxy{})
	c.handshake(t)
	for _, tc := range []struct {
		line string
		code int
	}{
		{`{"jsonrpc":"2.0","id":1,"method":`, codeParseError},
		{`garbage`, codeParseError},
		{`[{"jsonrpc":"2.0","id":3,"method":"ping"}]`, codeInvalidRequest},
		{`{"jsonrpc":"1.0","id":4,"method":"ping"}`, codeInvalidRequest},
		{`{"jsonrpc":"2.0","id":5}`, codeInvalidRequest},
		{`{"jsonrpc":"2.0","id":null,"method":"ping"}`, codeInvalidRequest},
		{`{"jsonrpc":"2.0","id":true,"method":"ping"}`, codeInvalidRequest},
		{`{"jsonrpc":"2.0","id":{},"method":"ping"}`, codeInvalidRequest},
		{`{"jsonrpc":"2.0","id":[],"method":"ping"}`, codeInvalidRequest},
		{`{"jsonrpc":"2.0","id":1.5,"method":"ping"}`, codeInvalidRequest},
		{`{"jsonrpc":"2.0","id":1e3,"method":"ping"}`, codeInvalidRequest},
	} {
		c.sendRaw(t, tc.line)
		r := c.recv(t)
		if r.Error == nil || r.Error.Code != tc.code {
			t.Fatalf("%s: error = %+v, want code %d", tc.line, r.Error, tc.code)
		}
		if string(r.ID) != "null" {
			t.Fatalf("%s: id = %s, want null", tc.line, r.ID)
		}
	}
	// The stream still works after all that.
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 99, "method": "ping"})
	if r := c.recv(t); string(r.ID) != "99" {
		t.Fatalf("id = %s", r.ID)
	}
}

func TestValidIDs(t *testing.T) {
	c, _, _ := newClient(t, &fakeProxy{})
	c.handshake(t)
	for _, id := range []string{`"abc-123"`, `""`, "42", "0", "-7", "9007199254740993"} {
		c.sendRaw(t, `{"jsonrpc":"2.0","id":`+id+`,"method":"ping"}`)
		if r := c.recv(t); string(r.ID) != id {
			t.Fatalf("id = %s, want %s", r.ID, id)
		}
	}
}

func TestUnknownMethod(t *testing.T) {
	c, _, _ := newClient(t, &fakeProxy{})
	c.handshake(t)
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "resources/list"})
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeMethodNotFound || string(r.ID) != "1" {
		t.Fatalf("error = %+v id %s", r.Error, r.ID)
	}
}

func TestToolsListAndCall(t *testing.T) {
	fp := &fakeProxy{tools: []Tool{{
		Name:        "click",
		Description: "Click at a point",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"x":{"type":"number"},"y":{"type":"number"}},"required":["x","y"]}`),
	}}}
	c, _, _ := newClient(t, fp)
	c.handshake(t)

	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 10, "method": "tools/list"})
	r := c.recv(t)
	var list listResult
	if err := json.Unmarshal(r.Result, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 1 || list.Tools[0].Name != "click" {
		t.Fatalf("tools = %+v", list.Tools)
	}
	var schema map[string]any
	if err := json.Unmarshal(list.Tools[0].InputSchema, &schema); err != nil || schema["type"] != "object" {
		t.Fatalf("inputSchema = %s", list.Tools[0].InputSchema)
	}

	args := `{"x":0.5,"y":-12,"extra":{"nested":[1,2,3]}}`
	c.sendRaw(t, `{"jsonrpc":"2.0","id":"call-a","method":"tools/call","params":{"name":"click","arguments":`+args+`}}`)
	r = c.recv(t)
	if string(r.ID) != `"call-a"` {
		t.Fatalf("id = %s", r.ID)
	}
	var res CallResult
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatal(err)
	}
	if res.IsError || len(res.Content) != 1 || res.Content[0].Text != "ok" {
		t.Fatalf("result = %+v", res)
	}
	if got := fp.calls[0]; got.Name != "click" || string(got.Arguments) != args || got.Session != "" {
		t.Fatalf("proxy got %+v", got)
	}
}

func TestArgumentsValidation(t *testing.T) {
	fp := &fakeProxy{}
	c, _, _ := newClient(t, fp)
	c.handshake(t)

	for _, args := range []string{`[1,2]`, `42`, `"x"`, `null`, `true`} {
		c.sendRaw(t, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"click","arguments":`+args+`}}`)
		if r := c.recv(t); r.Error == nil || r.Error.Code != codeInvalidParams {
			t.Fatalf("arguments %s: error = %+v", args, r.Error)
		}
	}
	if fp.callCount() != 0 {
		t.Fatalf("proxy ran on invalid arguments: %d calls", fp.callCount())
	}

	// Absent arguments are fine and reach the proxy as nil.
	r := c.callTool(t, 2, "click", nil)
	if r.Error != nil {
		t.Fatalf("absent arguments: %+v", r.Error)
	}
	fp.waitCalls(t, 1)
	if fp.calls[0].Arguments != nil {
		t.Fatalf("arguments = %s, want nil", fp.calls[0].Arguments)
	}
}

func TestBadCallParams(t *testing.T) {
	fp := &fakeProxy{}
	c, _, _ := newClient(t, fp)
	c.handshake(t)
	c.sendRaw(t, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"arguments":{}}}`)
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeInvalidParams {
		t.Fatalf("missing name error = %+v", r.Error)
	}
	c.sendRaw(t, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":42}`)
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeInvalidParams {
		t.Fatalf("bad params error = %+v", r.Error)
	}
	if fp.callCount() != 0 {
		t.Fatal("proxy must not run on invalid params")
	}
}

func TestImageContentPassthrough(t *testing.T) {
	fp := &fakeProxy{callFn: func(context.Context, CallParams) (CallResult, error) {
		return CallResult{Content: []Content{
			{Type: "text", Text: "captured output HDMI-1"},
			{Type: "image", Data: "aGk=", MimeType: "image/jpeg"},
		}}, nil
	}}
	c, _, _ := newClient(t, fp)
	c.handshake(t)
	r := c.callTool(t, 1, "screenshot", map[string]any{})
	var res CallResult
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatal(err)
	}
	img := res.Content[1]
	if img.Type != "image" || img.Data != "aGk=" || img.MimeType != "image/jpeg" || img.Text != "" {
		t.Fatalf("image block = %+v", img)
	}
}

func TestNilResultsNormalizeToEmptyArrays(t *testing.T) {
	fp := &fakeProxy{callFn: func(context.Context, CallParams) (CallResult, error) {
		return CallResult{}, nil
	}}
	c, _, _ := newClient(t, fp)
	c.handshake(t)

	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	if r := c.recv(t); string(r.Result) != `{"tools":[]}` {
		t.Fatalf("empty list result = %s", r.Result)
	}
	r := c.callTool(t, 2, "x", map[string]any{})
	var res CallResult
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatal(err)
	}
	if res.Content == nil || len(res.Content) != 0 {
		t.Fatalf("content = %#v, want non-nil empty", res.Content)
	}
}

func TestCallErrorBecomesToolResult(t *testing.T) {
	fp := &fakeProxy{callFn: func(context.Context, CallParams) (CallResult, error) {
		return CallResult{}, errors.New("fazai is not running")
	}}
	c, _, _ := newClient(t, fp)
	c.handshake(t)
	r := c.callTool(t, 1, "click", map[string]any{})
	if r.Error != nil {
		t.Fatalf("protocol error = %+v", r.Error)
	}
	var res CallResult
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatal(err)
	}
	if !res.IsError || len(res.Content) != 1 || res.Content[0].Type != "text" ||
		!strings.Contains(res.Content[0].Text, "fazai is not running") {
		t.Fatalf("result = %+v", res)
	}
}

func TestListErrorIsProtocolError(t *testing.T) {
	fp := &fakeProxy{listErr: errors.New("daemon gone")}
	c, _, _ := newClient(t, fp)
	c.handshake(t)
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeInternalError || !strings.Contains(r.Error.Message, "daemon gone") {
		t.Fatalf("error = %+v", r.Error)
	}
}

func TestModelSessionFieldIgnored(t *testing.T) {
	fp := &fakeProxy{}
	c, _, _ := newClient(t, fp)
	c.handshake(t)
	c.sendRaw(t, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"click","arguments":{},"session":"forged"}}`)
	c.recv(t)
	if fp.calls[0].Session != "" {
		t.Fatalf("model-supplied session leaked: %q", fp.calls[0].Session)
	}
}

func TestOversizeMessage(t *testing.T) {
	c, _, _ := newClient(t, &fakeProxy{})
	// Oversize beyond a full fragment so the read loop must drain past the
	// limit before finding the terminating newline.
	big := `{"jsonrpc":"2.0","id":1,"method":"ping","pad":"` + strings.Repeat("x", MaxMessageBytes+(128<<10)) + `"}`
	c.sendRaw(t, big)
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeInvalidRequest || string(r.ID) != "null" {
		t.Fatalf("oversize error = %+v id %s", r.Error, r.ID)
	}
	// Stream resynchronizes: the next request still works.
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "ping"})
	if r := c.recv(t); string(r.ID) != "2" {
		t.Fatalf("id = %s", r.ID)
	}
}

func TestOversizePartialLineAtEOF(t *testing.T) {
	srvIn, cliOut := io.Pipe()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- Serve(context.Background(), srvIn, &out, &fakeProxy{}) }()
	if _, err := cliOut.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"ping","pad":"` + strings.Repeat("x", MaxMessageBytes))); err != nil {
		t.Fatal(err)
	}
	_ = cliOut.Close() // EOF mid-line: never parsed, still answered
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve hung on oversize partial line at EOF")
	}
	var resp rpcResp
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		t.Fatalf("output = %q", out.String())
	}
	if resp.Error == nil || resp.Error.Code != codeInvalidRequest {
		t.Fatalf("response = %+v, want -32600", resp)
	}
}

func TestConcurrentCorrelation(t *testing.T) {
	fp := &fakeProxy{callFn: func(ctx context.Context, p CallParams) (CallResult, error) {
		var v struct {
			N int `json:"n"`
		}
		_ = json.Unmarshal(p.Arguments, &v)
		time.Sleep(time.Duration(20-v.N*2) * time.Millisecond) // finish out of order
		return CallResult{Content: []Content{{Type: "text", Text: p.Name + string(p.Arguments)}}}, nil
	}}
	c, _, _ := newClient(t, fp)
	c.handshake(t)
	const n = 8
	for i := 0; i < n; i++ {
		id := strconv.Itoa(i)
		c.sendRaw(t, `{"jsonrpc":"2.0","id":`+id+`,"method":"tools/call","params":{"name":"t","arguments":{"n":`+id+`}}}`)
	}
	seen := map[string]string{}
	for i := 0; i < n; i++ {
		r := c.recv(t)
		var res CallResult
		if err := json.Unmarshal(r.Result, &res); err != nil {
			t.Fatal(err)
		}
		seen[strings.Trim(string(r.ID), `"`)] = res.Content[0].Text
	}
	for i := 0; i < n; i++ {
		id := strconv.Itoa(i)
		if want := `t{"n":` + id + `}`; seen[id] != want {
			t.Fatalf("id %d got %q, want %q", i, seen[id], want)
		}
	}
}

func TestCancelledNotification(t *testing.T) {
	release := make(chan struct{})
	fp := &fakeProxy{callFn: func(ctx context.Context, p CallParams) (CallResult, error) {
		select {
		case <-ctx.Done():
			return CallResult{}, ctx.Err()
		case <-release:
			return CallResult{Content: []Content{{Type: "text", Text: "late"}}}, nil
		}
	}}
	c, _, _ := newClient(t, fp)
	defer close(release)
	c.handshake(t)
	c.sendRaw(t, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"wait","arguments":{}}}`)
	fp.waitCalls(t, 1)
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled",
		"params": map[string]any{"requestId": 9}})
	r := c.recv(t)
	var res CallResult
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(res.Content[0].Text, "context canceled") {
		t.Fatalf("result = %+v, want isError context canceled", res)
	}
}

func TestDuplicateRequestIDRejected(t *testing.T) {
	release := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	fp := &fakeProxy{callFn: func(ctx context.Context, p CallParams) (CallResult, error) {
		select {
		case <-ctx.Done():
			return CallResult{}, ctx.Err()
		case <-release:
			return CallResult{Content: []Content{{Type: "text", Text: "first"}}}, nil
		}
	}}
	c, _, _ := newClient(t, fp)
	c.handshake(t)
	c.sendRaw(t, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"wait","arguments":{}}}`)
	fp.waitCalls(t, 1)
	// Same id while the first is still in flight: rejected, no hijack.
	c.sendRaw(t, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"wait","arguments":{}}}`)
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeInvalidRequest || string(r.ID) != "5" {
		t.Fatalf("duplicate id: error = %+v id %s", r.Error, r.ID)
	}
	if fp.callCount() != 1 {
		t.Fatalf("duplicate spawned a second call: %d", fp.callCount())
	}
	release <- struct{}{}
	r := c.recv(t)
	var res CallResult
	if err := json.Unmarshal(r.Result, &res); err != nil || res.Content[0].Text != "first" {
		t.Fatalf("first call result = %s %v", r.Result, err)
	}
	// The id is free again after the first completes; a closed release lets
	// any later call return at once.
	close(release)
	released = true
	c.sendRaw(t, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"wait","arguments":{}}}`)
	r = c.recv(t)
	res = CallResult{}
	if err := json.Unmarshal(r.Result, &res); err != nil || res.Content[0].Text != "first" {
		t.Fatalf("reused id result = %s %v", r.Result, err)
	}
}

func TestCancelledByAlternateIDForms(t *testing.T) {
	release := make(chan struct{})
	fp := &fakeProxy{callFn: func(ctx context.Context, p CallParams) (CallResult, error) {
		select {
		case <-ctx.Done():
			return CallResult{}, ctx.Err()
		case <-release:
			return CallResult{Content: []Content{{Type: "text", Text: "late"}}}, nil
		}
	}}
	c, _, _ := newClient(t, fp)
	defer close(release)
	c.handshake(t)

	// String id canceled through a different JSON escape of the same string.
	c.sendRaw(t, `{"jsonrpc":"2.0","id":"x","method":"tools/call","params":{"name":"wait","arguments":{}}}`)
	fp.waitCalls(t, 1)
	c.sendRaw(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"\u0078"}}`)
	r := c.recv(t)
	var res CallResult
	if err := json.Unmarshal(r.Result, &res); err != nil || !res.IsError {
		t.Fatalf("escaped cancel: %s %v", r.Result, err)
	}

	// Integer id canceled through -0, the canonical same value.
	c.sendRaw(t, `{"jsonrpc":"2.0","id":0,"method":"tools/call","params":{"name":"wait","arguments":{}}}`)
	fp.waitCalls(t, 2)
	c.sendRaw(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":-0}}`)
	r = c.recv(t)
	res = CallResult{}
	if err := json.Unmarshal(r.Result, &res); err != nil || !res.IsError {
		t.Fatalf("-0 cancel: %s %v", r.Result, err)
	}
}

func TestBlockedCallEndsOnEOF(t *testing.T) {
	fp := &fakeProxy{callFn: func(ctx context.Context, p CallParams) (CallResult, error) {
		<-ctx.Done() // blocked like an approval wait
		return CallResult{}, ctx.Err()
	}}
	c, _, done := newClient(t, fp)
	c.handshake(t)
	c.sendRaw(t, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"wait","arguments":{}}}`)
	fp.waitCalls(t, 1)
	_ = c.w.Close() // client EOF while a call is still in flight
	// The canceled call's reply still drains to the still-open read side: a
	// CallTool failure is an isError tool result, not a protocol error.
	if r := c.recv(t); string(r.ID) != "9" || r.Error != nil || !strings.Contains(string(r.Result), `"isError":true`) {
		t.Fatalf("reply = %s %s %+v, want id 9 isError result", r.ID, r.Result, r.Error)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve = %v, want nil after a clean drained EOF", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve hung with a blocked call after EOF")
	}
}

func TestBlockedCallEndsOnCancel(t *testing.T) {
	fp := &fakeProxy{callFn: func(ctx context.Context, p CallParams) (CallResult, error) {
		<-ctx.Done()
		return CallResult{}, ctx.Err()
	}}
	c, cancel, done := newClient(t, fp)
	c.handshake(t)
	c.sendRaw(t, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"wait","arguments":{}}}`)
	fp.waitCalls(t, 1)
	_ = c.r.Close() // responses can no longer be written
	cancel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "write") {
			t.Fatalf("Serve = %v, want a write error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve hung with a blocked call after cancel")
	}
}

func TestBlockedWriterWokenOnEOF(t *testing.T) {
	srvIn, cliOut := io.Pipe()
	cliIn, srvOut := io.Pipe() // nobody ever reads cliIn
	done := make(chan error, 1)
	go func() { done <- Serve(context.Background(), srvIn, srvOut, &fakeProxy{}) }()
	if _, err := cliOut.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	// The ping reply blocks on the unread pipe. EOF must wake it and surface
	// the write failure instead of returning nil.
	_ = cliOut.Close()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "write") {
			t.Fatalf("Serve = %v, want a write error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve hung on a blocked writer after EOF")
	}
	_ = cliIn.Close()
}

// A malformed line produces an error reply from the read loop; a blocked writer
// must not wedge the loop — EOF still ends Serve inside the drain window and
// reports the write failure.
func TestBlockedErrorReplyEOF(t *testing.T) {
	srvIn, cliOut := io.Pipe()
	cliIn, srvOut := io.Pipe() // nobody ever reads cliIn
	done := make(chan error, 1)
	go func() { done <- Serve(context.Background(), srvIn, srvOut, &fakeProxy{}) }()
	if _, err := cliOut.Write([]byte("not json\n")); err != nil {
		t.Fatal(err)
	}
	_ = cliOut.Close()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "write") {
			t.Fatalf("Serve = %v, want a write error", err)
		}
	case <-time.After(2 * writeDrain):
		t.Fatal("Serve hung on a blocked error reply after EOF")
	}
	_ = cliIn.Close()
}

// Same as EOF, but the external ctx must close a closable out promptly — no
// drain window needed once writes can no longer matter.
func TestBlockedErrorReplyCancel(t *testing.T) {
	srvIn, cliOut := io.Pipe()
	cliIn, srvOut := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, srvIn, srvOut, &fakeProxy{}) }()
	if _, err := cliOut.Write([]byte("not json\n")); err != nil {
		t.Fatal(err)
	}
	// Give the read loop a moment to dispatch the line before canceling; the
	// write returning only proves the bytes were read, not yet parsed.
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "write") {
			t.Fatalf("Serve = %v, want a write error", err)
		}
	case <-time.After(2 * writeDrain):
		t.Fatal("Serve hung on a blocked error reply after cancel")
	}
	_ = cliIn.Close()
	_ = cliOut.Close()
}

// A client that half-closes stdin after its last request must still get the
// replies: the writer drains within its window even after EOF.
func TestHalfClosedStdinStillReplies(t *testing.T) {
	c, _, done := newClient(t, &fakeProxy{})
	c.handshake(t)
	c.sendRaw(t, `{"jsonrpc":"2.0","id":9,"method":"ping"}`)
	c.sendRaw(t, `not json`)
	_ = c.w.Close() // EOF on the request side; replies must still arrive
	got := map[string]rpcResp{}
	for i := 0; i < 2; i++ {
		r := c.recv(t)
		got[string(r.ID)] = r
	}
	if r := got["9"]; r.Result == nil || string(r.Result) != "{}" {
		t.Fatalf("ping reply = %+v, want result {}", r)
	}
	if r := got["null"]; r.Error == nil || r.Error.Code != -32700 {
		t.Fatalf("parse-error reply = %+v, want -32700", r)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve hung after half-closed stdin")
	}
}

// A peer that stalls the read side while flooding requests cannot grow memory
// without bound: pending and the reply queue share a cap, a full queue fails
// the session, and excess requests are rejected before reaching the proxy.
func TestFloodBeyondCapFailsFast(t *testing.T) {
	srvIn, cliOut := io.Pipe()
	cliIn, srvOut := io.Pipe() // nobody ever reads cliIn
	fp := &fakeProxy{callFn: func(ctx context.Context, p CallParams) (CallResult, error) {
		<-ctx.Done()
		return CallResult{}, ctx.Err()
	}}
	done := make(chan error, 1)
	go func() { done <- Serve(context.Background(), srvIn, srvOut, fp) }()
	if _, err := cliOut.Write([]byte(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"` + ProtocolVersion + `"}}` + "\n")); err != nil {
		t.Fatal(err)
	}
	// Let the initialize handler finish; its reply just queues while the
	// writer blocks on the first Encode against the dead pipe.
	time.Sleep(100 * time.Millisecond)
	if _, err := cliOut.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2*maxPending+8; i++ {
		line := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"wait","arguments":{}}}`, i) + "\n"
		if _, err := cliOut.Write([]byte(line)); err != nil {
			break // input torn down once the session cancels
		}
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "queue full") {
			t.Fatalf("Serve = %v, want a reply-queue-full error", err)
		}
	case <-time.After(2*writeDrain + time.Second):
		t.Fatal("Serve did not bound a flooded, stalled session")
	}
	if n := fp.callCount(); n != maxPending {
		t.Fatalf("proxy saw %d calls, want %d (excess rejected before reaching the proxy)", n, maxPending)
	}
	_ = cliIn.Close()
	_ = cliOut.Close()
}

func TestWriteFailureStopsServe(t *testing.T) {
	c, _, done := newClient(t, &fakeProxy{})
	c.handshake(t)
	_ = c.r.Close() // the response pipe is gone
	c.closed = true
	// The next reply fails to write and must cancel Serve.
	c.sendRaw(t, `{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "write") {
			t.Fatalf("Serve = %v, want a write error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve ignored a write failure")
	}
}

func TestEOFCleanup(t *testing.T) {
	srvIn, cliOut := io.Pipe()
	_, srvOut := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- Serve(context.Background(), srvIn, srvOut, &fakeProxy{}) }()
	_ = cliOut.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return on EOF")
	}
}

func TestContextCancelCloses(t *testing.T) {
	srvIn, cliOut := io.Pipe()
	_, srvOut := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, srvIn, srvOut, &fakeProxy{}) }()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return on cancel")
	}
	_ = cliOut.Close()
}
