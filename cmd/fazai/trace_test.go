package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
)

// Every file these tests write lives under t.TempDir.

// traceFixtureDir names a folder that does not exist yet inside a test temp dir, so createTrace
// makes it private itself (on Windows the temp dir's own inherited ACL is not judged).
func traceFixtureDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "traces")
}

type subscribeCounter struct {
	core.Controller
	n atomic.Int32
}

func (s *subscribeCounter) Subscribe() (<-chan core.Event, func()) {
	s.n.Add(1)
	return make(chan core.Event), func() {}
}

func TestTraceOffWhenUnset(t *testing.T) {
	ctl := &subscribeCounter{}
	stop, err := startTrace(ctl, func(string) string { return "" })
	if err != nil || stop == nil {
		t.Fatalf("startTrace = %v, %v; want a no-op stop", stop != nil, err)
	}
	if err := stop(); err != nil {
		t.Errorf("stop: %v", err)
	}
	if n := ctl.n.Load(); n != 0 {
		t.Errorf("subscribed %d times with tracing off", n)
	}
}

func TestTraceStartFailureIsNotFatal(t *testing.T) {
	ctl := &subscribeCounter{}
	stop, err := startTrace(ctl, func(k string) string {
		if k == traceEnv {
			return filepath.Join("relative", "traces")
		}
		return ""
	})
	if err == nil {
		t.Fatal("a relative trace folder was accepted")
	}
	if stop == nil {
		t.Fatal("stop is nil after a failed start")
	}
	if err := stop(); err != nil {
		t.Errorf("stop after a failed start: %v", err)
	}
	if n := ctl.n.Load(); n != 0 {
		t.Errorf("subscribed %d times without a trace file", n)
	}
}

func TestTraceDaemonHook(t *testing.T) {
	ctl := &subscribeCounter{}
	traceDaemon(ctl, func(string) string { return "" })()
	traceDaemon(ctl, func(string) string { return "relative" })() // logged, not fatal
	if n := ctl.n.Load(); n != 0 {
		t.Errorf("subscribed %d times without a trace", n)
	}
	dir := traceFixtureDir(t)
	stop := traceDaemon(ctl, func(string) string { return dir })
	if n := ctl.n.Load(); n != 1 {
		t.Errorf("subscribed %d times with a trace", n)
	}
	stop()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("trace folder holds %v, want one file", entries)
	}
}

// traceAllowedKeys is every JSON key a trace line may hold, at any depth.
var traceAllowedKeys = map[string]bool{
	"kind": true, "at": true, "conversation": true, "turn": true, "state": true, "text_runes": true,
	"step": true, "approval": true, "usage": true, "health": true, "models": true, "dropped": true,
	"id": true, "tool": true, "status": true, "failed": true, "start": true, "end": true, "duration_ms": true,
	"step_id": true, "expires": true, "allowed": true, "expired": true,
	"steps": true, "cost_usd": true, "cancelled": true,
	"agent_ok": true, "hex_ok": true, "takeover_ok": true, "input_ok": true, "capture_ok": true, "a11y_ok": true, "browser_ok": true,
	"agent": true, "count": true,
}

func checkTraceKeys(t *testing.T, v any, where string) {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		return
	}
	for k, sub := range m {
		if !traceAllowedKeys[k] {
			t.Errorf("%s: key %q is not on the allowlist", where, k)
		}
		checkTraceKeys(t, sub, where+"."+k)
	}
}

// readTrace parses every line, checks its keys and returns the lines as maps.
func readTrace(t *testing.T, data []byte) []map[string]any {
	t.Helper()
	var lines []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("bad trace line %q: %v", sc.Text(), err)
		}
		checkTraceKeys(t, m, "line")
		lines = append(lines, m)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("read trace: %v", err)
	}
	return lines
}

func traceKinds(lines []map[string]any) map[string]int {
	kinds := map[string]int{}
	for _, l := range lines {
		k, _ := l["kind"].(string)
		kinds[k]++
	}
	return kinds
}

// traceBarrier is the controller the trace subscribes to. It hands the fake's events to the
// trace one at a time on an unbuffered channel and signals once the trace's reader has taken a
// turn_done, so the test knows the whole turn is in the tracer without polling the file (which
// Windows would not share while the trace holds it open).
type traceBarrier struct {
	*fake.Controller
	turnDone chan struct{}
}

