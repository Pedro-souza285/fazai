package orchestrator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
)

type modelReply struct {
	models []core.ModelInfo
	err    error
}

type modelCall struct {
	kind  core.AgentKind
	ctx   context.Context
	reply chan modelReply
}

// fakeModelLister hands every CLI query to the test. Its reply channel is buffered, so a test
// can answer even after the query context ended; stop abandons anything a failed test left gated.
type fakeModelLister struct {
	calls     chan modelCall
	count     atomic.Int32
	ignoreCtx bool // answer after cancellation, as a noncooperative CLI query can
	abandon   chan struct{}
	stopOnce  sync.Once
}

func newFakeModelLister() *fakeModelLister {
	return &fakeModelLister{calls: make(chan modelCall, 16), abandon: make(chan struct{})}
}

func (f *fakeModelLister) stop() { f.stopOnce.Do(func() { close(f.abandon) }) }

func (f *fakeModelLister) list(ctx context.Context, kind core.AgentKind) ([]core.ModelInfo, error) {
	f.count.Add(1)
	call := modelCall{kind: kind, ctx: ctx, reply: make(chan modelReply, 1)}
	f.calls <- call
	if f.ignoreCtx {
		select {
		case r := <-call.reply:
			return r.models, r.err
		case <-f.abandon:
			return nil, errors.New("fake model query abandoned")
		}
	}
	select {
	case r := <-call.reply:
		return r.models, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-f.abandon:
		return nil, errors.New("fake model query abandoned")
	}
}

func (f *fakeModelLister) next(t *testing.T, kind core.AgentKind) modelCall {
	t.Helper()
	select {
	case call := <-f.calls:
		if call.kind != kind {
			t.Fatalf("model query kind %q, want %q", call.kind, kind)
		}
		return call
	case <-time.After(waitFor):
		t.Fatalf("no model query for %q", kind)
	}
	return modelCall{}
}

func (f *fakeModelLister) none(t *testing.T) {
	t.Helper()
	select {
	case call := <-f.calls:
		t.Fatalf("unexpected model query for %q", call.kind)
	case <-time.After(30 * time.Millisecond):
	}
}

func withModelLister(f *fakeModelLister) option {
	return func(h *harness, d *Dependencies, _ *core.Settings) {
		d.ListModels = f.list
		h.t.Cleanup(f.stop)
	}
}

// newModelController builds a minimal controller whose parent context the test controls. The
// harness always uses context.Background, which cannot exercise base cancellation without Close.
func newModelController(t *testing.T, ctx context.Context, fm *fakeModelLister) *Controller {
	t.Helper()
	unused := errors.New("unused in model tests")
	deps := Dependencies{
		NewAgent:   func(context.Context, agent.Options) (AgentSession, error) { return nil, unused },
		StartVoice: func(context.Context, string) (Dictation, error) { return nil, unused },
		Tools:      newFakeTools(),
		ListModels: fm.list,
		Timing:     Timing{TakeoverStale: time.Hour, CleanupTimeout: time.Second, CloseTimeout: 2 * time.Second},
	}
	c, err := New(ctx, deps, core.DefaultSettings())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		fm.stop()
		if err := c.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return c
}

func (h *harness) nextModelList() core.ModelList {
	h.t.Helper()
	ev := h.untilKind(core.EvModels)
	if ev.Models == nil {
		h.t.Fatal("EvModels without a model list")
	}
	return *ev.Models
}

func (h *harness) noModelEvent(d time.Duration) {
	h.t.Helper()
	for _, e := range h.quiet(d) {
		if e.Kind == core.EvModels {
			h.t.Fatalf("unexpected EvModels %+v", e.Models)
		}
	}
}

func wantModels(list core.ModelList, kind core.AgentKind, models ...core.ModelInfo) error {
	if list.Agent != kind {
		return errors.New("wrong agent")
	}
	if list.Err != "" {
		return errors.New(list.Err)
	}
	if len(list.Models) != len(models) {
		return errors.New("wrong model count")
	}
	for i := range models {
		if list.Models[i] != models[i] {
			return errors.New("wrong model")
		}
	}
	return nil
}

