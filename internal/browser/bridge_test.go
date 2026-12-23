package browser

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type testOutcome struct {
	result json.RawMessage
	err    error
}

func newTestBridge(t *testing.T) *Bridge {
	t.Helper()
	b := New()
	b.pollWait = 15 * time.Millisecond
	b.lease = 2 * time.Second
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func attachTest(t *testing.T, b *Bridge) string {
	t.Helper()
	token, err := b.attach()
	if err != nil {
		t.Fatalf("attach: %v", err)
	}
	return token
}

func startCall(ctx context.Context, b *Bridge, token, method string, args json.RawMessage) <-chan testOutcome {
	ch := make(chan testOutcome, 1)
	go func() {
		result, err := b.Call(ctx, token, method, args)
		ch <- testOutcome{result: result, err: err}
	}()
	return ch
}

func outcomeWithin(t *testing.T, ch <-chan testOutcome, limit time.Duration) testOutcome {
	t.Helper()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case out := <-ch:
		return out
	case <-timer.C:
		t.Fatalf("timed out waiting for browser call outcome")
		return testOutcome{}
	}
}

func waitFor(t *testing.T, what string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(500 * time.Millisecond)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		if fn() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		<-ticker.C
	}
}

func queuedLen(b *Bridge) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.session == nil {
		return 0
	}
	return len(b.session.queue)
}

func activeID(b *Bridge) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.session == nil || b.session.active == nil {
		return ""
	}
	return b.session.active.id
}

func TestAttachSingleSessionStatusAndReconnect(t *testing.T) {
	b := newTestBridge(t)
	if got := b.Status(); got != "Browser extension is not connected" {
		t.Fatalf("initial Status() = %q", got)
	}
	if _, err := b.Connection(); err == nil || err.Error() != "Browser extension is not connected" {
		t.Fatalf("initial Connection() error = %v", err)
	}

	token := attachTest(t, b)
	if len(token) < 32 {
		t.Fatalf("token is too short: %d bytes", len(token))
	}
	if _, err := b.attach(); err == nil || !strings.Contains(err.Error(), "already connected") {
		t.Fatalf("second attach error = %v", err)
	}
	if got := b.Status(); got != "" {
		t.Fatalf("connected Status() = %q", got)
	}
	connection, err := b.Connection()
	if err != nil || connection != token {
		t.Fatalf("Connection() = %q, %v; want session token", connection, err)
	}
	if err := b.detach("wrong"); err == nil || !strings.Contains(err.Error(), "stale or unknown") {
		t.Fatalf("detach with wrong token error = %v", err)
	}
	if err := b.detach(token); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if got := b.Status(); got != "Browser extension is not connected" {
		t.Fatalf("detached Status() = %q", got)
	}
	newToken := attachTest(t, b)
	if newToken == token {
		t.Fatal("reconnect reused the old session token")
	}
}

func TestCallRoundTripSerializationAndDeadline(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	first := startCall(ctx, b, token, "text", json.RawMessage(`{"ref":"@e1"}`))
	msg, err := b.poll(token)
	if err != nil {
		t.Fatalf("poll first call: %v", err)
	}
	if msg == nil || msg.Type != "call" || msg.Method != "text" || msg.ID == "" {
		t.Fatalf("first poll message = %#v", msg)
	}
	if string(msg.Args) != `{"ref":"@e1"}` {
		t.Fatalf("call args = %s", msg.Args)
	}
	deadline := time.UnixMilli(msg.DeadlineMS)
	if remaining := time.Until(deadline); remaining <= 0 || remaining > time.Second {
		t.Fatalf("deadline is %v from now", remaining)
	}

	second := startCall(context.Background(), b, token, "tabs", nil)
	waitFor(t, "second call to queue", func() bool { return queuedLen(b) == 1 })
	empty, err := b.poll(token)
	if err != nil {
		t.Fatalf("poll while active: %v", err)
	}
	if empty != nil {
		t.Fatalf("poll delivered a second effect while one was active: %#v", empty)
	}

	if err := b.reply(ReplyParams{Token: token, ID: msg.ID, Result: json.RawMessage(`{"text":"first"}`)}); err != nil {
		t.Fatalf("reply first: %v", err)
	}
	out := outcomeWithin(t, first, 200*time.Millisecond)
	if out.err != nil || string(out.result) != `{"text":"first"}` {
		t.Fatalf("first outcome = %s, %v", out.result, out.err)
	}

	secondMsg, err := b.poll(token)
	if err != nil {
		t.Fatalf("poll second call: %v", err)
	}
	if secondMsg == nil || secondMsg.Type != "call" || secondMsg.Method != "tabs" || secondMsg.ID == msg.ID {
		t.Fatalf("second poll message = %#v (first id %q)", secondMsg, msg.ID)
	}
	if err := b.reply(ReplyParams{Token: token, ID: secondMsg.ID, Error: "cannot read tabs"}); err != nil {
		t.Fatalf("reply second: %v", err)
	}
	out = outcomeWithin(t, second, 200*time.Millisecond)
	if out.err == nil || out.err.Error() != "cannot read tabs" {
		t.Fatalf("second outcome error = %v", out.err)
	}
}

