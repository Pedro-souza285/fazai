package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/browser"
	"github.com/nathabonfim59/fazai/internal/core"
	fakedesk "github.com/nathabonfim59/fazai/internal/desktop/fake"
	"github.com/nathabonfim59/fazai/internal/ipc"
	"github.com/nathabonfim59/fazai/internal/mcp"
	"github.com/nathabonfim59/fazai/internal/tools"
)

// fakeBrowserHost is the extension's native host counterpart over the real daemon IPC. It answers
// every command with one small valid text result and records the protocol methods it received.
type fakeBrowserHost struct {
	client  *ipc.Client
	token   string
	cancel  context.CancelFunc
	done    chan struct{}
	methods chan string
	close   func()
}

func attachFakeBrowserHost(t *testing.T, h *harness) *fakeBrowserHost {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	client, err := ipc.Dial(ctx, h.sock)
	if err != nil {
		t.Fatalf("dial browser host: %v", err)
	}
	var attached browser.AttachResult
	if err := client.Call(ctx, "browser.attach", browser.AttachParams{Version: browser.ProtocolVersion}, &attached); err != nil {
		_ = client.Close()
		t.Fatalf("browser.attach: %v", err)
	}

	pollCtx, stop := context.WithCancel(context.Background())
	host := &fakeBrowserHost{client: client, token: attached.Token, cancel: stop, done: make(chan struct{}), methods: make(chan string, 8)}
	var once sync.Once
	host.close = func() {
		once.Do(func() {
			dctx, dcancel := context.WithTimeout(context.Background(), time.Second)
			_ = client.Call(dctx, "browser.detach", browser.DetachParams{Token: attached.Token}, nil)
			dcancel()
			stop()
			_ = client.Close()
			select {
			case <-host.done:
			case <-time.After(waitFor):
				t.Errorf("fake browser host did not stop")
			}
		})
	}
	t.Cleanup(host.close)
	go host.loop(pollCtx)
	return host
}

func (f *fakeBrowserHost) loop(ctx context.Context) {
	defer close(f.done)
	for {
		var polled browser.PollResult
		if err := f.client.Call(ctx, "browser.poll", browser.PollParams{Token: f.token}, &polled); err != nil {
			return
		}
		msg := polled.Message
		if msg == nil || msg.Type != "call" {
			continue
		}
		select {
		case f.methods <- msg.Method:
		default:
		}
		reply := browser.ReplyParams{Token: f.token, ID: msg.ID, Result: json.RawMessage(`{"text":"fake browser reply"}`)}
		rctx, cancel := context.WithTimeout(ctx, time.Second)
		err := f.client.Call(rctx, "browser.reply", reply, nil)
		cancel()
		if err != nil {
			return
		}
	}
}

func TestBuildCoreWiresOneBrowserBridgeThroughStatusToolsPromptAndClose(t *testing.T) {
	bridge := browser.New()
	outs := make(chan toolOut, 1)
	var h *harness
	script := func(ctx context.Context, s *fakeSession, _ string, fn func(agent.Event)) error {
		proxy := mcp.NewIPCProxy(h.client, s.opts.SessionCapability)
		res, err := proxy.CallTool(ctx, mcp.CallParams{Name: "browser_tabs"})
		outs <- toolOut{res: res, err: err}
		fn(agent.AssistantText{ID: "m1", Text: "done"})
		return nil
	}
	h = newHarness(t, harnessOpts{script: script, mod: func(d *coreDeps, _ string) { d.Browser = bridge }})

	if h.core.browser != bridge {
		t.Fatalf("daemon holds browser bridge %p, want injected %p", h.core.browser, bridge)
	}
	if got := h.ctl.Status().Health.Browser; got != "Browser extension is not connected" {
		t.Fatalf("initial Browser health %q", got)
	}
	var st browser.StatusResult
	h.mustCall("browser.status", nil, &st)
	if st.Status != "Browser extension is not connected" {
		t.Fatalf("browser.status before attach %q", st.Status)
	}

	host := attachFakeBrowserHost(t, h)
	h.waitFor("connected browser health", func() bool { return h.ctl.Status().Health.Browser == "" })
	h.mustCall("browser.status", nil, &st)
	if st.Status != "" {
		t.Fatalf("browser.status after attach %q", st.Status)
	}

	col := h.subscribe()
	h.ask("list the browser tabs")
	col.untilState(core.StateDone)
	var out toolOut
	select {
	case out = <-outs:
	case <-time.After(waitFor):
		t.Fatal("browser_tabs never returned")
	}
	if out.failed() || !strings.Contains(out.text(), "fake browser reply") {
		t.Fatalf("browser_tabs through the daemon = %q", out.text())
	}
	select {
	case method := <-host.methods:
		if method != "tabs" {
			t.Fatalf("browser host received method %q, want tabs", method)
		}
	case <-time.After(waitFor):
		t.Fatal("browser host received no command")
	}
	sess := h.claude.last()
	if sess == nil {
		t.Fatal("the ask never started a session")
	}
	if sess.opts.PromptSuffix != tools.BrowserGuidance(true) {
		t.Fatalf("session prompt suffix = %q, want connected guidance", sess.opts.PromptSuffix)
	}

	host.close()
	h.waitFor("disconnected browser health", func() bool {
		return strings.Contains(h.ctl.Status().Health.Browser, "Browser extension is not connected")
	})
	h.closeNow()
	if got := bridge.Status(); got != "browser bridge is closed" {
		t.Fatalf("bridge status after core Close %q", got)
	}
}

func TestBuildCoreConstructionFailureClosesBrowserBridge(t *testing.T) {
	bridge := browser.New()
	deps := coreDeps{
		Settings: core.DefaultSettings(),
		Screen:   &fakedesk.Screen{},
		Input:    &fakedesk.Input{},
		Windows:  fakedesk.NewWindows(),
		Voice:    (&fakeVoice{}).start,
		Browser:  bridge,
		// NewAgent is deliberately missing: orchestrator.New fails after tools construction, so
		// this exercises the deferred construction-failure cleanup rather than the first argument check.
		Watcher: newFakeWatcher(),
	}
	c, err := buildCore(context.Background(), deps)
	if err == nil {
		if c != nil {
			_ = c.Close()
		}
		t.Fatal("buildCore succeeded without NewAgent")
	}
	if got := bridge.Status(); got != "browser bridge is closed" {
		t.Fatalf("bridge status after construction failure %q", got)
	}
}
