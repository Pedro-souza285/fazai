package tools

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nathabonfim59/fazai/internal/browser"
)

func TestRegistryAlwaysListsBrowserTools(t *testing.T) {
	disconnected := browser.New()
	t.Cleanup(func() { _ = disconnected.Close() })

	for _, tc := range []struct {
		name    string
		browser *browser.Bridge
	}{
		{"nil bridge", nil},
		{"disconnected bridge", disconnected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg, err := New(Dependencies{Browser: tc.browser})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			list := reg.List()
			if got, want := len(list), len(toolDefs())+len(wantBrowserToolNames); got != want {
				t.Fatalf("List returned %d tools, want %d", got, want)
			}
			offset := len(list) - len(wantBrowserToolNames)
			for i, name := range wantBrowserToolNames {
				tool := list[offset+i]
				if tool.Name != name {
					t.Fatalf("tool %d = %q, want %q", offset+i, tool.Name, name)
				}
				if tool.Description == "" {
					t.Errorf("browser tool %s has no description", name)
				}
				var schema map[string]any
				if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
					t.Errorf("browser tool %s: invalid schema: %v", name, err)
				}
			}
		})
	}
}

func TestRegistryBrowserToolsDisconnected(t *testing.T) {
	disconnected := browser.New()
	t.Cleanup(func() { _ = disconnected.Close() })

	calls := []struct {
		name string
		raw  string
	}{
		{"browser_tabs", `{}`},
		{"browser_activate", `{"tab_id":3}`},
		{"browser_open", `{"url":"https://example.com/a"}`},
		{"browser_close", `{"tab_id":4}`},
		{"browser_navigate", `{"tab_id":5,"url":"http://example.com/b"}`},
		{"browser_snapshot", `{}`},
		{"browser_click", `{"snapshot_id":"snap-1","ref":"@e1"}`},
		{"browser_fill", `{"snapshot_id":"snap-1","ref":"@e2","text":"hello"}`},
		{"browser_select", `{"snapshot_id":"snap-1","ref":"@e3","value":"CA"}`},
		{"browser_press", `{"snapshot_id":"snap-1","ref":"@e4","key":"Enter"}`},
		{"browser_scroll", `{"snapshot_id":"snap-1","ref":"@e5","direction":"down","pixels":400}`},
		{"browser_text", `{}`},
		{"browser_screenshot", `{}`},
		{"browser_wait", `{"tab_id":9,"selector":"#done"}`},
	}

	for _, tc := range []struct {
		name    string
		browser *browser.Bridge
	}{
		{"nil bridge", nil},
		{"disconnected bridge", disconnected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg, err := New(Dependencies{Browser: tc.browser})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			for _, call := range calls {
				if _, err := reg.Prepare(context.Background(), call.name, json.RawMessage(call.raw)); err == nil || err.Error() != browserDisconnectedMessage {
					t.Errorf("%s Prepare error = %v, want exact %q", call.name, err, browserDisconnectedMessage)
				}
			}
		})
	}
}

func TestRegistryUsesInjectedBrowserBridge(t *testing.T) {
	f := startFakeBrowser(t, func(method string, args json.RawMessage) (json.RawMessage, error) {
		return json.Marshal(map[string]any{"text": method + " ok"})
	})

	reg, err := New(Dependencies{Browser: f.bridge})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	p, err := reg.Prepare(context.Background(), "browser_tabs", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := browserResultText(t, res); got != "tabs ok" {
		t.Fatalf("result text = %q, want %q", got, "tabs ok")
	}
	fcalls := f.callsSnapshot()
	if len(fcalls) != 1 || fcalls[0].Method != "tabs" {
		t.Fatalf("bridge calls = %+v, want one tabs call", fcalls)
	}

	// A registry constructed without the bridge must not accidentally share the connected one.
	other, err := New(Dependencies{})
	if err != nil {
		t.Fatalf("New without bridge: %v", err)
	}
	if _, err := other.Prepare(context.Background(), "browser_tabs", json.RawMessage(`{}`)); err == nil || err.Error() != browserDisconnectedMessage {
		t.Fatalf("nil-bridge Prepare error = %v, want exact %q", err, browserDisconnectedMessage)
	}
}