func (b *traceBarrier) Subscribe() (<-chan core.Event, func()) {
	in, unsub := b.Controller.Subscribe()
	out := make(chan core.Event)
	quit := make(chan struct{})
	go func() {
		defer close(out)
		for ev := range in {
			select {
			case out <- ev:
			case <-quit:
				return
			}
			if ev.Kind == core.EvTurnDone {
				select {
				case b.turnDone <- struct{}{}:
				default:
				}
			}
		}
	}()
	var once sync.Once
	return out, func() { once.Do(func() { close(quit); unsub() }) }
}

func TestTraceRecordsScriptedTurn(t *testing.T) {
	dir := traceFixtureDir(t)
	ctl := fake.New()
	ctl.Speed = 0
	barrier := &traceBarrier{Controller: ctl, turnDone: make(chan struct{}, 1)}
	stop, err := startTrace(barrier, func(k string) string {
		if k == traceEnv {
			return dir
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop() })
	ch, unsub := ctl.Subscribe()
	defer unsub()
	const said = "open the settings please"
	ctl.Submit(said)
	deadline := time.After(10 * time.Second)
	for done := false; !done; {
		select {
		case ev := <-ch:
			if ev.Kind == core.EvApprovalRequested {
				ctl.Answer(ev.Approval.ID, true)
			}
			done = ev.Kind == core.EvTurnDone
		case <-deadline:
			t.Fatal("the scripted turn did not finish")
		}
	}
	select {
	case <-barrier.turnDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the trace never took the end of the turn")
	}
	if err := stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("trace folder holds %v, want one file", entries)
	}
	data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	kinds := traceKinds(readTrace(t, data))
	for _, k := range []core.EventKind{core.EvUserMessage, core.EvStepStarted, core.EvStepFinished,
		core.EvApprovalRequested, core.EvApprovalResolved, core.EvAssistantMessage, core.EvTurnDone, core.EvState} {
		if kinds[string(k)] == 0 {
			t.Errorf("trace lacks %s records: %v", k, kinds)
		}
	}
	for _, k := range []core.EventKind{core.EvLevel, core.EvPartial, core.EvAssistantDelta} {
		if kinds[string(k)] != 0 {
			t.Errorf("trace keeps %s records", k)
		}
	}
	// The fake's request, reply, step titles, typed text and model name must not appear.
	for _, s := range []string{said, "starred", "github.com", "Clicking", "Typing", "helium", "(demo)"} {
		if bytes.Contains(data, []byte(s)) {
			t.Errorf("trace holds %q", s)
		}
	}
	if !bytes.Contains(data, []byte(fmt.Sprintf(`"text_runes":%d`, len(said)))) {
		t.Errorf("trace lacks the request size: %s", data)
	}
}

const traceSecret = "SECRET path /home/u/.ssh"

func TestTraceOfKeepsOnlyAllowlistedFields(t *testing.T) {
	allowed := true
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	step := &core.Step{ID: "toolu_01", Tool: "click", Title: traceSecret, Detail: traceSecret, Status: core.StepFailed,
		Error: traceSecret, Start: now, End: now.Add(1500 * time.Millisecond)}
	events := []core.Event{
		{Kind: core.EvState, State: core.StateError, Text: traceSecret},
		{Kind: core.EvUserMessage, Text: traceSecret},
		{Kind: core.EvAssistantMessage, Text: traceSecret},
		{Kind: core.EvStepStarted, Step: step},
		{Kind: core.EvStepFinished, Step: step},
		{Kind: core.EvApprovalRequested, Approval: &core.Approval{ID: "ap-1", StepID: "toolu_01", Title: traceSecret, Detail: traceSecret, Risk: traceSecret, Expires: now}},
		{Kind: core.EvApprovalResolved, Approval: &core.Approval{ID: "ap-1", Title: traceSecret, Detail: traceSecret, Risk: traceSecret, Allowed: &allowed}},
		{Kind: core.EvNotice, Text: traceSecret},
		{Kind: core.EvError, Text: traceSecret},
		{Kind: core.EvTurnDone, Usage: &core.Usage{Duration: 2 * time.Second, Steps: 3, Model: traceSecret}},
		{Kind: core.EvConversationReset, Conversation: "c-123"},
		{Kind: core.EvHealth, Health: &core.Health{Claude: traceSecret, Hex: traceSecret, Takeover: traceSecret, Input: traceSecret, Capture: traceSecret, A11y: traceSecret, Browser: traceSecret}},
		{Kind: core.EvModels, Models: &core.ModelList{Agent: core.AgentCodex, Models: []core.ModelInfo{{ID: traceSecret, Name: traceSecret}}, Err: traceSecret}},
		{Kind: core.EvSettings, Text: traceSecret},
	}
	for _, ev := range events {
		ev.At, ev.Conversation, ev.Turn = now, "c-123", 2
		r, keep := traceOf(ev)
		if !keep {
			t.Errorf("%s dropped", ev.Kind)
			continue
		}
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte("SECRET")) {
			t.Errorf("%s record leaks text: %s", ev.Kind, b)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		checkTraceKeys(t, m, string(ev.Kind))
		if m["kind"] != string(ev.Kind) || m["conversation"] != "c-123" || m["turn"] != float64(2) {
			t.Errorf("%s record lost its header: %s", ev.Kind, b)
		}
	}

	r, _ := traceOf(core.Event{Kind: core.EvStepFinished, Step: step})
	if r.Step == nil {
		t.Fatal("no step in the step record")
	}
	if r.Step.ID != "toolu_01" || r.Step.Tool != "click" || r.Step.Status != "failed" || !r.Step.Failed || r.Step.DurationMS != 1500 {
		t.Errorf("step record %+v", *r.Step)
	}
	r, _ = traceOf(core.Event{Kind: core.EvUserMessage, Text: "olá ✓"})
	if r.TextRunes != 5 {
		t.Errorf("text_runes = %d, want 5", r.TextRunes)
	}
	r, _ = traceOf(core.Event{Kind: core.EvHealth, Health: &core.Health{Hex: "Hex isn't running"}})
	if h := r.Health; h == nil || !h.Agent || h.Hex || !h.Browser {
		t.Errorf("health record %+v", h)
	}
}