func TestListModelsReturnsBeforeGatedFetch(t *testing.T) {
	fm := newFakeModelLister()
	h := newHarness(t, withModelLister(fm))

	done := make(chan struct{})
	go func() {
		h.c.ListModels(core.AgentClaude)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(waitFor):
		t.Fatal("ListModels blocked on the model query")
	}
	call := fm.next(t, core.AgentClaude)
	h.noModelEvent(30 * time.Millisecond)

	want := []core.ModelInfo{{ID: "opus", Name: "Opus", Default: true}, {ID: "sonnet", Name: "Sonnet"}}
	call.reply <- modelReply{models: want}
	got := h.nextModelList()
	if err := wantModels(got, core.AgentClaude, want...); err != nil {
		t.Fatalf("model answer: %v (%+v)", err, got)
	}
}

func TestListModelsOverlappingSameKindFetchOnce(t *testing.T) {
	fm := newFakeModelLister()
	h := newHarness(t, withModelLister(fm))

	h.c.ListModels(core.AgentClaude)
	call := fm.next(t, core.AgentClaude)
	h.c.ListModels("") // the canonical Claude kind shares the in-flight query
	fm.none(t)

	models := []core.ModelInfo{{ID: "opus", Name: "Opus", Default: true}}
	call.reply <- modelReply{models: models}
	first := h.nextModelList()
	if err := wantModels(first, core.AgentClaude, models...); err != nil {
		t.Fatalf("first model answer: %v (%+v)", err, first)
	}
	first.Models[0].ID = "mutated-first-answer"
	second := h.nextModelList()
	if err := wantModels(second, core.AgentClaude, models...); err != nil {
		t.Fatalf("second model answer: %v (%+v)", err, second)
	}
	if n := fm.count.Load(); n != 1 {
		t.Fatalf("model queries %d, want 1", n)
	}
}

func TestListModelsDifferentKindsIndependent(t *testing.T) {
	fm := newFakeModelLister()
	h := newHarness(t, withModelLister(fm))

	h.c.ListModels(core.AgentClaude)
	claude := fm.next(t, core.AgentClaude)
	h.c.ListModels(core.AgentCodex)
	codex := fm.next(t, core.AgentCodex)
	if n := fm.count.Load(); n != 2 {
		t.Fatalf("model queries %d, want 2", n)
	}

	codexModels := []core.ModelInfo{{ID: "gpt-vision", Name: "GPT Vision", Default: true}}
	codex.reply <- modelReply{models: codexModels}
	got := h.nextModelList()
	if err := wantModels(got, core.AgentCodex, codexModels...); err != nil {
		t.Fatalf("codex answer: %v (%+v)", err, got)
	}
	h.noModelEvent(30 * time.Millisecond) // Claude is still gated and independent.

	claudeModels := []core.ModelInfo{{ID: "opus", Name: "Opus", Default: true}}
	claude.reply <- modelReply{models: claudeModels}
	got = h.nextModelList()
	if err := wantModels(got, core.AgentClaude, claudeModels...); err != nil {
		t.Fatalf("claude answer: %v (%+v)", err, got)
	}
}

func TestModelsForCancelledWaiterDoesNotBreakAnother(t *testing.T) {
	fm := newFakeModelLister()
	h := newHarness(t, withModelLister(fm))

	type outcome struct {
		models []core.ModelInfo
		err    error
	}
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan outcome, 1)
	second := make(chan outcome, 1)
	go func() {
		models, err := h.c.modelsFor(ctx, core.AgentClaude)
		first <- outcome{models, err}
	}()
	call := fm.next(t, core.AgentClaude)
	go func() {
		models, err := h.c.modelsFor(context.Background(), core.AgentClaude)
		second <- outcome{models, err}
	}()

	cancel()
	select {
	case out := <-first:
		if !errors.Is(out.err, context.Canceled) {
			t.Fatalf("cancelled waiter error %v", out.err)
		}
	case <-time.After(waitFor):
		t.Fatal("cancelled waiter did not return")
	}
	fm.none(t) // still one shared query; the other waiter can use it

	want := []core.ModelInfo{{ID: "opus", Name: "Opus", Default: true}}
	call.reply <- modelReply{models: want}
	select {
	case out := <-second:
		if out.err != nil {
			t.Fatalf("second waiter: %v", out.err)
		}
		if len(out.models) != 1 || out.models[0] != want[0] {
			t.Fatalf("second waiter models %+v", out.models)
		}
	case <-time.After(waitFor):
		t.Fatal("second waiter did not return")
	}
}

