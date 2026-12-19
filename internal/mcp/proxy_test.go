package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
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
	fn     func(ctx context.Context, method string, params json.RawMessage) error
}

func (f *fakeCaller) Call(ctx context.Context, method string, params, out any) error {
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
	if f.fn != nil {
		return f.fn(ctx, method, raw)
	}
	if f.err != nil {
		return f.err
	}
	if out != nil && len(f.result) > 0 {
		return json.Unmarshal(f.result, out)
	}
	return nil
}

func (f *fakeCaller) methodCalls(method string) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeCall
	for _, c := range f.calls {
		if c.method == method {
			out = append(out, c)
		}
	}
	return out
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
	if _, err := p.CallTool(context.Background(), CallParams{Name: "x", Session: "forged", RequestID: "forged-id"}); err != nil {
		t.Fatal(err)
	}
	var params map[string]json.RawMessage
	if err := json.Unmarshal(fc.calls[0].params, &params); err != nil {
		t.Fatal(err)
	}
	if string(params["session"]) != `"real-cap"` {
		t.Fatalf("session = %s", params["session"])
	}
	id := strings.Trim(string(params["requestId"]), `"`)
	if id == "" || id == "forged-id" {
		t.Fatalf("requestId = %q, want a fresh generated id", id)
	}
}

func TestRequestIDUniquePerCall(t *testing.T) {
	fc := &fakeCaller{result: json.RawMessage(`{"content":[]}`)}
	p := NewIPCProxy(fc, "s")
	ids := map[string]bool{}
	for i := 0; i < 64; i++ {
		if _, err := p.CallTool(context.Background(), CallParams{Name: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range fc.methodCalls("tools.call") {
		var params map[string]json.RawMessage
		if err := json.Unmarshal(c.params, &params); err != nil {
			t.Fatal(err)
		}
		id := strings.Trim(string(params["requestId"]), `"`)
		if len(id) < 16 {
			t.Fatalf("requestId %q too short/predictable", id)
		}
		if ids[id] {
			t.Fatalf("requestId %q reused", id)
		}
		ids[id] = true
	}
	if len(ids) != 64 {
		t.Fatalf("got %d unique ids in 64 calls", len(ids))
	}
}

func TestCancelSentOnContextCancel(t *testing.T) {
	fc := &fakeCaller{fn: func(ctx context.Context, method string, params json.RawMessage) error {
		if method == "tools.call" {
			<-ctx.Done() // daemon holds the call until canceled
			return ctx.Err()
		}
		return nil
	}}
	p := NewIPCProxy(fc, "cap-9")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		_, err := p.CallTool(ctx, CallParams{Name: "wait"})
		done <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for len(fc.methodCalls("tools.call")) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled preserved", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CallTool did not return after cancel")
	}
	if elapsed := time.Since(start); elapsed > 2*cancelTimeout {
		t.Fatalf("cancel path took %v, want bounded by ~%v", elapsed, cancelTimeout)
	}
	cancels := fc.methodCalls("tools.cancel")
	if len(cancels) != 1 {
		t.Fatalf("tools.cancel calls = %d, want exactly 1", len(cancels))
	}
	var call, canc map[string]json.RawMessage
	if err := json.Unmarshal(fc.methodCalls("tools.call")[0].params, &call); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(cancels[0].params, &canc); err != nil {
		t.Fatal(err)
	}
	if string(canc["requestId"]) != string(call["requestId"]) {
		t.Fatalf("cancel requestId %s != call requestId %s", canc["requestId"], call["requestId"])
	}
	if string(canc["session"]) != `"cap-9"` {
		t.Fatalf("cancel session = %s", canc["session"])
	}
	if _, ok := canc["name"]; ok {
		t.Fatal("cancel params must not carry name/arguments")
	}
}

func TestPreCanceledCallToolAdmitsNothing(t *testing.T) {
	fc := &fakeCaller{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := NewIPCProxy(fc, "s").CallTool(ctx, CallParams{Name: "x"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got := fc.calls; len(got) != 0 {
		t.Fatalf("pre-canceled ctx still sent %d calls", len(got))
	}
}

func TestNoCancelOnSuccessOrPlainError(t *testing.T) {
	fc := &fakeCaller{result: json.RawMessage(`{"content":[]}`)}
	p := NewIPCProxy(fc, "s")
	if _, err := p.CallTool(context.Background(), CallParams{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	if got := fc.methodCalls("tools.cancel"); len(got) != 0 {
		t.Fatalf("cancel sent on success: %+v", got)
	}

	fc2 := &fakeCaller{err: errors.New("daemon rejected the call")}
	if _, err := NewIPCProxy(fc2, "s").CallTool(context.Background(), CallParams{Name: "x"}); err == nil {
		t.Fatal("expected error")
	}
	if got := fc2.methodCalls("tools.cancel"); len(got) != 0 {
		t.Fatalf("cancel sent on non-ctx error: %+v", got)
	}
}
