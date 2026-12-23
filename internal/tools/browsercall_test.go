package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/browser"
	"github.com/nathabonfim59/fazai/internal/ipc"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

type bridgeCallRecord struct {
	Method string
	Args   json.RawMessage
}

type fakeBrowser struct {
	bridge *browser.Bridge
	client *ipc.Client
	token  string

	mu       sync.Mutex
	calls    []bridgeCallRecord
	cancels  []string
	handler  func(method string, args json.RawMessage) (json.RawMessage, error)
	releases []func()
	replyWG  sync.WaitGroup

	loopCancel   context.CancelFunc
	loopDone     chan struct{}
	serverCancel context.CancelFunc
	serveDone    chan error
}

// startFakeBrowser serves a real browser.Bridge over a temporary Unix socket and attaches one
// fake extension client that polls, records every protocol call and replies from handler.
func startFakeBrowser(t *testing.T, handler func(method string, args json.RawMessage) (json.RawMessage, error)) *fakeBrowser {
	t.Helper()
	b := browser.New()
	var srv ipc.Server
	b.Register(&srv)
	// A short fresh root keeps the Windows AF_UNIX path within sun_path; Listen makes run private
	// itself and trusts root as the caller's choice, so root may inherit the temp dir's broader
	// ACL. Registered before the bridge cleanup below, so it runs after the server has stopped.
	root, err := os.MkdirTemp("", "fz")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove socket root: %v", err)
		}
	})
	path := filepath.Join(root, "run", "f.sock")
	if err := srv.Listen(path); err != nil {
		t.Fatalf("listen: %v", err)
	}
	serverCtx, serverCancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.Serve(serverCtx) }()

	dialCtx, dialCancel := context.WithTimeout(context.Background(), 3*time.Second)
	client, err := ipc.Dial(dialCtx, path)
	dialCancel()
	if err != nil {
		serverCancel()
		_ = b.Close()
		t.Fatalf("dial: %v", err)
	}
	attachCtx, attachCancel := context.WithTimeout(context.Background(), 3*time.Second)
	var attached browser.AttachResult
	err = client.Call(attachCtx, "browser.attach", browser.AttachParams{Version: browser.ProtocolVersion}, &attached)
	attachCancel()
	if err != nil {
		_ = client.Close()
		serverCancel()
		_ = b.Close()
		t.Fatalf("attach: %v", err)
	}
	f := &fakeBrowser{
		bridge:       b,
		client:       client,
		token:        attached.Token,
		handler:      handler,
		serveDone:    serveDone,
		serverCancel: serverCancel,
	}
	loopCtx, loopCancel := context.WithCancel(context.Background())
	f.loopCancel = loopCancel
	f.loopDone = make(chan struct{})
	go f.pollLoop(loopCtx)

	t.Cleanup(func() {
		// Release blocked test handlers first so reply goroutines can exit even when a test
		// aborted with Fatal before its own cleanup/unblock ran.
		f.runReleases()
		loopCancel()
		select {
		case <-f.loopDone:
		case <-time.After(2 * time.Second):
			t.Error("fake browser poll loop did not stop")
		}
		repliesDone := make(chan struct{})
		go func() {
			f.replyWG.Wait()
			close(repliesDone)
		}()
		select {
		case <-repliesDone:
		case <-time.After(2 * time.Second):
			t.Error("fake browser reply goroutines did not stop")
		}
		_ = b.Close()
		_ = client.Close()
		serverCancel()
		select {
		case err := <-serveDone:
			if err != nil {
				t.Errorf("ipc serve: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("ipc server did not stop")
		}
	})
	return f
}

// addRelease registers a cleanup hook that runs before the fake browser waits for its handlers and
// reply goroutines; use it to close channels a blocked test handler waits on.
func (f *fakeBrowser) addRelease(fn func()) {
	f.mu.Lock()
	f.releases = append(f.releases, fn)
	f.mu.Unlock()
}

func (f *fakeBrowser) runReleases() {
	f.mu.Lock()
	releases := f.releases
	f.releases = nil
	f.mu.Unlock()
	for _, fn := range releases {
		fn()
	}
}

func (f *fakeBrowser) getToken() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.token
}