func TestCanceledQueuedCallIsNotDeliveredWhileCancelWaits(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)

	ctx, cancel := context.WithCancel(context.Background())
	call := startCall(ctx, b, token, "click", nil)
	waitFor(t, "call to queue", func() bool { return queuedLen(b) == 1 })

	b.mu.Lock()
	cancel()
	msg := b.nextMessageLocked(b.session)
	b.mu.Unlock()
	if msg != nil {
		t.Fatalf("canceled queued call was delivered through the mutex race window: %#v", msg)
	}
	out := outcomeWithin(t, call, 200*time.Millisecond)
	if !errors.Is(out.err, context.Canceled) {
		t.Fatalf("canceled queued call outcome = %v", out.err)
	}
	msg, err := b.poll(token)
	if err != nil {
		t.Fatalf("poll after cancellation: %v", err)
	}
	if msg != nil {
		t.Fatalf("canceled queued call remained deliverable: %#v", msg)
	}
}

func TestExpiredQueuedCallIsNotDeliveredWhileCancelWaits(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	call := startCall(ctx, b, token, "click", nil)
	waitFor(t, "call to queue", func() bool { return queuedLen(b) == 1 })

	b.mu.Lock()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		b.mu.Unlock()
		t.Fatal("test context did not reach its deadline")
	}
	// cancelCall is now queued behind this mutex; delivery must still see the expired deadline.
	msg := b.nextMessageLocked(b.session)
	b.mu.Unlock()
	if msg != nil {
		t.Fatalf("expired queued call was delivered through the mutex race window: %#v", msg)
	}
	out := outcomeWithin(t, call, 200*time.Millisecond)
	if !errors.Is(out.err, context.DeadlineExceeded) {
		t.Fatalf("expired queued call outcome = %v", out.err)
	}
}

func TestDefaultCallDeadlineIsThirtySeconds(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)
	call := startCall(context.Background(), b, token, "tabs", nil)
	msg, err := b.poll(token)
	if err != nil || msg == nil {
		t.Fatalf("poll call: %#v, %v", msg, err)
	}
	remaining := time.Until(time.UnixMilli(msg.DeadlineMS))
	if remaining < 29*time.Second || remaining > 30*time.Second {
		t.Fatalf("default deadline is %v from now, want about 30s", remaining)
	}
	if err := b.reply(ReplyParams{Token: token, ID: msg.ID, Result: json.RawMessage(`{"text":"ok"}`)}); err != nil {
		t.Fatalf("reply: %v", err)
	}
	_ = outcomeWithin(t, call, 200*time.Millisecond)
}