func TestListModelsCacheTTLAndDefensiveCopies(t *testing.T) {
	fm := newFakeModelLister()
	clock := &clock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	h := newHarness(t, withModelLister(fm), withDeps(func(d *Dependencies) { d.Now = clock.now }))

	source := []core.ModelInfo{{ID: "opus", Name: "Opus", Default: true}, {ID: "sonnet", Name: "Sonnet"}}
	want := []core.ModelInfo{{ID: "opus", Name: "Opus", Default: true}, {ID: "sonnet", Name: "Sonnet"}}
	h.c.ListModels("")
	call := fm.next(t, core.AgentClaude)
	call.reply <- modelReply{models: source}
	first := h.nextModelList()
	if err := wantModels(first, core.AgentClaude, want...); err != nil {
		t.Fatalf("first answer: %v (%+v)", err, first)
	}

	// Neither the backend's slice nor a previous event's slice is shared with the cache.
	source[0].ID = "backend-mutated"
	first.Models[0].Name = "event-mutated"

	h.c.ListModels(core.AgentClaude)
	cached := h.nextModelList()
	fm.none(t)
	if err := wantModels(cached, core.AgentClaude, want...); err != nil {
		t.Fatalf("cached answer: %v (%+v)", err, cached)
	}

	clock.add(modelCacheTTL - time.Second)
	h.c.ListModels(core.AgentClaude)
	fresh := h.nextModelList()
	fm.none(t)
	if err := wantModels(fresh, core.AgentClaude, want...); err != nil {
		t.Fatalf("fresh cached answer: %v (%+v)", err, fresh)
	}

	clock.add(time.Second) // exactly at the TTL boundary: stale
	h.c.ListModels(core.AgentClaude)
	expired := fm.next(t, core.AgentClaude)
	replacement := []core.ModelInfo{{ID: "opus-4", Name: "Opus 4", Default: true}}
	expired.reply <- modelReply{models: replacement}
	got := h.nextModelList()
	if err := wantModels(got, core.AgentClaude, replacement...); err != nil {
		t.Fatalf("expired cache answer: %v (%+v)", err, got)
	}
	if n := fm.count.Load(); n != 2 {
		t.Fatalf("model queries %d, want 2", n)
	}
}

func TestModelsForCancelledContextsDoNotUseCache(t *testing.T) {
	fm := newFakeModelLister()
	parent, cancelParent := context.WithCancel(context.Background())
	c := newModelController(t, parent, fm)

	type outcome struct {
		models []core.ModelInfo
		err    error
	}
	out := make(chan outcome, 1)
	go func() {
		models, err := c.modelsFor(context.Background(), core.AgentClaude)
		out <- outcome{models, err}
	}()
	call := fm.next(t, core.AgentClaude)
	want := []core.ModelInfo{{ID: "opus", Name: "Opus", Default: true}}
	call.reply <- modelReply{models: want}
	select {
	case got := <-out:
		if got.err != nil || len(got.models) != 1 {
			t.Fatalf("initial modelsFor %+v", got)
		}
	case <-time.After(waitFor):
		t.Fatal("initial modelsFor did not return")
	}
	c.mu.Lock()
	_, cached := c.modelCache[core.AgentClaude]
	c.mu.Unlock()
	if !cached {
		t.Fatal("successful query was not cached")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.modelsFor(ctx, core.AgentClaude); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller cache lookup error %v", err)
	}
	cancelParent()
	if _, err := c.modelsFor(context.Background(), core.AgentClaude); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled base cache lookup error %v", err)
	}
	if n := fm.count.Load(); n != 1 {
		t.Fatalf("model queries %d, want 1", n)
	}
}

func TestModelFetchSuccessAfterBaseCancelIsNotCached(t *testing.T) {
	fm := newFakeModelLister()
	fm.ignoreCtx = true
	parent, cancelParent := context.WithCancel(context.Background())
	c := newModelController(t, parent, fm)

	waiter := make(chan error, 1)
	go func() {
		_, err := c.modelsFor(context.Background(), core.AgentClaude)
		waiter <- err
	}()
	call := fm.next(t, core.AgentClaude)
	cancelParent()
	select {
	case err := <-waiter:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter error %v", err)
		}
	case <-time.After(waitFor):
		t.Fatal("waiter did not respect base cancellation")
	}

	// The query itself answers only after base cancellation. Its success is not reusable.
	call.reply <- modelReply{models: []core.ModelInfo{{ID: "late", Name: "Late"}}}
	eventually(t, "late model query finished", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, running := c.modelFetches[core.AgentClaude]
		return !running
	})
	c.mu.Lock()
	_, cached := c.modelCache[core.AgentClaude]
	c.mu.Unlock()
	if cached {
		t.Fatal("late success was cached after base cancellation")
	}
}