func (f *fakeBrowser) pollLoop(ctx context.Context) {
	defer close(f.loopDone)
	for {
		if ctx.Err() != nil {
			return
		}
		var polled browser.PollResult
		if err := f.client.Call(ctx, "browser.poll", browser.PollParams{Token: f.getToken()}, &polled); err != nil {
			return
		}
		msg := polled.Message
		if msg == nil {
			continue
		}
		switch msg.Type {
		case "cancel":
			f.mu.Lock()
			f.cancels = append(f.cancels, msg.ID)
			f.mu.Unlock()
		case "call":
			f.mu.Lock()
			f.calls = append(f.calls, bridgeCallRecord{
				Method: msg.Method,
				Args:   append(json.RawMessage(nil), msg.Args...),
			})
			handler := f.handler
			token := f.token
			f.mu.Unlock()
			f.replyWG.Add(1)
			go func(msg *browser.Message, token string, handler func(string, json.RawMessage) (json.RawMessage, error)) {
				defer f.replyWG.Done()
				var result json.RawMessage
				var err error
				if handler != nil {
					result, err = handler(msg.Method, msg.Args)
				} else {
					result, err = browserTextJSON("ok")
				}
				reply := browser.ReplyParams{Token: token, ID: msg.ID}
				if err != nil {
					reply.Error = err.Error()
				} else {
					reply.Result = result
				}
				if ctx.Err() != nil {
					return
				}
				replyCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
				_ = f.client.Call(replyCtx, "browser.reply", reply, nil)
			}(msg, token, handler)
		}
	}
}

func browserTextJSON(text string) (json.RawMessage, error) {
	b, err := json.Marshal(map[string]any{"text": text})
	return b, err
}

func (f *fakeBrowser) setHandler(handler func(method string, args json.RawMessage) (json.RawMessage, error)) {
	f.mu.Lock()
	f.handler = handler
	f.mu.Unlock()
}

func (f *fakeBrowser) callsSnapshot() []bridgeCallRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]bridgeCallRecord(nil), f.calls...)
}

func (f *fakeBrowser) cancelsSnapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.cancels...)
}

func (f *fakeBrowser) detachAndReattach(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := f.client.Call(ctx, "browser.detach", browser.DetachParams{Token: f.getToken()}, nil); err != nil {
		t.Fatalf("detach: %v", err)
	}
	var attached browser.AttachResult
	if err := f.client.Call(ctx, "browser.attach", browser.AttachParams{Version: browser.ProtocolVersion}, &attached); err != nil {
		t.Fatalf("reattach: %v", err)
	}
	f.mu.Lock()
	f.token = attached.Token
	f.mu.Unlock()
	return attached.Token
}

func browserWaitFor(t *testing.T, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func browserPrepare(t *testing.T, r *Registry, name, raw string) Prepared {
	t.Helper()
	p, err := r.Prepare(context.Background(), name, json.RawMessage(raw))
	if err != nil {
		t.Fatalf("Prepare(%s, %s): %v", name, raw, err)
	}
	return p
}

func browserRun(t *testing.T, p Prepared) mcp.CallResult {
	t.Helper()
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatalf("Run(%s): %v", p.Step.Tool, err)
	}
	return res
}

func browserResultText(t *testing.T, res mcp.CallResult) string {
	t.Helper()
	if len(res.Content) != 1 || res.Content[0].Type != "text" {
		t.Fatalf("result content = %+v, want one text block", res.Content)
	}
	return res.Content[0].Text
}

func browserJSONEqual(t *testing.T, got json.RawMessage, want string) bool {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("decode got args %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("decode want args %s: %v", want, err)
	}
	return reflect.DeepEqual(g, w)
}