func TestLaterParentDeadlineIsCappedAtThirtySeconds(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	call := startCall(ctx, b, token, "tabs", nil)
	msg, err := b.poll(token)
	if err != nil || msg == nil {
		t.Fatalf("poll call: %#v, %v", msg, err)
	}
	remaining := time.Until(time.UnixMilli(msg.DeadlineMS))
	if remaining < 29*time.Second || remaining > 31*time.Second {
		t.Fatalf("deadline with later parent is %v from now, want the 30s per-call cap", remaining)
	}
	if err := b.reply(ReplyParams{Token: token, ID: msg.ID, Result: json.RawMessage(`{"text":"ok"}`)}); err != nil {
		t.Fatalf("reply: %v", err)
	}
	_ = outcomeWithin(t, call, 200*time.Millisecond)
}

func TestCancelBeforeDeliveryRemovesQueuedCommand(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)

	first := startCall(context.Background(), b, token, "tabs", nil)
	firstMsg, err := b.poll(token)
	if err != nil || firstMsg == nil {
		t.Fatalf("poll first: %#v, %v", firstMsg, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	second := startCall(ctx, b, token, "click", json.RawMessage(`{"ref":"@e1"}`))
	waitFor(t, "second call to queue", func() bool { return queuedLen(b) == 1 })

	cancel()
	out := outcomeWithin(t, second, 200*time.Millisecond)
	if !errors.Is(out.err, context.Canceled) {
		t.Fatalf("cancelled queued call error = %v", out.err)
	}
	if err := b.reply(ReplyParams{Token: token, ID: firstMsg.ID, Result: json.RawMessage(`{"text":"ok"}`)}); err != nil {
		t.Fatalf("reply first: %v", err)
	}
	out = outcomeWithin(t, first, 200*time.Millisecond)
	if out.err != nil {
		t.Fatalf("first call outcome: %v", out.err)
	}
	msg, err := b.poll(token)
	if err != nil {
		t.Fatalf("poll after cancellation: %v", err)
	}
	if msg != nil {
		t.Fatalf("cancelled queued command survived or produced a cancel envelope: %#v", msg)
	}
}

const unknownOutcomePrefix = "Browser action outcome unknown; check the page before retrying"

var mutatingBrowserMethodNames = []string{
	"activate",
	"open",
	"close",
	"navigate",
	"click",
	"fill",
	"select",
	"press",
	"scroll",
}

var readOnlyBrowserMethodNames = []string{
	"tabs",
	"snapshot",
	"text",
	"screenshot",
	"wait",
}

func TestBrowserMethodClassificationCoverage(t *testing.T) {
	classified := make(map[string]bool, len(browserMethods))
	for _, method := range mutatingBrowserMethodNames {
		if _, duplicate := classified[method]; duplicate {
			t.Fatalf("mutating method %q is classified twice", method)
		}
		classified[method] = true
	}
	for _, method := range readOnlyBrowserMethodNames {
		if _, duplicate := classified[method]; duplicate {
			t.Fatalf("read-only method %q is classified twice or also mutating", method)
		}
		classified[method] = false
	}
	if len(classified) != len(browserMethods) {
		t.Fatalf("test classifications cover %d methods, protocol allowlist has %d", len(classified), len(browserMethods))
	}
	for method, mutating := range browserMethods {
		testMutating, ok := classified[method]
		if !ok {
			t.Errorf("protocol method %q is not covered by the test method lists", method)
			continue
		}
		if testMutating != mutating {
			t.Errorf("protocol method %q mutating = %v, test classification = %v", method, mutating, testMutating)
		}
	}
}

func requireUnknownOutcome(t *testing.T, err, cause error) {
	t.Helper()
	want := unknownOutcomePrefix + ": " + cause.Error()
	if err == nil || err.Error() != want {
		t.Fatalf("outcome error = %v, want %q", err, want)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("outcome error %v does not wrap %v", err, cause)
	}
}

func TestCancelDeliveredMutatingCallReportsUnknownOutcome(t *testing.T) {
	for _, method := range mutatingBrowserMethodNames {
		t.Run(method, func(t *testing.T) {
			b := newTestBridge(t)
			token := attachTest(t, b)
			ctx, cancel := context.WithCancel(context.Background())
			call := startCall(ctx, b, token, method, nil)
			msg, err := b.poll(token)
			if err != nil || msg == nil {
				t.Fatalf("poll call: %#v, %v", msg, err)
			}

			cancel()
			out := outcomeWithin(t, call, 200*time.Millisecond)
			requireUnknownOutcome(t, out.err, context.Canceled)

			cancelMsg, err := b.poll(token)
			if err != nil {
				t.Fatalf("poll cancel: %v", err)
			}
			if cancelMsg == nil || cancelMsg.Type != "cancel" || cancelMsg.ID != msg.ID {
				t.Fatalf("cancel envelope = %#v, want id %q", cancelMsg, msg.ID)
			}
			if err := b.reply(ReplyParams{Token: token, ID: msg.ID, Error: "cancelled"}); err != nil {
				t.Fatalf("terminal cancel reply: %v", err)
			}
		})
	}
}

func TestDeadlineDeliveredMutatingCallReportsUnknownOutcome(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	call := startCall(ctx, b, token, "click", nil)
	msg, err := b.poll(token)
	if err != nil || msg == nil {
		t.Fatalf("poll call: %#v, %v", msg, err)
	}

	out := outcomeWithin(t, call, 500*time.Millisecond)
	requireUnknownOutcome(t, out.err, context.DeadlineExceeded)

	cancelMsg, err := b.poll(token)
	if err != nil {
		t.Fatalf("poll deadline cancel: %v", err)
	}
	if cancelMsg == nil || cancelMsg.Type != "cancel" || cancelMsg.ID != msg.ID {
		t.Fatalf("deadline cancel envelope = %#v, want id %q", cancelMsg, msg.ID)
	}
}

func TestCancelDeliveredReadOnlyCallKeepsPlainCause(t *testing.T) {
	for _, method := range readOnlyBrowserMethodNames {
		t.Run(method, func(t *testing.T) {
			b := newTestBridge(t)
			token := attachTest(t, b)
			ctx, cancel := context.WithCancel(context.Background())
			call := startCall(ctx, b, token, method, nil)
			msg, err := b.poll(token)
			if err != nil || msg == nil {
				t.Fatalf("poll call: %#v, %v", msg, err)
			}

			cancel()
			out := outcomeWithin(t, call, 200*time.Millisecond)
			if out.err != context.Canceled {
				t.Fatalf("read-only outcome error = %v, want exactly context.Canceled", out.err)
			}

			cancelMsg, err := b.poll(token)
			if err != nil {
				t.Fatalf("poll cancel: %v", err)
			}
			if cancelMsg == nil || cancelMsg.Type != "cancel" || cancelMsg.ID != msg.ID {
				t.Fatalf("cancel envelope = %#v, want id %q", cancelMsg, msg.ID)
			}
			if err := b.reply(ReplyParams{Token: token, ID: msg.ID, Error: "cancelled"}); err != nil {
				t.Fatalf("terminal cancel reply: %v", err)
			}
		})
	}
}

func TestDeadlineDeliveredReadOnlyCallKeepsPlainCause(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	call := startCall(ctx, b, token, "tabs", nil)
	msg, err := b.poll(token)
	if err != nil || msg == nil {
		t.Fatalf("poll call: %#v, %v", msg, err)
	}

	out := outcomeWithin(t, call, 500*time.Millisecond)
	if out.err != context.DeadlineExceeded {
		t.Fatalf("read-only deadline outcome error = %v, want exactly context.DeadlineExceeded", out.err)
	}
	cancelMsg, err := b.poll(token)
	if err != nil {
		t.Fatalf("poll deadline cancel: %v", err)
	}
	if cancelMsg == nil || cancelMsg.Type != "cancel" || cancelMsg.ID != msg.ID {
		t.Fatalf("deadline cancel envelope = %#v, want id %q", cancelMsg, msg.ID)
	}
}

func cancelAndCompleteActiveForTest(t *testing.T, b *Bridge, cancel context.CancelFunc, result json.RawMessage) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	cancel()
	if b.session == nil || b.session.active == nil {
		t.Fatal("test call is not active")
	}
	call := b.session.active
	completeCallLocked(call, callResult{result: result})
	b.session.active = nil
	signalLocked(b.session)
}

