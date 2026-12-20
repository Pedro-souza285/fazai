package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/browser"
)

var wantBrowserToolNames = []string{
	"browser_tabs",
	"browser_activate",
	"browser_open",
	"browser_close",
	"browser_navigate",
	"browser_snapshot",
	"browser_click",
	"browser_fill",
	"browser_select",
	"browser_press",
	"browser_scroll",
	"browser_text",
	"browser_screenshot",
	"browser_wait",
}

var wantBrowserMutating = map[string]bool{
	"browser_activate": true,
	"browser_open":     true,
	"browser_close":    true,
	"browser_navigate": true,
	"browser_click":    true,
	"browser_fill":     true,
	"browser_select":   true,
	"browser_press":    true,
	"browser_scroll":   true,
}

// newBrowserTestRegistry builds a registry containing exactly the browser definitions. It does
// not call New, so production registration (including browserDefs after integration) cannot make
// the helper see duplicate tools.
func newBrowserTestRegistry(t *testing.T, bridge *browser.Bridge) *Registry {
	t.Helper()
	r := &Registry{
		byName: map[string]*toolDef{},
		shots:  map[string]shot{},
	}
	for _, d := range browserDefs(bridge) {
		raw, err := buildSchema(d)
		if err != nil {
			t.Fatalf("schema %s: %v", d.name, err)
		}
		d.schemaJSON = raw
		if _, dup := r.byName[d.name]; dup {
			t.Fatalf("duplicate tool %s", d.name)
		}
		r.defs = append(r.defs, d)
		r.byName[d.name] = d
	}
	return r
}