func TestBrowserToolsAllMethodsThroughFakeBridge(t *testing.T) {
	f := startFakeBrowser(t, func(method string, args json.RawMessage) (json.RawMessage, error) {
		b, err := json.Marshal(map[string]any{"text": method + " ok", "extra": 1})
		return b, err
	})
	r := newBrowserTestRegistry(t, f.bridge)

	cases := []struct {
		tool   string
		raw    string
		method string
		want   string
	}{
		{"browser_tabs", `{}`, "tabs", `{}`},
		{"browser_activate", `{"tab_id":3,"label":"Docs","consequential":true,"detail":"switch tab"}`, "activate", `{"tab_id":3}`},
		{"browser_open", `{"url":"https://example.com/a?b=c","label":"Example"}`, "open", `{"url":"https://example.com/a?b=c"}`},
		{"browser_close", `{"tab_id":4,"label":"Old tab"}`, "close", `{"tab_id":4}`},
		{"browser_navigate", `{"tab_id":5,"url":"http://example.com/b"}`, "navigate", `{"tab_id":5,"url":"http://example.com/b"}`},
		{"browser_snapshot", `{}`, "snapshot", `{}`},
		{"browser_click", `{"snapshot_id":"snap-1","ref":"@e1","label":"Sign in"}`, "click", `{"snapshot_id":"snap-1","ref":"@e1"}`},
		{"browser_fill", `{"snapshot_id":"snap-1","ref":"@e2","text":""}`, "fill", `{"snapshot_id":"snap-1","ref":"@e2","text":""}`},
		{"browser_fill", `{"snapshot_id":"snap-1","ref":"@e2","text":"héllo\nworld"}`, "fill", `{"snapshot_id":"snap-1","ref":"@e2","text":"héllo\nworld"}`},
		{"browser_select", `{"snapshot_id":"snap-1","ref":"@e3","value":""}`, "select", `{"snapshot_id":"snap-1","ref":"@e3","value":""}`},
		{"browser_select", `{"snapshot_id":"snap-1","ref":"@e3","value":"CA"}`, "select", `{"snapshot_id":"snap-1","ref":"@e3","value":"CA"}`},
		{"browser_press", `{"snapshot_id":"snap-1","ref":"@e4","key":"Enter"}`, "press", `{"snapshot_id":"snap-1","ref":"@e4","key":"Enter"}`},
		{"browser_scroll", `{"snapshot_id":"snap-1","ref":"@e5","direction":"down","pixels":400}`, "scroll", `{"snapshot_id":"snap-1","ref":"@e5","direction":"down","pixels":400}`},
		{"browser_text", `{}`, "text", `{}`},
		{"browser_text", `{"snapshot_id":"snap-1","ref":"@e6"}`, "text", `{"snapshot_id":"snap-1","ref":"@e6"}`},
		{"browser_wait", `{"tab_id":9,"selector":"#done"}`, "wait", `{"tab_id":9,"selector":"#done"}`},
		{"browser_wait", `{"tab_id":9,"url":"https://example.com/done","timeout_ms":1500}`, "wait", `{"tab_id":9,"url":"https://example.com/done","timeout_ms":1500}`},
		{"browser_wait", `{"tab_id":9,"selector":"#done","url":"https://example.com/done"}`, "wait", `{"tab_id":9,"selector":"#done","url":"https://example.com/done"}`},
	}
	for _, tc := range cases {
		t.Run(tc.tool+"/"+tc.raw, func(t *testing.T) {
			before := len(f.callsSnapshot())
			p := browserPrepare(t, r, tc.tool, tc.raw)
			if p.Step.Tool != tc.tool {
				t.Errorf("Step.Tool = %q, want %q", p.Step.Tool, tc.tool)
			}
			res := browserRun(t, p)
			if got := browserResultText(t, res); got != tc.method+" ok" {
				t.Errorf("result text = %q, want %q", got, tc.method+" ok")
			}
			calls := f.callsSnapshot()
			if len(calls) != before+1 {
				t.Fatalf("bridge calls = %d, want %d", len(calls), before+1)
			}
			call := calls[len(calls)-1]
			if call.Method != tc.method {
				t.Errorf("bridge method = %q, want %q", call.Method, tc.method)
			}
			if !browserJSONEqual(t, call.Args, tc.want) {
				t.Errorf("bridge args = %s, want %s", call.Args, tc.want)
			}
		})
	}
}