func cancelAndDropSessionForTest(t *testing.T, b *Bridge, cancel context.CancelFunc) {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	cancel()
	if b.session == nil || b.session.active == nil {
		t.Fatal("test call is not active")
	}
	b.dropSessionLocked(b.session, errDisconnected)
}

func TestCancelWithCompletedMutatingReplyReportsUnknownOutcome(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	call := startCall(ctx, b, token, "click", nil)
	msg, err := b.poll(token)
	if err != nil || msg == nil {
		t.Fatalf("poll call: %#v, %v", msg, err)
	}

	cancelAndCompleteActiveForTest(t, b, cancel, json.RawMessage(`{"text":"late"}`))
	out := outcomeWithin(t, call, 200*time.Millisecond)
	requireUnknownOutcome(t, out.err, context.Canceled)
}

func TestCancelWithCompletedReadOnlyReplyKeepsPlainCause(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	call := startCall(ctx, b, token, "tabs", nil)
	msg, err := b.poll(token)
	if err != nil || msg == nil {
		t.Fatalf("poll call: %#v, %v", msg, err)
	}

	cancelAndCompleteActiveForTest(t, b, cancel, json.RawMessage(`{"text":"late"}`))
	out := outcomeWithin(t, call, 200*time.Millisecond)
	if out.err != context.Canceled {
		t.Fatalf("read-only simultaneous outcome error = %v, want exactly context.Canceled", out.err)
	}
}

