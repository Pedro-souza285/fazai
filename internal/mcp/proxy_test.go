package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
)

type fakeCall struct {
	method string
	params json.RawMessage
}

type fakeCaller struct {
	mu     sync.Mutex
	calls  []fakeCall
	result json.RawMessage
	err    error
}

func (f *fakeCaller) Call(_ context.Context, method string, params, out any) error {
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = b
	}
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{method: method, params: raw})
	f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if out != nil && len(f.result) > 0 {
		return json.Unmarshal(f.result, out)
	}
	return nil
}

func TestIPCProxyListTools(t *testing.T) {
	fc := &fakeCaller{result: json.RawMessage(`{"tools":[{"name":"screenshot","description":"Take a screenshot","inputSchema":{"type":"object"}}]}`)}
	p := NewIPCProxy(fc, "cap-1")
	tools, err := p.ListTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(tools) != 1 || tools[0].Name != "screenshot" {
		t.Fatalf("tools = %+v", tools)
	}
	got := fc.calls[0]
	if got.method != "tools.list" || len(got.params) != 0 {
		t.Fatalf("call = %+v", got)
	}
}

func TestIPCProxyListToolsEmptyIsArray(t *testing.T) {
	fc := &fakeCaller{result: json.RawMessage(`{}`)}
	tools, err := NewIPCProxy(fc, "").ListTools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if tools == nil || len(tools) != 0 {
		t.Fatalf("tools = %#v, want non-nil empty slice", tools)
	}
	b, _ := json.Marshal(listResult{Tools: tools})
	if string(b) != `{"tools":[]}` {
		t.Fatalf("marshal = %s, want tools:[] not null", b)
	}
}

func TestIPCProxyCallToolInjectsSession(t *testing.T) {
	fc := &fakeCaller{result: json.RawMessage(`{"content":[{"type":"text","text":"done"}],"isError":false}`)}
	p := NewIPCProxy(fc, "cap-1")
	res, err := p.CallTool(context.Background(), CallParams{
		Name:      "click",
		Arguments: json.RawMessage(`{"x":1,"y":2}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || res.Content[0].Text != "done" {
		t.Fatalf("result = %+v", res)
	}
	got := fc.calls[0]
	if got.method != "tools.call" {
		t.Fatalf("method = %q", got.method)
	}
	var params map[string]json.RawMessage
	if err := json.Unmarshal(got.params, &params); err != nil {
		t.Fatal(err)
	}
	if string(params["name"]) != `"click"` {
		t.Fatalf("name = %s", params["name"])
	}
	if string(params["arguments"]) != `{"x":1,"y":2}` {
		t.Fatalf("arguments = %s", params["arguments"])
	}
	if string(params["session"]) != `"cap-1"` {
		t.Fatalf("session = %s, want injected capability", params["session"])
	}
}

func TestIPCProxyCallToolNoSessionOmitsField(t *testing.T) {
	fc := &fakeCaller{result: json.RawMessage(`{"content":[]}`)}
	_, err := NewIPCProxy(fc, "").CallTool(context.Background(), CallParams{Name: "x"})
	if err != nil {
		t.Fatal(err)
	}
	var params map[string]json.RawMessage
	if err := json.Unmarshal(fc.calls[0].params, &params); err != nil {
		t.Fatal(err)
	}
	if _, ok := params["session"]; ok {
		t.Fatal("empty session must not appear on the wire")
	}
	if _, ok := params["arguments"]; ok {
		t.Fatal("empty arguments must not appear on the wire")
	}
}

func TestIPCProxyErrorsPropagate(t *testing.T) {
	fc := &fakeCaller{err: errors.New("ipc: connection closed")}
	p := NewIPCProxy(fc, "s")
	if _, err := p.ListTools(context.Background()); err == nil || err.Error() != "ipc: connection closed" {
		t.Fatalf("ListTools err = %v", err)
	}
	if _, err := p.CallTool(context.Background(), CallParams{Name: "x"}); err == nil {
		t.Fatal("CallTool err = nil")
	}
}

func TestSessionNeverFromModel(t *testing.T) {
	// Even if a CallParams arrives with a session set, the configured
	// capability wins; the env is the only source.
	fc := &fakeCaller{result: json.RawMessage(`{"content":[]}`)}
	p := NewIPCProxy(fc, "real-cap")
	if _, err := p.CallTool(context.Background(), CallParams{Name: "x", Session: "forged"}); err != nil {
		t.Fatal(err)
	}
	var params map[string]json.RawMessage
	if err := json.Unmarshal(fc.calls[0].params, &params); err != nil {
		t.Fatal(err)
	}
	if string(params["session"]) != `"real-cap"` {
		t.Fatalf("session = %s", params["session"])
	}
}