func TestBrowserTitlesDetailsAndFlags(t *testing.T) {
	f := startFakeBrowser(t, nil)
	r := newBrowserTestRegistry(t, f.bridge)

	mutations := []struct {
		tool      string
		raw       string
		wantTitle string
		wantStep  string
		wantArgs  string
	}{
		{
			"browser_activate",
			`{"tab_id":3,"label":"Docs","consequential":true,"detail":"switch away from the form"}`,
			"Activating “Docs” in the browser",
			"activate browser tab 3 — switch away from the form",
			`{"tab_id":3}`,
		},
		{
			"browser_activate", `{"tab_id":3}`,
			"Activating “tab 3” in the browser",
			"activate browser tab 3",
			`{"tab_id":3}`,
		},
		{
			"browser_open",
			`{"url":"https://example.com/login","label":"Login page","consequential":true,"detail":"open the sign-in page"}`,
			"Opening “Login page” in the browser",
			"open https://example.com/login in a new browser tab — open the sign-in page",
			`{"url":"https://example.com/login"}`,
		},
		{
			"browser_open", `{"url":"https://example.com/login"}`,
			"Opening “example.com” in the browser",
			"open https://example.com/login in a new browser tab",
			`{"url":"https://example.com/login"}`,
		},
		{
			"browser_close",
			`{"tab_id":4,"label":"Old tab","consequential":true,"detail":"discard unsaved draft"}`,
			"Closing “Old tab” in the browser",
			"close browser tab 4 — discard unsaved draft",
			`{"tab_id":4}`,
		},
		{
			"browser_navigate",
			`{"tab_id":5,"url":"https://example.com/checkout","label":"Checkout","consequential":true,"detail":"leave the cart page"}`,
			"Navigating “Checkout” in the browser",
			"navigate browser tab 5 to https://example.com/checkout — leave the cart page",
			`{"tab_id":5,"url":"https://example.com/checkout"}`,
		},
		{
			"browser_navigate", `{"tab_id":5,"url":"https://example.com/checkout"}`,
			"Navigating “example.com” in the browser",
			"navigate browser tab 5 to https://example.com/checkout",
			`{"tab_id":5,"url":"https://example.com/checkout"}`,
		},
		{
			"browser_click",
			`{"snapshot_id":"snap-1","ref":"@e1","label":"Sign in","consequential":true,"detail":"submit the login form"}`,
			"Clicking “Sign in” in the browser",
			"click @e1 in snapshot snap-1 — submit the login form",
			`{"snapshot_id":"snap-1","ref":"@e1"}`,
		},
		{
			"browser_click", `{"snapshot_id":"snap-1","ref":"@e1"}`,
			"Clicking “@e1” in the browser",
			"click @e1 in snapshot snap-1",
			`{"snapshot_id":"snap-1","ref":"@e1"}`,
		},
		{
			"browser_click", `{"snapshot_id":"snap-1","ref":"@e1","label":"Send\nnow"}`,
			"Clicking “Send⏎now” in the browser",
			"click @e1 in snapshot snap-1",
			`{"snapshot_id":"snap-1","ref":"@e1"}`,
		},
		{
			"browser_click", `{"snapshot_id":"snap-1","ref":"@e1","label":"` + strings.Repeat("x", 80) + `"}`,
			"Clicking “" + strings.Repeat("x", 39) + "…” in the browser",
			"click @e1 in snapshot snap-1",
			`{"snapshot_id":"snap-1","ref":"@e1"}`,
		},
		{
			"browser_fill",
			`{"snapshot_id":"snap-1","ref":"@e2","text":"hello","label":"Email","consequential":true,"detail":"replace the address"}`,
			"Filling “Email” in the browser",
			`fill @e2 in snapshot snap-1 with 5 characters: "hello" — replace the address`,
			`{"snapshot_id":"snap-1","ref":"@e2","text":"hello"}`,
		},
		{
			"browser_fill", `{"snapshot_id":"snap-1","ref":"@e2","text":""}`,
			"Filling “@e2” in the browser",
			`fill @e2 in snapshot snap-1 with 0 characters: ""`,
			`{"snapshot_id":"snap-1","ref":"@e2","text":""}`,
		},
		{
			"browser_select",
			`{"snapshot_id":"snap-1","ref":"@e3","value":"CA","label":"State","consequential":true,"detail":"change the shipping state"}`,
			"Selecting “State” in the browser",
			`select option "CA" for @e3 in snapshot snap-1 — change the shipping state`,
			`{"snapshot_id":"snap-1","ref":"@e3","value":"CA"}`,
		},
		{
			"browser_press",
			`{"snapshot_id":"snap-1","ref":"@e4","key":"Enter","label":"Send","consequential":true,"detail":"send the message"}`,
			"Pressing “Send” in the browser",
			`press key "Enter" on @e4 in snapshot snap-1 — send the message`,
			`{"snapshot_id":"snap-1","ref":"@e4","key":"Enter"}`,
		},
		{
			"browser_press", `{"snapshot_id":"snap-1","ref":"@e4","key":"Enter"}`,
			"Pressing “Enter” in the browser",
			`press key "Enter" on @e4 in snapshot snap-1`,
			`{"snapshot_id":"snap-1","ref":"@e4","key":"Enter"}`,
		},
		{
			"browser_scroll",
			`{"snapshot_id":"snap-1","ref":"@e5","direction":"down","pixels":400,"label":"Results","consequential":false}`,
			"Scrolling “Results” in the browser",
			"scroll @e5 down by 400 pixels in snapshot snap-1",
			`{"snapshot_id":"snap-1","ref":"@e5","direction":"down","pixels":400}`,
		},
	}
	for _, tc := range mutations {
		t.Run(tc.tool+"/"+tc.wantTitle, func(t *testing.T) {
			p := browserPrepare(t, r, tc.tool, tc.raw)
			if !p.Mutates || !p.RequiresTakeover {
				t.Errorf("flags = mutates:%v takeover:%v, want both true", p.Mutates, p.RequiresTakeover)
			}
			if wantConsequential := strings.Contains(tc.raw, `"consequential":true`); p.Consequential != wantConsequential {
				t.Errorf("Consequential = %v, want %v", p.Consequential, wantConsequential)
			}
			if p.Step.Tool != tc.tool || p.Step.Title != tc.wantTitle || p.Step.Detail != tc.wantStep {
				t.Errorf("step = {Tool:%q Title:%q Detail:%q}, want Title:%q Detail:%q",
					p.Step.Tool, p.Step.Title, p.Step.Detail, tc.wantTitle, tc.wantStep)
			}
			browserRun(t, p)
			calls := f.callsSnapshot()
			if len(calls) == 0 || !browserJSONEqual(t, calls[len(calls)-1].Args, tc.wantArgs) {
				t.Errorf("last bridge args = %+v, want %s", calls, tc.wantArgs)
			}
		})
	}

	readOnly := []struct {
		tool      string
		raw       string
		wantTitle string
		wantStep  string
	}{
		{"browser_tabs", `{}`, "Listing browser tabs", "list browser tabs"},
		{"browser_snapshot", `{}`, "Reading the browser page", "read a browser snapshot of the active tab"},
		{"browser_text", `{}`, "Reading text in the browser", "read text of the active browser tab"},
		{"browser_text", `{"snapshot_id":"snap-1","ref":"@e1"}`, "Reading text in the browser", "read text of @e1 in snapshot snap-1"},
		{
			"browser_wait", `{"tab_id":9,"selector":"#done","url":"https://example.com/done","timeout_ms":1500}`,
			"Waiting in the browser",
			`wait in browser tab 9 for selector "#done" and url https://example.com/done (timeout 1500 ms)`,
		},
		{
			"browser_wait", `{"tab_id":9,"url":"https://example.com/done"}`,
			"Waiting in the browser",
			"wait in browser tab 9 for url https://example.com/done (timeout 30000 ms)",
		},
	}
	for _, tc := range readOnly {
		t.Run(tc.tool+"/"+tc.raw, func(t *testing.T) {
			p := browserPrepare(t, r, tc.tool, tc.raw)
			if p.Mutates || p.RequiresTakeover || p.Consequential {
				t.Errorf("read-only flags = mutates:%v takeover:%v consequential:%v, want false",
					p.Mutates, p.RequiresTakeover, p.Consequential)
			}
			if p.Step.Title != tc.wantTitle || p.Step.Detail != tc.wantStep {
				t.Errorf("step = {Title:%q Detail:%q}, want Title:%q Detail:%q",
					p.Step.Title, p.Step.Detail, tc.wantTitle, tc.wantStep)
			}
			browserRun(t, p)
		})
	}
}