func TestCancelWithDroppedMutatingSessionReportsUnknownOutcome(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)
	ctx, cancel := context.WithCancel(context.Background())
	call := startCall(ctx, b, token, "click", nil)
	msg, err := b.poll(token)
	if err != nil || msg == nil {
		t.Fatalf("poll call: %#v, %v", msg, err)
	}

	cancelAndDropSessionForTest(t, b, cancel)
	out := outcomeWithin(t, call, 200*time.Millisecond)
	requireUnknownOutcome(t, out.err, context.Canceled)
}

func TestCancelQueuedMutatingCallKeepsPlainCauseAndSendsNoCancel(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)

	active := startCall(context.Background(), b, token, "tabs", nil)
	activeMsg, err := b.poll(token)
	if err != nil || activeMsg == nil {
		t.Fatalf("poll active: %#v, %v", activeMsg, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	queued := startCall(ctx, b, token, "click", nil)
	waitFor(t, "mutating call to queue", func() bool { return queuedLen(b) == 1 })

	cancel()
	out := outcomeWithin(t, queued, 200*time.Millisecond)
	if out.err != context.Canceled {
		t.Fatalf("queued outcome error = %v, want exactly context.Canceled", out.err)
	}
	if err := b.reply(ReplyParams{Token: token, ID: activeMsg.ID, Result: json.RawMessage(`{"text":"ok"}`)}); err != nil {
		t.Fatalf("reply active: %v", err)
	}
	out = outcomeWithin(t, active, 200*time.Millisecond)
	if out.err != nil {
		t.Fatalf("active outcome: %v", out.err)
	}
	msg, err := b.poll(token)
	if err != nil {
		t.Fatalf("poll after queued cancellation: %v", err)
	}
	if msg != nil {
		t.Fatalf("queued cancellation produced an envelope or effect: %#v", msg)
	}
}

func TestCancelAfterDeliverySendsCancelAndLateReplyOnlyReleasesSlot(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)

	ctx, cancel := context.WithCancel(context.Background())
	call := startCall(ctx, b, token, "click", json.RawMessage(`{"ref":"@e1"}`))
	msg, err := b.poll(token)
	if err != nil || msg == nil {
		t.Fatalf("poll call: %#v, %v", msg, err)
	}

	cancel()
	out := outcomeWithin(t, call, 200*time.Millisecond)
	if !errors.Is(out.err, context.Canceled) {
		t.Fatalf("cancelled delivered call error = %v", out.err)
	}
	cancelMsg, err := b.poll(token)
	if err != nil {
		t.Fatalf("poll cancel: %v", err)
	}
	if cancelMsg == nil || cancelMsg.Type != "cancel" || cancelMsg.ID != msg.ID || cancelMsg.Method != "" {
		t.Fatalf("cancel envelope = %#v, want id %q", cancelMsg, msg.ID)
	}

	if err := b.reply(ReplyParams{Token: token, ID: msg.ID, Result: json.RawMessage(`{"text":"late"}`)}); err != nil {
		t.Fatalf("late reply should release the command slot: %v", err)
	}
	if got := activeID(b); got != "" {
		t.Fatalf("late reply left active command %q", got)
	}

	next := startCall(context.Background(), b, token, "tabs", nil)
	nextMsg, err := b.poll(token)
	if err != nil || nextMsg == nil {
		t.Fatalf("poll next call after late reply: %#v, %v", nextMsg, err)
	}
	if err := b.reply(ReplyParams{Token: token, ID: nextMsg.ID, Result: json.RawMessage(`{"text":"next"}`)}); err != nil {
		t.Fatalf("reply next: %v", err)
	}
	out = outcomeWithin(t, next, 200*time.Millisecond)
	if out.err != nil || string(out.result) != `{"text":"next"}` {
		t.Fatalf("next outcome = %s, %v", out.result, out.err)
	}
}