// The model name is whatever the agent CLI printed. A token-shaped value that traceToken would
// let through must still never reach the trace.
func TestTraceOmitsAgentReportedModel(t *testing.T) {
	const sentinel = "sk-ant-api03-SENTINEL0123456789abcdef"
	if traceToken(sentinel) != sentinel {
		t.Fatal("the sentinel must pass traceToken to prove the field itself is left out")
	}
	r, keep := traceOf(core.Event{Kind: core.EvTurnDone, Usage: &core.Usage{Duration: time.Second, Steps: 2, Model: sentinel}})
	if !keep || r.Usage == nil || r.Usage.Steps != 2 || r.Usage.DurationMS != 1000 {
		t.Fatalf("turn_done record %+v", r)
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte("SENTINEL")) {
		t.Errorf("record holds the model name: %s", b)
	}
}

func TestTraceOfDropsNoisyAndUnknownKinds(t *testing.T) {
	for _, k := range []core.EventKind{core.EvLevel, core.EvPartial, core.EvAssistantDelta, "future_kind", ""} {
		if r, keep := traceOf(core.Event{Kind: k, Text: traceSecret, Level: 0.5}); keep {
			t.Errorf("%q kept as %+v", k, r)
		}
	}
}

func TestTraceOfRedactsUntrustedIdentifiers(t *testing.T) {
	long := strings.Repeat("a", traceTokenMax+1)
	r, _ := traceOf(core.Event{Kind: core.EvStepStarted, Conversation: "c 1", Step: &core.Step{
		ID: long, Tool: "rm -rf ~", Status: "exploded"}})
	if r.Step == nil {
		t.Fatal("no step in the step record")
	}
	if r.Conversation != "redacted" || r.Step.ID != "redacted" || r.Step.Tool != "redacted" || r.Step.Status != "other" {
		t.Errorf("record %+v step %+v", r, *r.Step)
	}
	r, _ = traceOf(core.Event{Kind: core.EvState, State: "unheard-of"})
	if r.State != "other" {
		t.Errorf("state %q", r.State)
	}
	r, _ = traceOf(core.Event{Kind: core.EvModels, Models: &core.ModelList{Agent: "custom agent"}})
	if r.Models == nil || r.Models.Agent != "other" {
		t.Errorf("models %+v", r.Models)
	}
	for in, want := range map[string]string{
		"": "", "mcp__fazai__click": "mcp__fazai__click", "step-1-0": "step-1-0", "toolu_01.x+[2]": "toolu_01.x+[2]",
		"anthropic/claude-sonnet-5-5": "redacted", "https:x": "redacted", "me@example.com": "redacted",
		"a b": "redacted", "é": "redacted", `C:\x`: "redacted", "x\x00": "redacted",
		strings.Repeat("b", traceTokenMax): strings.Repeat("b", traceTokenMax),
	} {
		if got := traceToken(in); got != want {
			t.Errorf("traceToken(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTraceSameSecondRunsGetOwnFiles(t *testing.T) {
	dir := traceFixtureDir(t)
	now := time.Date(2026, 12, 21, 9, 8, 7, 0, time.Local)
	var names []string
	for i := range 3 {
		f, err := createTrace(dir, now)
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if _, err := fmt.Fprintf(f, "run %d\n", i); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		names = append(names, filepath.Base(f.Name()))
	}
	want := []string{"fazai-trace-20261221-090807.jsonl", "fazai-trace-20261221-090807-2.jsonl", "fazai-trace-20261221-090807-3.jsonl"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("names %v, want %v", names, want)
	}
	for i, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil || string(b) != fmt.Sprintf("run %d\n", i) {
			t.Errorf("%s holds %q (%v): a run reused another's file", n, b, err)
		}
	}
}

func TestTraceGivesUpAfterNameTries(t *testing.T) {
	dir := traceFixtureDir(t)
	now := time.Date(2026, 12, 21, 9, 8, 7, 0, time.Local)
	for range traceNameTries {
		f, err := createTrace(dir, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if f, err := createTrace(dir, now); err == nil {
		t.Errorf("created %s past the name limit", f.Name())
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != traceNameTries {
		t.Errorf("trace folder holds %d files, want %d", len(entries), traceNameTries)
	}
}

// testSink is a trace file whose writes can be held or failed.
type testSink struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	block    chan struct{} // when set, Write waits for it to close
	blocked  chan struct{} // signalled when a Write starts waiting
	failedW  chan struct{} // when set, signalled after a Write returned writeErr
	writeErr error
	syncErr  error
	closeErr error
	syncs    int
	closes   int

	releaseOnce sync.Once
}

// newBlockingSink holds every Write until release; cleanup releases it so no writer goroutine
// outlives a failed test.
func newBlockingSink(t *testing.T) *testSink {
	s := &testSink{block: make(chan struct{}), blocked: make(chan struct{}, 1)}
	t.Cleanup(s.release)
	return s
}

func (s *testSink) release() { s.releaseOnce.Do(func() { close(s.block) }) }

// waitBlocked waits, bounded, for a Write to be held.
func (s *testSink) waitBlocked(t *testing.T) {
	t.Helper()
	select {
	case <-s.blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("the writer never reached the disk")
	}
}

func (s *testSink) Write(p []byte) (int, error) {
	if s.block != nil {
		select {
		case s.blocked <- struct{}{}:
		default:
		}
		<-s.block
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writeErr != nil {
		if s.failedW != nil {
			select {
			case s.failedW <- struct{}{}:
			default:
			}
		}
		return 0, s.writeErr
	}
	return s.buf.Write(p)
}

func (s *testSink) Sync() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.syncs++
	return s.syncErr
}

func (s *testSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closes++
	return s.closeErr
}

func (s *testSink) snapshot() (data []byte, syncs, closes int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.buf.Bytes()), s.syncs, s.closes
}

func turnEvent(i int) core.Event {
	return core.Event{Kind: core.EvTurnDone, Turn: i, At: time.Now(), Usage: &core.Usage{Steps: i}}
}

type unsubCounter struct{ n atomic.Int32 }

func (u *unsubCounter) unsub() { u.n.Add(1) }

func TestTracerKeepsEventsBufferedAtStop(t *testing.T) {
	sink := &testSink{}
	ch := make(chan core.Event, 8)
	for i := range 5 {
		ch <- turnEvent(i + 1)
	}
	var u unsubCounter
	tr := newTracer(sink, ch, u.unsub, 5*time.Second)
	if err := tr.stop(); err != nil {
		t.Fatal(err)
	}
	data, syncs, closes := sink.snapshot()
	if n := traceKinds(readTrace(t, data))["turn_done"]; n != 5 {
		t.Errorf("wrote %d of the 5 events already in the subscription:\n%s", n, data)
	}
	if syncs != 1 || closes != 1 || u.n.Load() != 1 {
		t.Errorf("syncs %d, closes %d, unsubscribes %d; want 1 each", syncs, closes, u.n.Load())
	}
	if err := tr.stop(); err != nil {
		t.Errorf("second stop: %v", err)
	}
	if _, _, closes := sink.snapshot(); closes != 1 || u.n.Load() != 1 {
		t.Errorf("second stop closed or unsubscribed again")
	}
}

func TestTracerEndsWhenSubscriptionCloses(t *testing.T) {
	sink := &testSink{}
	ch := make(chan core.Event, 2)
	ch <- turnEvent(1)
	close(ch)
	var u unsubCounter
	tr := newTracer(sink, ch, u.unsub, 5*time.Second)
	select {
	case <-tr.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the tracer did not finish after its subscription closed")
	}
	data, syncs, closes := sink.snapshot()
	if n := traceKinds(readTrace(t, data))["turn_done"]; n != 1 || syncs != 1 || closes != 1 {
		t.Errorf("records %d, syncs %d, closes %d; want 1 each", n, syncs, closes)
	}
	if err := tr.stop(); err != nil {
		t.Errorf("stop after close: %v", err)
	}
	if u.n.Load() != 1 {
		t.Errorf("unsubscribed %d times", u.n.Load())
	}
}

func TestTracerDropsAndCountsWhenDiskIsSlow(t *testing.T) {
	sink := newBlockingSink(t)
	var u unsubCounter
	tr := newTracer(sink, make(chan core.Event), u.unsub, 5*time.Second)
	tr.add(turnEvent(0))
	sink.waitBlocked(t) // the writer holds record 0 and waits on the disk
	const extra = 7
	for i := range traceQueue + extra {
		tr.add(turnEvent(i + 1))
	}
	sink.release()
	if err := tr.stop(); err != nil {
		t.Fatal(err)
	}
	data, _, _ := sink.snapshot()
	lines := readTrace(t, data)
	if len(lines) == 0 {
		t.Fatal("nothing written")
	}
	if n := traceKinds(lines)["turn_done"]; n != 1+traceQueue {
		t.Errorf("wrote %d records, want %d", n, 1+traceQueue)
	}
	last := lines[len(lines)-1]
	if last["kind"] != traceDropped || last["dropped"] != float64(extra) {
		t.Errorf("last line %v, want a %s marker counting %d", last, traceDropped, extra)
	}
}

func TestTracerWriteFailureIsReportedWithCount(t *testing.T) {
	sink := &testSink{writeErr: errors.New("disk full"), failedW: make(chan struct{}, 1)}
	var u unsubCounter
	tr := newTracer(sink, make(chan core.Event), u.unsub, 5*time.Second)
	tr.add(turnEvent(1))
	tr.add(turnEvent(2))
	select {
	case <-sink.failedW:
	case <-time.After(5 * time.Second):
		t.Fatal("the writer never tried the disk")
	}
	// Whether these land in the queue or the dropped count, the failed writer counts them lost.
	tr.add(turnEvent(3))
	tr.add(turnEvent(4))
	tr.add(core.Event{Kind: core.EvLevel}) // not traced, so not lost
	err := tr.stop()
	if err == nil || !strings.Contains(err.Error(), "disk full") || !strings.Contains(err.Error(), "(4 records not written)") {
		t.Fatalf("stop = %v, want disk full with 4 records not written", err)
	}
	if _, syncs, closes := sink.snapshot(); syncs != 0 || closes != 1 {
		t.Errorf("syncs %d, closes %d; want 0 and 1", syncs, closes)
	}
}

func TestTracerReportsSyncAndCloseErrors(t *testing.T) {
	sink := &testSink{syncErr: errors.New("sync failed"), closeErr: errors.New("close failed")}
	var u unsubCounter
	tr := newTracer(sink, make(chan core.Event), u.unsub, 5*time.Second)
	tr.add(turnEvent(1))
	err := tr.stop()
	if err == nil || !strings.Contains(err.Error(), "sync failed") || !strings.Contains(err.Error(), "close failed") {
		t.Fatalf("stop = %v, want both the sync and the close error", err)
	}
}

func TestTracerStopIsBoundedWhenDiskHangs(t *testing.T) {
	sink := newBlockingSink(t)
	var u unsubCounter
	tr := newTracer(sink, make(chan core.Event), u.unsub, 20*time.Millisecond)
	tr.add(turnEvent(1))
	sink.waitBlocked(t)
	start := time.Now()
	err := tr.stop()
	if err == nil || !strings.Contains(err.Error(), "not written within") {
		t.Errorf("stop = %v, want a timeout", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("stop took %s", d)
	}
	if u.n.Load() != 1 {
		t.Errorf("unsubscribed %d times", u.n.Load())
	}
	sink.release() // let the writer finish so no goroutine outlives the test
	select {
	case <-tr.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the writer did not finish once the disk answered")
	}
	if _, _, closes := sink.snapshot(); closes != 1 {
		t.Errorf("closes %d, want 1", closes)
	}
	if err2 := tr.stop(); err == nil || err2 == nil || err2.Error() != err.Error() {
		t.Errorf("second stop = %v, want the first result %v", err2, err)
	}
}