func TestBrowserScreenshotThroughBridge(t *testing.T) {
	rawImage := screenshotResult(t, "Captured screenshot of tab 3", testPNG(t, 1400, 700), "image/png")
	f := startFakeBrowser(t, func(method string, args json.RawMessage) (json.RawMessage, error) {
		return rawImage, nil
	})
	r := newBrowserTestRegistry(t, f.bridge)
	p := browserPrepare(t, r, "browser_screenshot", `{}`)
	if p.Step.Title != "Looking at the browser tab" || p.Step.Detail != "capture the active browser tab" {
		t.Errorf("screenshot step = {%q, %q}", p.Step.Title, p.Step.Detail)
	}
	if p.Mutates || p.RequiresTakeover || p.Consequential {
		t.Errorf("screenshot flags = mutates:%v takeover:%v consequential:%v", p.Mutates, p.RequiresTakeover, p.Consequential)
	}
	res := browserRun(t, p)
	if len(res.Content) != 2 || res.Content[0].Type != "text" || res.Content[1].Type != "image" {
		t.Fatalf("screenshot result content = %+v", res.Content)
	}
	if !strings.Contains(res.Content[0].Text, "Captured screenshot of tab 3") ||
		!strings.Contains(res.Content[0].Text, "not desktop coordinates") {
		t.Errorf("screenshot text = %q", res.Content[0].Text)
	}
	cfg := decodeImageBlock(t, res)
	if cfg.Width != 1280 || cfg.Height != 640 {
		t.Errorf("scaled screenshot = %dx%d, want 1280x640", cfg.Width, cfg.Height)
	}
	calls := f.callsSnapshot()
	if len(calls) != 1 || calls[0].Method != "screenshot" || !browserJSONEqual(t, calls[0].Args, `{}`) {
		t.Errorf("bridge calls = %+v", calls)
	}
	r.mu.Lock()
	shots, last := len(r.shots), r.last
	r.mu.Unlock()
	if shots != 0 || last != "" {
		t.Errorf("browser screenshot touched desktop shot state: shots=%d last=%q", shots, last)
	}

	f.setHandler(func(method string, args json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"text":"x","data":"bad","mimeType":"image/png"}`), nil
	})
	p = browserPrepare(t, r, "browser_screenshot", `{}`)
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "tools: browser_screenshot:") {
		t.Fatalf("malformed screenshot error = %v", err)
	}
}

func TestBrowserResultsAndExtensionErrors(t *testing.T) {
	f := startFakeBrowser(t, nil)
	r := newBrowserTestRegistry(t, f.bridge)

	malformed := []string{
		`{}`,
		`{"text":null}`,
		`{"text":123}`,
		`{"other":"x"}`,
	}
	for _, raw := range malformed {
		f.setHandler(func(method string, args json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(raw), nil
		})
		p := browserPrepare(t, r, "browser_tabs", `{}`)
		if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "tools: browser_tabs:") {
			t.Errorf("malformed result %s error = %v", raw, err)
		}
	}

	f.setHandler(func(method string, args json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"text":"hello","tabs":[{"tab_id":1}],"total":1}`), nil
	})
	p := browserPrepare(t, r, "browser_snapshot", `{}`)
	if got := browserResultText(t, browserRun(t, p)); got != "hello" {
		t.Errorf("text = %q, want hello", got)
	}

	f.setHandler(func(method string, args json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"text":""}`), nil
	})
	p = browserPrepare(t, r, "browser_text", `{}`)
	if got := browserResultText(t, browserRun(t, p)); got != "" {
		t.Errorf("empty text result = %q, want empty", got)
	}

	f.setHandler(func(method string, args json.RawMessage) (json.RawMessage, error) {
		b, err := json.Marshal(map[string]any{"text": strings.Repeat("x", maxBrowserTextLen)})
		return b, err
	})
	p = browserPrepare(t, r, "browser_text", `{}`)
	if got := browserResultText(t, browserRun(t, p)); len(got) != maxBrowserTextLen {
		t.Errorf("max text result length = %d, want %d", len(got), maxBrowserTextLen)
	}

	f.setHandler(func(method string, args json.RawMessage) (json.RawMessage, error) {
		b, err := json.Marshal(map[string]any{"text": strings.Repeat("x", maxBrowserTextLen+1)})
		return b, err
	})
	p = browserPrepare(t, r, "browser_text", `{}`)
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("oversized text result error = %v", err)
	}

	f.setHandler(func(method string, args json.RawMessage) (json.RawMessage, error) {
		return nil, errors.New("Element is detached")
	})
	p = browserPrepare(t, r, "browser_click", `{"snapshot_id":"snap-1","ref":"@e1"}`)
	_, err := p.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "tools: browser_click: Element is detached") {
		t.Fatalf("extension error = %v, want wrapped Element is detached", err)
	}
}

func TestBrowserDisconnectedPromptly(t *testing.T) {
	b := browser.New()
	t.Cleanup(func() { _ = b.Close() })
	r := newBrowserTestRegistry(t, b)
	if _, err := r.Prepare(context.Background(), "browser_tabs", json.RawMessage(`{}`)); err == nil || err.Error() != browserDisconnectedMessage {
		t.Fatalf("disconnected Prepare error = %v, want exact %q", err, browserDisconnectedMessage)
	}

	f := startFakeBrowser(t, nil)
	r = newBrowserTestRegistry(t, f.bridge)
	prepared := browserPrepare(t, r, "browser_click", `{"snapshot_id":"snap-1","ref":"@e1"}`)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := f.client.Call(ctx, "browser.detach", browser.DetachParams{Token: f.getToken()}, nil); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if _, err := prepared.Run(context.Background()); err == nil || err.Error() != browserDisconnectedMessage {
		t.Fatalf("Run after disconnect error = %v, want exact %q", err, browserDisconnectedMessage)
	}
	if calls := f.callsSnapshot(); len(calls) != 0 {
		t.Fatalf("disconnected Run made %d bridge calls: %+v", len(calls), calls)
	}
}

func TestBrowserResetAndSessionChecks(t *testing.T) {
	t.Run("reset before run", func(t *testing.T) {
		f := startFakeBrowser(t, nil)
		r := newBrowserTestRegistry(t, f.bridge)
		p := browserPrepare(t, r, "browser_click", `{"snapshot_id":"snap-1","ref":"@e1"}`)
		r.Reset()
		if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "conversation reset") {
			t.Fatalf("Run after Reset error = %v", err)
		}
		if calls := f.callsSnapshot(); len(calls) != 0 {
			t.Fatalf("reset Run made %d bridge calls", len(calls))
		}
	})

	t.Run("reset after result", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		f := startFakeBrowser(t, func(method string, args json.RawMessage) (json.RawMessage, error) {
			close(entered)
			<-release
			return browserTextJSON("clicked")
		})
		f.addRelease(func() { once.Do(func() { close(release) }) })
		r := newBrowserTestRegistry(t, f.bridge)
		p := browserPrepare(t, r, "browser_click", `{"snapshot_id":"snap-1","ref":"@e1"}`)
		type outcome struct {
			res mcp.CallResult
			err error
		}
		done := make(chan outcome, 1)
		go func() {
			res, err := p.Run(context.Background())
			done <- outcome{res, err}
		}()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("fake extension did not receive the call")
		}
		r.Reset()
		once.Do(func() { close(release) })
		select {
		case out := <-done:
			if out.err == nil || !strings.Contains(out.err.Error(), "conversation reset") {
				t.Fatalf("Run with reset during result = %+v", out)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Run did not finish after release")
		}
	})

	t.Run("reset during screenshot result handling", func(t *testing.T) {
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		rawImage := screenshotResult(t, "Captured screenshot", testPNG(t, 16, 8), "image/png")
		f := startFakeBrowser(t, func(method string, args json.RawMessage) (json.RawMessage, error) {
			close(entered)
			<-release
			return rawImage, nil
		})
		f.addRelease(func() { once.Do(func() { close(release) }) })
		r := newBrowserTestRegistry(t, f.bridge)
		p := browserPrepare(t, r, "browser_screenshot", `{}`)
		type outcome struct {
			res mcp.CallResult
			err error
		}
		done := make(chan outcome, 1)
		go func() {
			res, err := p.Run(context.Background())
			done <- outcome{res, err}
		}()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("fake extension did not receive the screenshot call")
		}
		r.Reset()
		once.Do(func() { close(release) })
		select {
		case out := <-done:
			if out.err == nil || !strings.Contains(out.err.Error(), "conversation reset") {
				t.Fatalf("screenshot Run with reset during result = %+v", out)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("screenshot Run did not finish after release")
		}
	})

	t.Run("session changed before run", func(t *testing.T) {
		f := startFakeBrowser(t, nil)
		r := newBrowserTestRegistry(t, f.bridge)
		p := browserPrepare(t, r, "browser_click", `{"snapshot_id":"snap-1","ref":"@e1"}`)
		f.detachAndReattach(t)
		if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "browser connection changed") {
			t.Fatalf("Run after reconnect error = %v", err)
		}
		if calls := f.callsSnapshot(); len(calls) != 0 {
			t.Fatalf("stale-session Run made %d bridge calls", len(calls))
		}
	})

	t.Run("canceled before run", func(t *testing.T) {
		f := startFakeBrowser(t, nil)
		r := newBrowserTestRegistry(t, f.bridge)
		p := browserPrepare(t, r, "browser_click", `{"snapshot_id":"snap-1","ref":"@e1"}`)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := p.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled Run error = %v, want context.Canceled", err)
		}
		if calls := f.callsSnapshot(); len(calls) != 0 {
			t.Fatalf("canceled Run made %d bridge calls", len(calls))
		}
	})
}

func TestBrowserCancellationDuringCall(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	f := startFakeBrowser(t, func(method string, args json.RawMessage) (json.RawMessage, error) {
		close(entered)
		<-release
		return browserTextJSON("late result")
	})
	f.addRelease(func() { once.Do(func() { close(release) }) })
	r := newBrowserTestRegistry(t, f.bridge)
	p := browserPrepare(t, r, "browser_click", `{"snapshot_id":"snap-1","ref":"@e1"}`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type outcome struct {
		res mcp.CallResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := p.Run(ctx)
		done <- outcome{res, err}
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("fake extension did not receive the call")
	}
	cancel()
	select {
	case out := <-done:
		if !errors.Is(out.err, context.Canceled) {
			t.Fatalf("canceled Run = %+v, want context.Canceled", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return promptly after cancel")
	}
	browserWaitFor(t, "cancel envelope", func() bool { return len(f.cancelsSnapshot()) == 1 })
	if calls := f.callsSnapshot(); len(calls) != 1 {
		t.Fatalf("bridge calls after cancel = %d, want 1 (no retry)", len(calls))
	}
	once.Do(func() { close(release) })
}

// An action that was carried out keeps its result when the connection goes right after it, or the
// model would do it again; a read is refused, since its page may be gone.
func TestBrowserReplySurvivesALostConnectionOnlyForActions(t *testing.T) {
	bridge := startFakeBrowser(t, nil).bridge
	r := newBrowserTestRegistry(t, bridge)
	const old = "an earlier connection"
	ctx := context.Background()
	if err := verifyBrowserReply(ctx, r, bridge, browserRequest{name: "browser_click", method: "click"}, r.generation(), old); err != nil {
		t.Errorf("click: %v", err)
	}
	if err := verifyBrowserReply(ctx, r, bridge, browserRequest{name: "browser_snapshot", method: "snapshot"}, r.generation(), old); err == nil {
		t.Error("a read from an earlier connection was accepted")
	}
	if err := verifyBrowserReply(ctx, r, bridge, browserRequest{name: "browser_click", method: "click"}, r.generation()+1, old); err == nil {
		t.Error("a click from an earlier conversation was accepted")
	}
}