func TestListModelsErrorSanitizedAndRetried(t *testing.T) {
	fm := newFakeModelLister()
	h := newHarness(t, withModelLister(fm))

	raw := "catalog failed\nwith sk-ant-api03-abcDEF_123 and\x00 control " + strings.Repeat("tail ", 80)
	h.c.ListModels(core.AgentClaude)
	call := fm.next(t, core.AgentClaude)
	call.reply <- modelReply{err: errors.New(raw)}
	got := h.nextModelList()
	if got.Agent != core.AgentClaude || len(got.Models) != 0 || got.Err == "" {
		t.Fatalf("error answer %+v", got)
	}
	for _, bad := range []string{"sk-ant", "\n", "\x00"} {
		if strings.Contains(got.Err, bad) {
			t.Fatalf("error answer leaked %q: %q", bad, got.Err)
		}
	}
	prefix := "Couldn't read Claude's models: "
	if !strings.HasPrefix(got.Err, prefix) {
		t.Fatalf("error answer %q, want prefix %q", got.Err, prefix)
	}
	if utf8.RuneCountInString(got.Err) > utf8.RuneCountInString(prefix)+modelErrorRunes {
		t.Fatalf("error answer too long (%d runes): %q", utf8.RuneCountInString(got.Err), got.Err)
	}

	// Failures are not cached: the next request retries the backend.
	h.c.ListModels(core.AgentClaude)
	retry := fm.next(t, core.AgentClaude)
	models := []core.ModelInfo{{ID: "opus", Name: "Opus", Default: true}}
	retry.reply <- modelReply{models: models}
	got = h.nextModelList()
	if err := wantModels(got, core.AgentClaude, models...); err != nil {
		t.Fatalf("retry answer: %v (%+v)", err, got)
	}
	if n := fm.count.Load(); n != 2 {
		t.Fatalf("model queries %d, want 2", n)
	}
}

func TestListModelsUnknownKindNeverFallsBack(t *testing.T) {
	fm := newFakeModelLister()
	h := newHarness(t, withModelLister(fm))

	h.c.ListModels(core.AgentKind("mystery"))
	got := h.nextModelList()
	fm.none(t)
	if got.Agent != core.AgentKind("mystery") {
		t.Fatalf("agent %q, want the unknown kind rather than a Claude fallback", got.Agent)
	}
	if got.Err != `Unknown agent "mystery"` || len(got.Models) != 0 {
		t.Fatalf("unknown agent answer %+v", got)
	}
}

func TestModelErrUnknownKindSanitized(t *testing.T) {
	kind := core.AgentKind("bad\n\x01kind " + strings.Repeat("x ", 100))
	got := modelErrText(kind, unknownModelAgentError{kind: kind})
	for _, bad := range []string{"\n", "\x01"} {
		if strings.Contains(got, bad) {
			t.Fatalf("unknown agent error contains %q: %q", bad, got)
		}
	}
	if !strings.HasSuffix(got, "…\"") {
		t.Fatalf("long unknown agent was not bounded: %q", got)
	}
}

func TestListModelsWithoutDependencyUnavailable(t *testing.T) {
	h := newHarness(t)

	h.c.ListModels(core.AgentOpenCode)
	got := h.nextModelList()
	if got.Agent != core.AgentOpenCode || got.Err != "Listing models isn't available" || len(got.Models) != 0 {
		t.Fatalf("unavailable answer %+v", got)
	}
}

func TestListModelsCloseCancelsFetchAndSuppressesEvent(t *testing.T) {
	fm := newFakeModelLister()
	h := newHarness(t, withModelLister(fm))

	h.c.ListModels(core.AgentClaude)
	call := fm.next(t, core.AgentClaude)
	if err := h.c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := call.ctx.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("query context error %v, want cancelled", err)
	}
	h.noModelEvent(50 * time.Millisecond)
}