func TestBrowserDefsSchemaAndFlags(t *testing.T) {
	defs := browserDefs(nil)
	if len(defs) != len(wantBrowserToolNames) {
		t.Fatalf("browserDefs returned %d defs, want %d", len(defs), len(wantBrowserToolNames))
	}
	for i, d := range defs {
		if d.name != wantBrowserToolNames[i] {
			t.Errorf("def[%d] = %q, want %q", i, d.name, wantBrowserToolNames[i])
		}
		wantMutates := wantBrowserMutating[d.name]
		if d.mutates != wantMutates {
			t.Errorf("%s mutates = %v, want %v", d.name, d.mutates, wantMutates)
		}
		raw, err := buildSchema(d)
		if err != nil {
			t.Fatalf("schema %s: %v", d.name, err)
		}
		var schema struct {
			Type                 string                     `json:"type"`
			AdditionalProperties *bool                      `json:"additionalProperties"`
			Properties           map[string]json.RawMessage `json:"properties"`
			Required             []string                   `json:"required"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("schema %s json: %v", d.name, err)
		}
		if schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
			t.Errorf("%s schema must be a strict object: %s", d.name, raw)
		}
		metaSeen := 0
		for _, field := range []string{"label", "consequential", "detail"} {
			if _, ok := schema.Properties[field]; ok {
				metaSeen++
				if !wantMutates {
					t.Errorf("read-only %s exposes %q", d.name, field)
				}
			}
		}
		if wantMutates && metaSeen != 3 {
			t.Errorf("mutating %s exposes %d/3 meta fields", d.name, metaSeen)
		}
		for _, req := range schema.Required {
			if _, ok := schema.Properties[req]; !ok {
				t.Errorf("%s requires unknown property %q", d.name, req)
			}
		}
	}
	r := newBrowserTestRegistry(t, nil)
	listed := map[string]bool{}
	for _, tool := range r.List() {
		listed[tool.Name] = true
	}
	for _, name := range wantBrowserToolNames {
		if !listed[name] {
			t.Errorf("registry List is missing %s", name)
		}
	}
}

func TestBrowserTextResultBounds(t *testing.T) {
	// Empty text is a valid result.
	res, err := browserTextResult("browser_text", json.RawMessage(`{"text":""}`))
	if err != nil {
		t.Fatalf("empty text result: %v", err)
	}
	if len(res.Content) != 1 || res.Content[0].Type != "text" || res.Content[0].Text != "" {
		t.Fatalf("empty text content = %+v", res.Content)
	}

	// Exactly the 64 KiB bound is accepted.
	maxRaw, err := json.Marshal(map[string]any{"text": strings.Repeat("x", maxBrowserTextLen)})
	if err != nil {
		t.Fatal(err)
	}
	res, err = browserTextResult("browser_text", maxRaw)
	if err != nil {
		t.Fatalf("max text result: %v", err)
	}
	if len(res.Content) != 1 || len(res.Content[0].Text) != maxBrowserTextLen {
		t.Fatalf("max text content length = %d, want %d", len(res.Content[0].Text), maxBrowserTextLen)
	}

	// One byte over the bound is rejected; this failed before the bound was added.
	overRaw, err := json.Marshal(map[string]any{"text": strings.Repeat("x", maxBrowserTextLen+1)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := browserTextResult("browser_text", overRaw); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("oversized text result error = %v, want size rejection", err)
	}

	malformed := []json.RawMessage{
		nil,
		json.RawMessage(`null`),
		json.RawMessage(`[]`),
		json.RawMessage(`{}`),
		json.RawMessage(`{"text":null}`),
		json.RawMessage(`{"text":123}`),
		json.RawMessage(`{"text":[]}`),
		json.RawMessage(`{"text":"x"`),
	}
	for _, raw := range malformed {
		if _, err := browserTextResult("browser_text", raw); err == nil {
			t.Errorf("accepted malformed result %s", raw)
		}
	}
}

func TestBrowserTitleQuotesTruncatesAndStaysOnOneLine(t *testing.T) {
	if got := browserTitle("Clicking", "Sign in"); got != "Clicking “Sign in” in the browser" {
		t.Errorf("short title = %q", got)
	}
	multiline := browserTitle("Clicking", "Send\nnow")
	if multiline != "Clicking “Send⏎now” in the browser" {
		t.Errorf("multiline title = %q", multiline)
	}
	if strings.ContainsAny(multiline, "\r\n") {
		t.Errorf("title kept a line break: %q", multiline)
	}
	long := browserTitle("Filling", strings.Repeat("x", 80))
	wantLong := "Filling “" + strings.Repeat("x", 39) + "…” in the browser"
	if long != wantLong {
		t.Errorf("long title = %q, want %q", long, wantLong)
	}
}

func TestBrowserPressAndWaitContractsInDefinitions(t *testing.T) {
	defs := browserDefs(nil)
	byName := map[string]*toolDef{}
	for _, d := range defs {
		byName[d.name] = d
	}
	press := byName["browser_press"]
	for _, field := range []string{press.desc, press.args[2].desc} {
		if strings.Contains(strings.ToLower(field), "single character") {
			t.Errorf("press description still advertises single characters: %q", field)
		}
		if strings.Contains(field, "Tab, ArrowDown") {
			t.Errorf("press description still advertises Tab: %q", field)
		}
	}
	if len(press.args) != 6 || press.args[0].name != "snapshot_id" || press.args[1].name != "ref" ||
		press.args[2].name != "key" || press.args[3].name != "label" {
		t.Fatalf("press args = %+v", press.args)
	}
	wait := byName["browser_wait"]
	if !strings.Contains(wait.desc, "both must match") {
		t.Errorf("wait description does not state that both conditions must match: %q", wait.desc)
	}
	if strings.Contains(wait.desc, "selector is visible or the tab URL matches") {
		t.Errorf("wait description still describes either-or matching: %q", wait.desc)
	}
}

func TestBrowserRestrictionDescriptions(t *testing.T) {
	defs := browserDefs(nil)
	byName := map[string]*toolDef{}
	for _, d := range defs {
		byName[d.name] = d
	}
	want := map[string][]string{
		"browser_tabs": {
			"http(s) tabs in normal windows",
			"omit query strings, fragments and embedded credentials",
		},
		"browser_activate": {"current (source) URL must be http:// or https://"},
		"browser_open":     {"http:// or https:// URL"},
		"browser_close":    {"current (source) URL must be http:// or https://"},
		"browser_navigate": {"current (source) URL must also be http:// or https://"},
		"browser_snapshot": {"Anchor and area entries include their effective href and mark download links"},
		"browser_click": {
			"effective href is not http(s)",
			"download attribute",
			"focusable descendant",
		},
		"browser_press": {
			"effective href is not http(s)",
			"download attribute",
			"focusable descendant",
		},
	}
	for name, parts := range want {
		def := byName[name]
		if def == nil {
			t.Fatalf("missing %s", name)
		}
		for _, part := range parts {
			if !strings.Contains(def.desc, part) {
				t.Errorf("%s description %q does not contain %q", name, def.desc, part)
			}
		}
	}
}

func TestBrowserDefsValidation(t *testing.T) {
	r := newBrowserTestRegistry(t, nil)
	ctx := context.Background()

	valid := map[string]string{
		"browser_tabs":       `{}`,
		"browser_activate":   `{"tab_id":0}`,
		"browser_open":       `{"url":"https://example.com/a?b=c"}`,
		"browser_close":      `{"tab_id":7,"label":"Old tab","consequential":true,"detail":"close the old tab"}`,
		"browser_navigate":   `{"tab_id":7,"url":"http://example.com"}`,
		"browser_snapshot":   `{}`,
		"browser_click":      `{"snapshot_id":"snap-1","ref":"@e1"}`,
		"browser_fill":       `{"snapshot_id":"snap-1","ref":"@e2","text":""}`,
		"browser_select":     `{"snapshot_id":"snap-1","ref":"@e3","value":""}`,
		"browser_press":      `{"snapshot_id":"snap-1","ref":"@e4","key":"Enter"}`,
		"browser_scroll":     `{"snapshot_id":"snap-1","ref":"@e5","direction":"down","pixels":400}`,
		"browser_text":       `{}`,
		"browser_screenshot": `{}`,
		"browser_wait":       `{"tab_id":7,"selector":"#main","timeout_ms":1}`,
	}
	for _, name := range wantBrowserToolNames {
		raw, ok := valid[name]
		if !ok {
			t.Fatalf("missing valid case for %s", name)
		}
		_, err := r.Prepare(ctx, name, json.RawMessage(raw))
		if err == nil || err.Error() != browserDisconnectedMessage {
			t.Errorf("%s with valid args and nil bridge error = %v, want exact %q", name, err, browserDisconnectedMessage)
		}
	}

	// Valid optional combinations (nil bridge means validation passed and connection is checked last).
	moreValid := []struct{ name, raw string }{
		{"browser_text", `{"snapshot_id":"s","ref":"@e9"}`},
		{"browser_wait", `{"tab_id":0,"url":" HTTPS://example.com/path "}`},
		{"browser_wait", `{"tab_id":3,"selector":"#a","url":"https://example.com","timeout_ms":30000}`},
		{"browser_press", `{"snapshot_id":"s","ref":"@e1","key":"Space"}`},
		{"browser_press", `{"snapshot_id":"s","ref":"@e1","key":" "}`},
		{"browser_press", `{"snapshot_id":"s","ref":"@e1","key":"Escape"}`},
		{"browser_press", `{"snapshot_id":"s","ref":"@e1","key":"ArrowDown"}`},
		{"browser_press", `{"snapshot_id":"s","ref":"@e1","key":"Backspace"}`},
		{"browser_press", `{"snapshot_id":"s","ref":"@e1","key":"PageUp"}`},
		{"browser_scroll", `{"snapshot_id":"s","ref":"@e10","direction":"left","pixels":10000}`},
		{"browser_fill", `{"snapshot_id":"s","ref":"@e1","text":"héllo\nworld"}`},
		{"browser_select", `{"snapshot_id":"s","ref":"@e1","value":"Option A"}`},
		{"browser_click", `{"snapshot_id":"s","ref":"@e1","label":"Sign in","consequential":true,"detail":"submit login"}`},
	}
	for _, tc := range moreValid {
		if _, err := r.Prepare(ctx, tc.name, json.RawMessage(tc.raw)); err == nil || err.Error() != browserDisconnectedMessage {
			t.Errorf("%s valid args %s error = %v, want %q", tc.name, tc.raw, err, browserDisconnectedMessage)
		}
	}

	bad := []struct {
		name string
		raw  string
		want string
	}{
		{"browser_tabs", `{"label":"x"}`, "unknown argument"},
		{"browser_snapshot", `{"consequential":true,"detail":"x"}`, "unknown argument"},
		{"browser_screenshot", `{"x":1}`, "unknown argument"},
		{"browser_text", `{"label":"x"}`, "unknown argument"},
		{"browser_wait", `{"tab_id":1,"selector":"#a","label":"x"}`, "unknown argument"},
		{"browser_click", `{"snapshot_id":"s"}`, "missing argument"},
		{"browser_click", `{"ref":"@e1"}`, "missing argument"},
		{"browser_click", `{"snapshot_id":"s","ref":"e1"}`, "element ref"},
		{"browser_click", `{"snapshot_id":"s","ref":"@e0"}`, "element ref"},
		{"browser_click", `{"snapshot_id":"s","ref":"@e01"}`, "element ref"},
		{"browser_click", `{"snapshot_id":"s","ref":"@e` + strings.Repeat("1", 31) + `"}`, "element ref"},
		{"browser_click", `{"snapshot_id":"","ref":"@e1"}`, "must not be empty"},
		{"browser_click", `{"snapshot_id":"` + strings.Repeat("s", 129) + `","ref":"@e1"}`, "longer than"},
		{"browser_click", `{"snapshot_id":"a\nb","ref":"@e1"}`, "control characters"},
		{"browser_click", `{"snapshot_id":"s","ref":"@e1","consequential":true}`, `"detail" is required`},
		{"browser_click", `{"snapshot_id":"s","ref":"@e1","consequential":true,"detail":"   "}`, `"detail" is required`},
		{"browser_fill", `{"snapshot_id":"s","ref":"@e1"}`, "missing argument"},
		{"browser_fill", `{"snapshot_id":"s","ref":"@e1","text":"` + strings.Repeat("x", 10001) + `"}`, "longer than"},
		{"browser_fill", `{"snapshot_id":"s","ref":"@e1","text":"a\u0000b"}`, "NUL"},
		{"browser_select", `{"snapshot_id":"s","ref":"@e1","value":"` + strings.Repeat("x", 1001) + `"}`, "longer than"},
		{"browser_select", `{"snapshot_id":"s","ref":"@e1","value":"a\u0000b"}`, "NUL"},
		{"browser_press", `{"snapshot_id":"s","ref":"@e1","key":""}`, "must not be empty"},
		{"browser_press", `{"snapshot_id":"s","ref":"@e1","key":"` + strings.Repeat("k", 33) + `"}`, "longer than"},
		{"browser_press", `{"snapshot_id":"s","ref":"@e1","key":"Enter\n"}`, "control characters"},
		{"browser_press", `{"snapshot_id":"s","ref":"@e1","key":"Tab"}`, "supported control key"},
		{"browser_press", `{"snapshot_id":"s","ref":"@e1","key":"tab"}`, "supported control key"},
		{"browser_press", `{"snapshot_id":"s","ref":"@e1","key":"a"}`, "supported control key"},
		{"browser_press", `{"snapshot_id":"s","ref":"@e1","key":"F1"}`, "supported control key"},
		{"browser_press", `{"snapshot_id":"s","ref":"@e1","key":"Shift"}`, "supported control key"},
		{"browser_scroll", `{"snapshot_id":"s","ref":"@e1","direction":"sideways","pixels":10}`, "direction"},
		{"browser_scroll", `{"snapshot_id":"s","ref":"@e1","direction":"","pixels":10}`, "direction"},
		{"browser_scroll", `{"snapshot_id":"s","ref":"@e1","direction":"down","pixels":0}`, "must be 1 to 10000"},
		{"browser_scroll", `{"snapshot_id":"s","ref":"@e1","direction":"down","pixels":10001}`, "must be 1 to 10000"},
		{"browser_scroll", `{"snapshot_id":"s","ref":"@e1","direction":"down","pixels":-1}`, "non-negative"},
		{"browser_scroll", `{"snapshot_id":"s","ref":"@e1","direction":"down","pixels":1.5}`, "must be integer"},
		{"browser_scroll", `{"snapshot_id":"s","ref":"@e1","direction":"down"}`, "missing argument"},
		{"browser_text", `{"snapshot_id":"s"}`, "required together"},
		{"browser_text", `{"ref":"@e1"}`, "required together"},
		{"browser_text", `{"snapshot_id":"","ref":"@e1"}`, "must not be empty"},
		{"browser_text", `{"snapshot_id":"s","ref":"bad"}`, "element ref"},
		{"browser_activate", `{"tab_id":-1}`, "non-negative"},
		{"browser_activate", `{"tab_id":1.5}`, "must be integer"},
		{"browser_activate", `{"tab_id":"1"}`, "must be integer"},
		{"browser_activate", `{"tab_id":2147483648}`, "must be integer"},
		{"browser_activate", `{}`, "missing argument"},
		{"browser_close", `{"tab_id":-2}`, "non-negative"},
		{"browser_open", `{}`, "missing argument"},
		{"browser_open", `{"url":""}`, "must not be empty"},
		{"browser_open", `{"url":"ftp://example.com/x"}`, "only http and https"},
		{"browser_open", `{"url":"javascript:alert(1)"}`, "only http and https"},
		{"browser_open", `{"url":"file:///etc/passwd"}`, "only http and https"},
		{"browser_open", `{"url":"https://user:secret@example.com"}`, "embedded credentials"},
		{"browser_open", `{"url":"http://"}`, "no host"},
		{"browser_open", `{"url":"https://exa mple.com"}`, "spaces"},
		{"browser_open", `{"url":"https://example.com/` + strings.Repeat("a", maxBrowserURLLen) + `"}`, "longer than"},
		{"browser_navigate", `{"url":"https://example.com"}`, "missing argument"},
		{"browser_navigate", `{"tab_id":1,"url":"data:text/html,hi"}`, "only http and https"},
		{"browser_wait", `{"tab_id":1}`, "requires"},
		{"browser_wait", `{"tab_id":1,"selector":""}`, "must not be empty"},
		{"browser_wait", `{"tab_id":1,"selector":"   "}`, "must not be empty"},
		{"browser_wait", `{"tab_id":1,"selector":"#` + strings.Repeat("a", maxBrowserSelectorLen) + `"}`, "longer than"},
		{"browser_wait", `{"tab_id":1,"selector":"#a\u0000b"}`, "NUL"},
		{"browser_wait", `{"tab_id":1,"url":"javascript:alert(1)"}`, "only http and https"},
		{"browser_wait", `{"tab_id":1,"selector":"#a","timeout_ms":0}`, "must be 1 to 30000"},
		{"browser_wait", `{"tab_id":1,"selector":"#a","timeout_ms":30001}`, "must be 1 to 30000"},
		{"browser_wait", `{"tab_id":1,"selector":"#a","timeout_ms":-5}`, "non-negative"},
		{"browser_wait", `{"tab_id":1,"selector":"#a","timeout_ms":1.5}`, "must be integer"},
		{"browser_wait", `{"tab_id":-1,"selector":"#a"}`, "non-negative"},
		{"browser_click", `null`, "must be a JSON object"},
		{"browser_click", `{"snapshot_id":null,"ref":"@e1"}`, "must not be null"},
	}
	for _, tc := range bad {
		_, err := r.Prepare(ctx, tc.name, json.RawMessage(tc.raw))
		if err == nil {
			t.Errorf("%s accepted invalid args %s", tc.name, tc.raw)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s invalid args %s error = %q, want substring %q", tc.name, tc.raw, err, tc.want)
		}
		if err.Error() == browserDisconnectedMessage {
			t.Errorf("%s invalid args %s reported disconnected instead of validation error", tc.name, tc.raw)
		}
	}
}