func TestTerminalErrorAfterCancelReleasesActive(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)

	ctx, cancel := context.WithCancel(context.Background())
	call := startCall(ctx, b, token, "click", nil)
	msg, err := b.poll(token)
	if err != nil || msg == nil {
		t.Fatalf("poll call: %#v, %v", msg, err)
	}
	cancel()
	out := outcomeWithin(t, call, 200*time.Millisecond)
	if !errors.Is(out.err, context.Canceled) {
		t.Fatalf("cancel outcome = %v", out.err)
	}
	cancelMsg, err := b.poll(token)
	if err != nil || cancelMsg == nil || cancelMsg.Type != "cancel" {
		t.Fatalf("poll cancel: %#v, %v", cancelMsg, err)
	}
	if err := b.reply(ReplyParams{Token: token, ID: msg.ID, Error: "cancelled"}); err != nil {
		t.Fatalf("terminal cancel reply: %v", err)
	}
	if got := activeID(b); got != "" {
		t.Fatalf("terminal cancel reply left active command %q", got)
	}
	if got := b.Status(); got != "" {
		t.Fatalf("terminal cancel reply disconnected healthy session: %q", got)
	}
}

func TestDeadlineAfterDeliveryCancelsCommand(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	call := startCall(ctx, b, token, "click", nil)
	msg, err := b.poll(token)
	if err != nil || msg == nil {
		t.Fatalf("poll call: %#v, %v", msg, err)
	}
	out := outcomeWithin(t, call, 500*time.Millisecond)
	if !errors.Is(out.err, context.DeadlineExceeded) {
		t.Fatalf("deadline outcome error = %v", out.err)
	}
	cancelMsg, err := b.poll(token)
	if err != nil {
		t.Fatalf("poll deadline cancel: %v", err)
	}
	if cancelMsg == nil || cancelMsg.Type != "cancel" || cancelMsg.ID != msg.ID {
		t.Fatalf("deadline cancel envelope = %#v, want id %q", cancelMsg, msg.ID)
	}
}

func TestUnresponsiveActiveDropsSessionDespiteLivePolls(t *testing.T) {
	b := newTestBridge(t)
	b.lease = 3 * time.Second
	token := attachTest(t, b)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	call := startCall(ctx, b, token, "click", nil)

	sawCall := false
	sawCancel := false
	watchEnd := time.Now().Add(1800 * time.Millisecond)
	for time.Now().Before(watchEnd) {
		msg, err := b.poll(token)
		if err != nil {
			if err.Error() == "Browser extension is not connected" && sawCall && sawCancel {
				out := outcomeWithin(t, call, 100*time.Millisecond)
				if !errors.Is(out.err, context.DeadlineExceeded) {
					t.Fatalf("unresponsive call outcome = %v", out.err)
				}
				return
			}
			t.Fatalf("poll while unresponsive active was wedged: %v", err)
		}
		if msg == nil {
			continue
		}
		switch msg.Type {
		case "call":
			sawCall = true
		case "cancel":
			sawCancel = true
		}
	}
	t.Fatalf("session remained connected with live polls after unresponsive active dispatch (call %v, cancel %v)", sawCall, sawCancel)
}

