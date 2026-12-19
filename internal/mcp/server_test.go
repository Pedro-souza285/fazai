package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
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

// client is the test side of the stdio pipe.
type client struct {
	w  *io.PipeWriter
	ch chan rpcResp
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
	go func() { done <- Serve(ctx, srvIn, srvOut, proxy) }()
	c := &client{w: cliOut}
	raw := make(chan rawResp, 64)
	c.ch = make(chan rpcResp, 64)
	go func() {
		r := bufio.NewReader(cliIn)
		for {
			line, err := r.ReadBytes('\n')
			if len(bytes.TrimSpace(line)) > 0 {
				raw <- rawResp{line: bytes.TrimSpace(line)}
			}
			if err != nil {
				raw <- rawResp{err: err}
				return
			}
		}
	}()
	go func() {
		for r := range raw {
			if r.err != nil {
				c.ch <- rpcResp{ID: json.RawMessage(`"__closed__"`)}
				return
			}
			var resp rpcResp
			if err := json.Unmarshal(r.line, &resp); err != nil {
				c.ch <- rpcResp{ID: json.RawMessage(`"__bad__"`)}
				return
			}
			c.ch <- resp
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = cliOut.Close()
		_ = cliIn.Close()
		select {
		case <-done:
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
	case r := <-c.ch:
		if bytes.Equal(r.ID, []byte(`"__closed__"`)) || bytes.Equal(r.ID, []byte(`"__bad__"`)) {
			t.Fatalf("client stream ended or got invalid JSON: %s", r.ID)
		}
		if r.JSONRPC != jsonrpcVersion {
			t.Fatalf("jsonrpc = %q, want %q", r.JSONRPC, jsonrpcVersion)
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
			"protocolVersion": "2025-11-25",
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
	if init.ProtocolVersion != "2025-11-25" {
		t.Fatalf("protocolVersion = %q, want client version echoed", init.ProtocolVersion)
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

func TestInitializeDefaultVersion(t *testing.T) {
	c, _, _ := newClient(t, &fakeProxy{})
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	r := c.recv(t)
	var res struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatal(err)
	}
	if res.ProtocolVersion != ProtocolVersion {
		t.Fatalf("protocolVersion = %q, want %q", res.ProtocolVersion, ProtocolVersion)
	}
}

func TestToolsListAndCall(t *testing.T) {
	fp := &fakeProxy{tools: []Tool{{
		Name:        "click",
		Description: "Click at a point",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"x":{"type":"number"},"y":{"type":"number"}},"required":["x","y"]}`),
	}}}
	c, _, _ := newClient(t, fp)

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

func TestImageContentPassthrough(t *testing.T) {
	fp := &fakeProxy{callFn: func(context.Context, CallParams) (CallResult, error) {
		return CallResult{Content: []Content{
			{Type: "text", Text: "captured output HDMI-1"},
			{Type: "image", Data: "aGk=", MimeType: "image/jpeg"},
		}}, nil
	}}
	c, _, _ := newClient(t, fp)
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "screenshot", "arguments": map[string]any{}}})
	r := c.recv(t)
	var res CallResult
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatal(err)
	}
	img := res.Content[1]
	if img.Type != "image" || img.Data != "aGk=" || img.MimeType != "image/jpeg" || img.Text != "" {
		t.Fatalf("image block = %+v", img)
	}
}

func TestCallErrorBecomesToolResult(t *testing.T) {
	fp := &fakeProxy{callFn: func(context.Context, CallParams) (CallResult, error) {
		return CallResult{}, errors.New("fazai is not running")
	}}
	c, _, _ := newClient(t, fp)
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "click", "arguments": map[string]any{}}})
	r := c.recv(t)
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
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	r := c.recv(t)
	if r.Error == nil || r.Error.Code != codeInternalError || !strings.Contains(r.Error.Message, "daemon gone") {
		t.Fatalf("error = %+v", r.Error)
	}
}

func TestUnknownMethodAndMalformed(t *testing.T) {
	c, _, _ := newClient(t, &fakeProxy{})

	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "resources/list"})
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeMethodNotFound {
		t.Fatalf("resources/list error = %+v", r.Error)
	}

	c.sendRaw(t, `{"jsonrpc":"2.0","id":2,"method":`)
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeParseError || string(r.ID) != "null" {
		t.Fatalf("malformed error = %+v id %s", r.Error, r.ID)
	}

	c.sendRaw(t, `[{"jsonrpc":"2.0","id":3,"method":"ping"}]`)
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeInvalidRequest {
		t.Fatalf("batch error = %+v", r.Error)
	}

	c.sendRaw(t, `{"jsonrpc":"1.0","id":4,"method":"ping"}`)
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeInvalidRequest || string(r.ID) != "4" {
		t.Fatalf("bad version error = %+v id %s", r.Error, r.ID)
	}

	// Unknown notification: silence, server keeps working.
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled"})
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 5, "method": "ping"})
	if r := c.recv(t); string(r.ID) != "5" {
		t.Fatalf("id = %s", r.ID)
	}
	c.noReply(t)
}

func TestBadCallParams(t *testing.T) {
	fp := &fakeProxy{}
	c, _, _ := newClient(t, fp)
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

func TestStringAndNumberIDs(t *testing.T) {
	c, _, _ := newClient(t, &fakeProxy{})
	for _, id := range []string{`"abc-123"`, "42", "0", `""`} {
		c.sendRaw(t, `{"jsonrpc":"2.0","id":`+id+`,"method":"ping"}`)
		if r := c.recv(t); string(r.ID) != id {
			t.Fatalf("id = %s, want %s", r.ID, id)
		}
	}
}

func TestNotificationToolCallExecutesSilently(t *testing.T) {
	fp := &fakeProxy{}
	c, _, _ := newClient(t, fp)
	c.send(t, map[string]any{"jsonrpc": "2.0", "method": "tools/call",
		"params": map[string]any{"name": "click", "arguments": map[string]any{"x": 1}}})
	deadline := time.Now().Add(2 * time.Second)
	for fp.callCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if fp.callCount() != 1 {
		t.Fatal("notification tools/call did not reach the proxy")
	}
	c.noReply(t)
}

func TestModelSessionFieldIgnored(t *testing.T) {
	fp := &fakeProxy{}
	c, _, _ := newClient(t, fp)
	c.sendRaw(t, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"click","arguments":{},"session":"forged"}}`)
	c.recv(t)
	if fp.calls[0].Session != "" {
		t.Fatalf("model-supplied session leaked: %q", fp.calls[0].Session)
	}
}

func TestOversizeMessage(t *testing.T) {
	c, _, _ := newClient(t, &fakeProxy{})
	big := `{"jsonrpc":"2.0","id":1,"method":"ping","pad":"` + strings.Repeat("x", MaxMessageBytes) + `"}`
	c.sendRaw(t, big)
	if r := c.recv(t); r.Error == nil || r.Error.Code != codeInvalidRequest {
		t.Fatalf("oversize error = %+v", r.Error)
	}
	// Stream resynchronizes: the next request still works.
	c.send(t, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "ping"})
	if r := c.recv(t); string(r.ID) != "2" {
		t.Fatalf("id = %s", r.ID)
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
	const n = 8
	for i := 0; i < n; i++ {
		c.sendRaw(t, `{"jsonrpc":"2.0","id":`+itoa(i)+`,"method":"tools/call","params":{"name":"t","arguments":{"n":`+itoa(i)+`}}}`)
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
		want := `t{"n":` + itoa(i) + `}`
		if seen[itoa(i)] != want {
			t.Fatalf("id %d got %q, want %q", i, seen[itoa(i)], want)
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
	c.sendRaw(t, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"wait","arguments":{}}}`)
	deadline := time.Now().Add(2 * time.Second)
	for fp.callCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if fp.callCount() != 1 {
		t.Fatal("call never reached the proxy")
	}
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

func itoa(i int) string {
	return string(rune('0' + i))
}