func TestStaleReplyCannotCompleteNewerCall(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)

	first := startCall(context.Background(), b, token, "tabs", nil)
	firstMsg, err := b.poll(token)
	if err != nil || firstMsg == nil {
		t.Fatalf("poll first: %#v, %v", firstMsg, err)
	}
	if err := b.reply(ReplyParams{Token: token, ID: firstMsg.ID, Result: json.RawMessage(`{"text":"first"}`)}); err != nil {
		t.Fatalf("reply first: %v", err)
	}
	_ = outcomeWithin(t, first, 200*time.Millisecond)

	second := startCall(context.Background(), b, token, "snapshot", nil)
	secondMsg, err := b.poll(token)
	if err != nil || secondMsg == nil {
		t.Fatalf("poll second: %#v, %v", secondMsg, err)
	}
	if err := b.reply(ReplyParams{Token: token, ID: firstMsg.ID, Result: json.RawMessage(`{"text":"stale"}`)}); err == nil || !strings.Contains(err.Error(), "unknown or stale") {
		t.Fatalf("stale duplicate reply error = %v", err)
	}
	select {
	case out := <-second:
		t.Fatalf("stale reply completed newer call: %s, %v", out.result, out.err)
	default:
	}
	if err := b.reply(ReplyParams{Token: token, ID: secondMsg.ID, Result: json.RawMessage(`{"text":"second"}`)}); err != nil {
		t.Fatalf("reply second: %v", err)
	}
	out := outcomeWithin(t, second, 200*time.Millisecond)
	if out.err != nil || string(out.result) != `{"text":"second"}` {
		t.Fatalf("second outcome = %s, %v", out.result, out.err)
	}
}

func TestDetachFailsPendingAndOldSessionCannotUseBridge(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)

	active := startCall(context.Background(), b, token, "click", nil)
	msg, err := b.poll(token)
	if err != nil || msg == nil {
		t.Fatalf("poll active: %#v, %v", msg, err)
	}
	queued := startCall(context.Background(), b, token, "tabs", nil)
	waitFor(t, "queued call", func() bool { return queuedLen(b) == 1 })

	if err := b.detach(token); err != nil {
		t.Fatalf("detach: %v", err)
	}
	for name, ch := range map[string]<-chan testOutcome{"active": active, "queued": queued} {
		out := outcomeWithin(t, ch, 200*time.Millisecond)
		want := "Browser extension is not connected"
		if name == "active" {
			want = errUnknownAction.Error() + ": " + want // the click was delivered: it may have happened
		}
		if out.err == nil || out.err.Error() != want {
			t.Fatalf("%s call detach error = %v, want %q", name, out.err, want)
		}
	}
	if _, err := b.poll(token); err == nil || err.Error() != "Browser extension is not connected" {
		t.Fatalf("old token poll error = %v", err)
	}
	if err := b.reply(ReplyParams{Token: token, ID: msg.ID, Result: json.RawMessage(`{"text":"late"}`)}); err == nil || err.Error() != "Browser extension is not connected" {
		t.Fatalf("old token reply error = %v", err)
	}

	newToken := attachTest(t, b)
	if newToken == token {
		t.Fatal("new session reused token")
	}
	msg, err = b.poll(newToken)
	if err != nil {
		t.Fatalf("new session poll: %v", err)
	}
	if msg != nil {
		t.Fatalf("command from old session survived reconnection: %#v", msg)
	}
}

func TestLeaseExpiryFailsPendingCall(t *testing.T) {
	b := newTestBridge(t)
	b.lease = 40 * time.Millisecond
	token := attachTest(t, b)
	call := startCall(context.Background(), b, token, "tabs", nil)

	out := outcomeWithin(t, call, time.Second)
	if out.err == nil || out.err.Error() != "Browser extension is not connected" {
		t.Fatalf("expired lease outcome error = %v", out.err)
	}
	if got := b.Status(); got != "Browser extension is not connected" {
		t.Fatalf("expired lease Status() = %q", got)
	}
}

func TestCloseFailsActiveAndQueuedCalls(t *testing.T) {
	b := newTestBridge(t)
	token := attachTest(t, b)
	active := startCall(context.Background(), b, token, "click", nil)
	if _, err := b.poll(token); err != nil {
		t.Fatalf("poll active: %v", err)
	}
	queued := startCall(context.Background(), b, token, "tabs", nil)
	waitFor(t, "queued call", func() bool { return queuedLen(b) == 1 })

	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for name, ch := range map[string]<-chan testOutcome{"active": active, "queued": queued} {
		out := outcomeWithin(t, ch, 200*time.Millisecond)
		if out.err == nil || out.err.Error() != "browser bridge is closed" {
			t.Fatalf("%s close error = %v", name, out.err)
		}
	}
	if _, err := b.Call(context.Background(), token, "tabs", nil); err == nil || err.Error() != "browser bridge is closed" {
		t.Fatalf("Call after Close error = %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestCallValidationAndQueueBound(t *testing.T) {
	b := newTestBridge(t)
	b.maxQueued = 2
	token := attachTest(t, b)

	if _, err := b.Call(context.Background(), token, "eval", nil); err == nil || err.Error() != "unknown browser method" {
		t.Fatalf("unknown method error = %v", err)
	}
	for name, args := range map[string]json.RawMessage{
		"malformed": json.RawMessage(`{"x"`),
		"array":     json.RawMessage(`[]`),
		"null":      json.RawMessage(`null`),
		"oversize":  json.RawMessage(`{"x":"` + strings.Repeat("x", maxCommandArgs) + `"}`),
	} {
		if _, err := b.Call(context.Background(), token, "tabs", args); err == nil {
			t.Fatalf("%s args were accepted", name)
		}
	}
	if _, err := b.Call(context.Background(), "wrong", "tabs", nil); err == nil || !strings.Contains(err.Error(), "stale or unknown") {
		t.Fatalf("wrong connection error = %v", err)
	}

	active := startCall(context.Background(), b, token, "click", nil)
	if _, err := b.poll(token); err != nil {
		t.Fatalf("poll active: %v", err)
	}
	queued1 := startCall(context.Background(), b, token, "tabs", nil)
	queued2 := startCall(context.Background(), b, token, "snapshot", nil)
	waitFor(t, "bounded queue to fill", func() bool { return queuedLen(b) == 2 })
	if _, err := b.Call(context.Background(), token, "text", nil); err == nil || err.Error() != "too many browser commands are pending" {
		t.Fatalf("full queue error = %v", err)
	}
	b.Close()
	_ = outcomeWithin(t, active, 200*time.Millisecond)
	_ = outcomeWithin(t, queued1, 200*time.Millisecond)
	_ = outcomeWithin(t, queued2, 200*time.Millisecond)
}

func TestConcurrentPollsAreBounded(t *testing.T) {
	b := newTestBridge(t)
	// Long enough to be seen in flight: Windows timers tick about every 15 ms, the usual test wait.
	b.pollWait = 250 * time.Millisecond
	token := attachTest(t, b)
	if _, err := b.poll("wrong"); err == nil || !strings.Contains(err.Error(), "stale or unknown") {
		t.Fatalf("wrong token poll error = %v", err)
	}

	pollDone := make(chan error, 1)
	go func() {
		msg, err := b.poll(token)
		if msg != nil {
			err = errors.New("empty poll returned a message")
		}
		pollDone <- err
	}()
	waitFor(t, "first poll to start", func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.session != nil && b.session.polling
	})
	if _, err := b.poll(token); err == nil || err.Error() != "browser host already has a poll in flight" {
		t.Fatalf("concurrent poll error = %v", err)
	}
	if err := <-pollDone; err != nil {
		t.Fatalf("first poll: %v", err)
	}
}
