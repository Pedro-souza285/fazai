package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/tools"
)

const staleModelNotice = `The model "openai/gpt-vision" isn't available; using Claude's default model`
const openCodeStaleModel = "providera/stale#fast"
const openCodeStaleNotice = `The model "providera/stale#fast" isn't available; trying another image-capable OpenCode model`

func requireOpenCodeFallbackOptions(t *testing.T, opts agent.Options, requested string) {
	t.Helper()
	if opts.Kind != core.AgentOpenCode || opts.Model != "" || opts.OpenCodeFallbackFrom != requested {
		t.Fatalf("OpenCode fallback factory options %+v, want empty model with fallback source %q", opts, requested)
	}
}

func invalidModelErr() error {
	return fmt.Errorf("the CLI rejected the model: %w", agent.ErrModelUnavailable)
}

func countEvent(evs []core.Event, kind core.EventKind) int {
	n := 0
	for _, e := range evs {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

func messageRoles(c *Controller) string {
	var roles []string
	for _, m := range c.Status().Conversation.Messages {
		roles = append(roles, string(m.Role))
	}
	return strings.Join(roles, ",")
}

func TestInvalidModelFirstTurnFallsBackToDefault(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "openai/gpt-vision" }))
	h.c.Submit("one")
	firstOpts := h.nextAgentOptions()
	a := h.nextAgent()
	ft := h.nextTurn(a)
	if firstOpts.Model != "openai/gpt-vision" || a.opts.SessionCapability != firstOpts.SessionCapability {
		t.Fatalf("first factory options %+v", firstOpts)
	}

	h.finish(ft, agent.Result{}, invalidModelErr())
	early := h.until(func(e core.Event) bool { return e.Kind == core.EvNotice })
	if got := early[len(early)-1].Text; got != staleModelNotice {
		t.Fatalf("fallback notice %q, want %q", got, staleModelNotice)
	}
	secondOpts := h.nextAgentOptions()
	b := h.nextAgent()
	if secondOpts.Model != "" || secondOpts.SessionCapability == firstOpts.SessionCapability {
		t.Fatalf("fallback factory options %+v", secondOpts)
	}
	ft2 := h.nextTurn(b)
	if ft2.text != "one" {
		t.Fatalf("fallback turn %q, want the same user message", ft2.text)
	}
	h.emit(ft2, agent.AssistantText{ID: "m", Text: "done"})
	h.finish(ft2, agent.Result{Model: "default"}, nil)
	rest := h.untilState(core.StateDone)
	evs := append(early, rest...)

	want := "user_message state:thinking notice assistant_message turn_done state:done"
	if got := seq(evs); got != want {
		t.Fatalf("events\n got %s\nwant %s", got, want)
	}
	if countEvent(evs, core.EvUserMessage) != 1 || countEvent(evs, core.EvError) != 0 {
		t.Fatalf("user/error event counts in %s", seq(evs))
	}
	if got := messageRoles(h.c); got != "user,assistant" {
		t.Fatalf("history roles %s", got)
	}
	if r := h.result(h.call(a, "r1", "screenshot")); r.err != ErrUnauthorized {
		t.Fatalf("old capability after fallback: %+v", r)
	}
	eventually(t, "old process closed", func() bool { return a.closes.Load() > 0 })
	h.wantEffects()
}

func TestInvalidModelFactoryErrorFallsBackToDefault(t *testing.T) {
	h := newHarness(t,
		withSettings(func(s *core.Settings) { s.Model = "openai/gpt-vision" }),
		withAgentStartErrors(invalidModelErr()),
	)
	h.c.Submit("one")
	firstOpts := h.nextAgentOptions()
	if firstOpts.Model != "openai/gpt-vision" {
		t.Fatalf("first factory model %q", firstOpts.Model)
	}
	notice := h.untilKind(core.EvNotice)
	if notice.Text != staleModelNotice {
		t.Fatalf("notice %q, want %q", notice.Text, staleModelNotice)
	}
	secondOpts := h.nextAgentOptions()
	if secondOpts.Model != "" || secondOpts.SessionCapability == firstOpts.SessionCapability {
		t.Fatalf("fallback factory options %+v", secondOpts)
	}
	b := h.nextAgent()
	ft := h.nextTurn(b)
	h.emit(ft, agent.AssistantText{ID: "m", Text: "done"})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
	if got := messageRoles(h.c); got != "user,assistant" {
		t.Fatalf("history roles %s", got)
	}
}

func TestInvalidModelFallbackPreservesContinuity(t *testing.T) {
	h := newHarness(t)
	first := h.runTurn(nil, "one", "first")
	h.nextAgentOptions() // drain the initial factory record
	set := h.c.Settings()
	set.Model = "stale-sonnet"
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}

	h.c.Submit("two")
	staleOpts := h.nextAgentOptions()
	stale := h.nextAgent()
	if stale == first || staleOpts.Model != "stale-sonnet" {
		t.Fatalf("stale session options %+v", staleOpts)
	}
	ft := h.nextTurn(stale)
	h.finish(ft, agent.Result{}, invalidModelErr())
	h.untilKind(core.EvNotice)
	fallbackOpts := h.nextAgentOptions()
	fallback := h.nextAgent()
	if fallbackOpts.Model != "" {
		t.Fatalf("fallback model %q", fallbackOpts.Model)
	}
	if !reflect.DeepEqual(fallbackOpts.Continuity, staleOpts.Continuity) {
		t.Fatalf("continuity\n got %+v\nwant %+v", fallbackOpts.Continuity, staleOpts.Continuity)
	}
	if len(fallbackOpts.Continuity) != 2 || fallbackOpts.Continuity[0].Text != "one" || fallbackOpts.Continuity[1].Text != "first" {
		t.Fatalf("continuity %+v", fallbackOpts.Continuity)
	}
	if ft := h.nextTurn(fallback); ft.text != "two" {
		t.Fatalf("fallback turn %q", ft.text)
	}
}

func TestWarmDefaultProcessIsReusedAfterModelFallback(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
	h.c.Submit("one")
	h.nextAgentOptions()
	a := h.nextAgent()
	h.finish(h.nextTurn(a), agent.Result{}, invalidModelErr())
	h.untilKind(core.EvNotice)
	h.nextAgentOptions()
	b := h.nextAgent()
	ft := h.nextTurn(b)
	h.emit(ft, agent.AssistantText{ID: "m", Text: "first"})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)

	h.runTurn(b, "two", "second")
	h.noAgent()
}

func TestOpenCodeInvalidModelFallbackPassesRejectedModel(t *testing.T) {
	h := newHarness(t,
		withSettings(func(s *core.Settings) {
			s.Agent = core.AgentOpenCode
			s.Model = openCodeStaleModel
		}),
		withDeps(func(d *Dependencies) { d.Agent.OpenCodeFallbackFrom = "injected-template-state" }),
	)
	h.c.Submit("one")
	firstOpts := h.nextAgentOptions()
	if firstOpts.Kind != core.AgentOpenCode || firstOpts.Model != openCodeStaleModel || firstOpts.OpenCodeFallbackFrom != "" {
		t.Fatalf("first OpenCode factory options %+v", firstOpts)
	}
	a := h.nextAgent()
	ft := h.nextTurn(a)
	h.finish(ft, agent.Result{}, invalidModelErr())

	early := h.until(func(e core.Event) bool { return e.Kind == core.EvNotice })
	if got := early[len(early)-1].Text; got != openCodeStaleNotice {
		t.Fatalf("OpenCode fallback notice %q, want %q", got, openCodeStaleNotice)
	}
	secondOpts := h.nextAgentOptions()
	requireOpenCodeFallbackOptions(t, secondOpts, openCodeStaleModel)
	b := h.nextAgent()
	ft2 := h.nextTurn(b)
	if ft2.text != "one" {
		t.Fatalf("fallback turn %q, want the same user message", ft2.text)
	}
	h.emit(ft2, agent.ModelFallback{Requested: openCodeStaleModel, Effective: "providerb/vision"})
	h.emit(ft2, agent.AssistantText{ID: "m", Text: "done"})
	h.finish(ft2, agent.Result{Model: "providerb/vision"}, nil)
	rest := h.untilState(core.StateDone)
	evs := append(early, rest...)
	if countEvent(evs, core.EvNotice) != 1 || countEvent(evs, core.EvUserMessage) != 1 || countEvent(evs, core.EvError) != 0 {
		t.Fatalf("fallback event counts in %s", seq(evs))
	}
	if got := messageRoles(h.c); got != "user,assistant" {
		t.Fatalf("history roles %s", got)
	}
	h.noTurn(b, 30*time.Millisecond)
}

func TestOpenCodeStartupFactoryFallbackStopsWithoutVisionAlternative(t *testing.T) {
	h := newHarness(t,
		withSettings(func(s *core.Settings) {
			s.Agent = core.AgentOpenCode
			s.Model = openCodeStaleModel
		}),
		withAgentStartErrors(
			invalidModelErr(),
			errors.New("No OpenCode model with image input is available"),
		),
	)
	h.c.Submit("one")
	firstOpts := h.nextAgentOptions()
	if firstOpts.Kind != core.AgentOpenCode || firstOpts.Model != openCodeStaleModel || firstOpts.OpenCodeFallbackFrom != "" {
		t.Fatalf("first OpenCode factory options %+v", firstOpts)
	}

	early := h.until(func(e core.Event) bool { return e.Kind == core.EvNotice })
	if got := early[len(early)-1].Text; got != openCodeStaleNotice {
		t.Fatalf("OpenCode fallback notice %q, want %q", got, openCodeStaleNotice)
	}
	secondOpts := h.nextAgentOptions()
	requireOpenCodeFallbackOptions(t, secondOpts, openCodeStaleModel)
	rest := h.untilState(core.StateError)
	evs := append(early, rest...)
	if countEvent(evs, core.EvNotice) != 1 || countEvent(evs, core.EvError) != 1 {
		t.Fatalf("fallback factory failure event counts in %s", seq(evs))
	}
	select {
	case o := <-h.agentOpts:
		t.Fatalf("missing vision alternative started a third factory: %+v", o)
	case <-time.After(30 * time.Millisecond):
	}
	h.noAgent()
	if got := messageRoles(h.c); got != "user" {
		t.Fatalf("history roles %s", got)
	}
}

func TestOpenCodeFallbackWarmReuseAndReplacementKeepRejectedModel(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) {
		s.Agent = core.AgentOpenCode
		s.Model = openCodeStaleModel
	}))
	h.c.Submit("one")
	h.nextAgentOptions()
	a := h.nextAgent()
	h.finish(h.nextTurn(a), agent.Result{}, invalidModelErr())
	h.untilKind(core.EvNotice)
	fallbackOpts := h.nextAgentOptions()
	requireOpenCodeFallbackOptions(t, fallbackOpts, openCodeStaleModel)
	fallback := h.nextAgent()
	ft := h.nextTurn(fallback)
	h.emit(ft, agent.AssistantText{ID: "m", Text: "first"})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)

	h.runTurn(fallback, "two", "second")
	h.noAgent() // warm fallback reuse starts no factory

	if err := fallback.Close(); err != nil {
		t.Fatalf("close warm fallback: %v", err)
	}
	h.c.Submit("three")
	replacementOpts := h.nextAgentOptions()
	requireOpenCodeFallbackOptions(t, replacementOpts, openCodeStaleModel)
	replacement := h.nextAgent()
	if replacement == fallback {
		t.Fatal("spent fallback process was reused")
	}
	ft3 := h.nextTurn(replacement)
	if ft3.text != "three" {
		t.Fatalf("replacement turn %q, want %q", ft3.text, "three")
	}
	h.emit(ft3, agent.AssistantText{ID: "m3", Text: "third"})
	h.finish(ft3, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

func TestOpenCodeFallbackFromForgottenAfterReselection(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) {
		s.Agent = core.AgentOpenCode
		s.Model = openCodeStaleModel
	}))
	h.c.Submit("one")
	h.nextAgentOptions()
	a := h.nextAgent()
	h.finish(h.nextTurn(a), agent.Result{}, invalidModelErr())
	h.untilKind(core.EvNotice)
	h.nextAgentOptions()
	fallback := h.nextAgent()
	ft := h.nextTurn(fallback)
	h.emit(ft, agent.AssistantText{ID: "m", Text: "first"})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)

	set := h.c.Settings()
	set.Model = "providerb/other"
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	set.Model = openCodeStaleModel
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}

	h.c.Submit("two")
	retryOpts := h.nextAgentOptions()
	if retryOpts.Kind != core.AgentOpenCode || retryOpts.Model != openCodeStaleModel || retryOpts.OpenCodeFallbackFrom != "" {
		t.Fatalf("A-B-A reselection did not retry the explicit model without inherited fallback state: %+v", retryOpts)
	}
	retry := h.nextAgent()
	h.finish(h.nextTurn(retry), agent.Result{}, invalidModelErr())
	h.untilKind(core.EvNotice)
	secondFallbackOpts := h.nextAgentOptions()
	requireOpenCodeFallbackOptions(t, secondFallbackOpts, openCodeStaleModel)
	secondFallback := h.nextAgent()
	ft2 := h.nextTurn(secondFallback)
	if ft2.text != "two" {
		t.Fatalf("second fallback turn %q, want %q", ft2.text, "two")
	}
	h.emit(ft2, agent.AssistantText{ID: "m2", Text: "second"})
	h.finish(ft2, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

func TestOpenCodeEmptyModelFailureDoesNotFallback(t *testing.T) {
	h := newHarness(t,
		withSettings(func(s *core.Settings) { s.Agent = core.AgentOpenCode }),
		withDeps(func(d *Dependencies) { d.Agent.OpenCodeFallbackFrom = "injected-template-state" }),
	)
	h.c.Submit("one")
	opts := h.nextAgentOptions()
	if opts.Kind != core.AgentOpenCode || opts.Model != "" || opts.OpenCodeFallbackFrom != "" {
		t.Fatalf("empty OpenCode factory options %+v, want no inherited fallback source", opts)
	}
	a := h.nextAgent()
	h.finish(h.nextTurn(a), agent.Result{}, invalidModelErr())
	evs := h.untilState(core.StateError)
	if countEvent(evs, core.EvNotice) != 0 {
		t.Fatalf("empty OpenCode model produced a fallback notice in %s", seq(evs))
	}
	select {
	case o := <-h.agentOpts:
		t.Fatalf("empty OpenCode model started an unauthorized fallback factory: %+v", o)
	case <-time.After(30 * time.Millisecond):
	}
	h.noAgent()
}

func TestOpenCodeFallbackRefusedWithCancellationOrUnsafeCleanup(t *testing.T) {
	neverFactory := func(t *testing.T, h *harness) {
		t.Helper()
		select {
		case o := <-h.agentOpts:
			t.Fatalf("unsafe OpenCode failure started a fallback factory: %+v", o)
		case <-time.After(30 * time.Millisecond):
		}
		h.noAgent()
	}
	settings := withSettings(func(s *core.Settings) {
		s.Agent = core.AgentOpenCode
		s.Model = openCodeStaleModel
	})

	t.Run("cancel", func(t *testing.T) {
		h := newHarness(t, settings)
		h.c.Submit("one")
		h.nextAgentOptions()
		a := h.nextAgent()
		ft := h.nextTurn(a)
		h.c.Cancel()
		h.untilState(core.StateIdle)
		h.finish(ft, agent.Result{}, invalidModelErr())
		if q := h.quiet(40 * time.Millisecond); countEvent(q, core.EvNotice) != 0 {
			t.Fatalf("cancelled OpenCode turn produced a fallback notice in %s", seq(q))
		}
		neverFactory(t, h)
	})

	for _, tc := range []struct {
		name  string
		cause error
	}{
		{"context canceled", context.Canceled},
		{"deadline exceeded", context.DeadlineExceeded},
		{"group kill failure", &tools.GroupKillError{Err: errors.New("signal process group failed")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, settings)
			h.c.Submit("one")
			h.nextAgentOptions()
			a := h.nextAgent()
			h.finish(h.nextTurn(a), agent.Result{}, errors.Join(invalidModelErr(), tc.cause))
			evs := h.untilState(core.StateError)
			if countEvent(evs, core.EvNotice) != 0 {
				t.Fatalf("unsafe OpenCode failure produced a fallback notice in %s", seq(evs))
			}
			neverFactory(t, h)
			if got := messageRoles(h.c); got != "user" {
				t.Fatalf("history roles %s", got)
			}
		})
	}
}

func TestOpenCodeFallbackFromResetForOtherAgents(t *testing.T) {
	for _, kind := range []core.AgentKind{core.AgentClaude, core.AgentCodex} {
		t.Run(string(kind), func(t *testing.T) {
			h := newHarness(t,
				withSettings(func(s *core.Settings) {
					s.Agent = kind
					s.Model = "stale-model"
				}),
				withDeps(func(d *Dependencies) { d.Agent.OpenCodeFallbackFrom = "injected-template-state" }),
			)
			h.c.Submit("one")
			firstOpts := h.nextAgentOptions()
			if firstOpts.OpenCodeFallbackFrom != "" {
				t.Fatalf("first %s factory inherited OpenCode fallback state: %+v", kind, firstOpts)
			}
			a := h.nextAgent()
			h.finish(h.nextTurn(a), agent.Result{}, invalidModelErr())
			h.untilKind(core.EvNotice)
			fallbackOpts := h.nextAgentOptions()
			if fallbackOpts.Model != "" || fallbackOpts.OpenCodeFallbackFrom != "" {
				t.Fatalf("%s fallback factory inherited OpenCode fallback state: %+v", kind, fallbackOpts)
			}
			fallback := h.nextAgent()
			ft := h.nextTurn(fallback)
			h.emit(ft, agent.AssistantText{ID: "m", Text: "done"})
			h.finish(ft, agent.Result{}, nil)
			h.untilState(core.StateDone)
		})
	}
}

func TestInvalidModelFallbackHappensOnlyOnce(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
	h.c.Submit("one")
	h.nextAgentOptions()
	a := h.nextAgent()
	h.finish(h.nextTurn(a), agent.Result{}, invalidModelErr())
	h.untilKind(core.EvNotice)
	h.nextAgentOptions()
	b := h.nextAgent()
	if b.opts.Model != "" {
		t.Fatalf("fallback process model %q", b.opts.Model)
	}

	h.finish(h.nextTurn(b), agent.Result{}, invalidModelErr())
	evs := h.untilState(core.StateError)
	if countEvent(evs, core.EvNotice) != 0 {
		t.Fatalf("duplicate fallback notice in %s", seq(evs))
	}
	h.noAgent()
	if got := messageRoles(h.c); got != "user" {
		t.Fatalf("history roles %s", got)
	}
}

func TestInvalidModelFallbackRejectsUnrelatedOrDefaultFailures(t *testing.T) {
	t.Run("unrelated failure", func(t *testing.T) {
		h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
		h.c.Submit("one")
		h.nextAgentOptions()
		a := h.nextAgent()
		h.finish(h.nextTurn(a), agent.Result{}, errBoom)
		h.untilState(core.StateError)
		h.noAgent()
		if q := h.quiet(30 * time.Millisecond); countEvent(q, core.EvNotice) != 0 {
			t.Fatalf("unexpected notice in %s", seq(q))
		}
	})
	t.Run("default model", func(t *testing.T) {
		h := newHarness(t)
		h.c.Submit("one")
		h.nextAgentOptions()
		a := h.nextAgent()
		h.finish(h.nextTurn(a), agent.Result{}, invalidModelErr())
		h.untilState(core.StateError)
		h.noAgent()
		if q := h.quiet(30 * time.Millisecond); countEvent(q, core.EvNotice) != 0 {
			t.Fatalf("unexpected notice in %s", seq(q))
		}
	})
}

func TestInvalidModelFallbackRefusedWithCancellationOrCleanupFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cause error
	}{
		{"context canceled", context.Canceled},
		{"deadline exceeded", context.DeadlineExceeded},
		{"group kill failure", &tools.GroupKillError{Err: errors.New("signal process group failed")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
			h.c.Submit("one")
			h.nextAgentOptions()
			a := h.nextAgent()
			ft := h.nextTurn(a)
			h.finish(ft, agent.Result{}, errors.Join(invalidModelErr(), tc.cause))
			evs := h.untilState(core.StateError)
			if countEvent(evs, core.EvNotice) != 0 {
				t.Fatalf("unsafe error produced a fallback notice: %s", seq(evs))
			}
			h.noAgent() // no replacement means the request was never replayed
			if got := messageRoles(h.c); got != "user" {
				t.Fatalf("history roles %s", got)
			}
			if r := h.result(h.call(a, "after", "click")); r.err != ErrUnauthorized {
				t.Fatalf("old capability after terminal error: %+v", r)
			}
			h.wantEffects()
		})
	}
}

func TestInvalidModelFallbackRefusedAfterAgentOutput(t *testing.T) {
	t.Run("text", func(t *testing.T) {
		h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
		h.c.Submit("one")
		h.nextAgentOptions()
		a := h.nextAgent()
		ft := h.nextTurn(a)
		h.emit(ft, agent.Delta{Text: "partial"})
		h.finish(ft, agent.Result{}, invalidModelErr())
		h.untilState(core.StateError)
		h.noAgent()
	})
	t.Run("tool metadata", func(t *testing.T) {
		h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
		h.c.Submit("one")
		h.nextAgentOptions()
		a := h.nextAgent()
		ft := h.nextTurn(a)
		h.emit(ft, agent.ToolUse{ID: "tu", Name: "mcp__fazai__screenshot"})
		h.finish(ft, agent.Result{}, invalidModelErr())
		h.untilState(core.StateError)
		h.noAgent()
	})
	t.Run("admitted call before a step", func(t *testing.T) {
		h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
		gate := make(chan struct{})
		releaseGate := func() {
			select {
			case <-gate:
			default:
				close(gate)
			}
		}
		defer releaseGate()
		h.tools.prepGate = gate
		h.c.Submit("one")
		h.nextAgentOptions()
		a := h.nextAgent()
		ft := h.nextTurn(a)
		out := h.call(a, "r1", "screenshot")
		select {
		case name := <-h.tools.preps:
			if name != "screenshot" {
				t.Fatalf("prepared %q, want screenshot", name)
			}
		case <-time.After(waitFor):
			t.Fatal("screenshot preparation did not start")
		}
		h.finish(ft, agent.Result{}, invalidModelErr())
		h.untilState(core.StateError)
		h.noAgent()
		releaseGate()
		_ = h.result(out)
	})
	t.Run("finished effect", func(t *testing.T) {
		h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
		h.c.Submit("one")
		h.nextAgentOptions()
		a := h.nextAgent()
		ft := h.nextTurn(a)
		if r := h.result(h.call(a, "r1", "click")); r.err != nil || r.res.IsError {
			t.Fatalf("click %+v", r)
		}
		h.finish(ft, agent.Result{}, invalidModelErr())
		h.untilState(core.StateError)
		h.noAgent()
		h.wantEffects("click")
	})
}

func TestInvalidModelFallbackRefusedAfterPauseOrCancel(t *testing.T) {
	t.Run("pause", func(t *testing.T) {
		h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
		h.c.Submit("one")
		h.nextAgentOptions()
		a := h.nextAgent()
		ft := h.nextTurn(a)
		h.c.Pause()
		h.untilState(core.StatePaused)
		h.finish(ft, agent.Result{}, invalidModelErr())
		if q := h.quiet(40 * time.Millisecond); countEvent(q, core.EvNotice) != 0 {
			t.Fatalf("unexpected fallback notice in %s", seq(q))
		}
		h.noAgent()
		h.c.Cancel()
		h.untilState(core.StateIdle)
	})
	t.Run("cancel", func(t *testing.T) {
		h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
		h.c.Submit("one")
		h.nextAgentOptions()
		a := h.nextAgent()
		ft := h.nextTurn(a)
		h.c.Cancel()
		h.untilState(core.StateIdle)
		h.finish(ft, agent.Result{}, invalidModelErr())
		if q := h.quiet(40 * time.Millisecond); countEvent(q, core.EvNotice) != 0 {
			t.Fatalf("unexpected fallback notice in %s", seq(q))
		}
		h.noAgent()
	})
}

func TestInvalidModelFallbackRefusedWhenSettingsChanged(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
	h.c.Submit("one")
	h.nextAgentOptions()
	a := h.nextAgent()
	ft := h.nextTurn(a)
	set := h.c.Settings()
	set.Model = "another-model"
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	h.finish(ft, agent.Result{}, invalidModelErr())
	h.untilState(core.StateError)
	h.noAgent()
	if q := h.quiet(30 * time.Millisecond); countEvent(q, core.EvNotice) != 0 {
		t.Fatalf("unexpected fallback notice in %s", seq(q))
	}
}

func TestModelFallbackEventNoticeSanitizesHostileModelName(t *testing.T) {
	hostile := "stale\x1b[31m\a\n" + strings.Repeat("x", 180)
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
	h.c.Submit("one")
	h.nextAgentOptions()
	a := h.nextAgent()
	ft := h.nextTurn(a)
	h.emit(ft, agent.ModelFallback{Requested: "stale-sonnet", Effective: hostile})
	notice := h.untilKind(core.EvNotice).Text
	if strings.ContainsAny(notice, "\x1b\a\n\r\t") {
		t.Fatalf("notice retains control text %q", notice)
	}
	if strings.Contains(notice, strings.Repeat("x", 80)) {
		t.Fatalf("notice retains an unbounded hostile model name %q", notice)
	}
	if n := len([]rune(notice)); n > 160 {
		t.Fatalf("notice length %d, want bounded: %q", n, notice)
	}
	if !strings.Contains(notice, `isn't available; using "`) {
		t.Fatalf("notice %q does not use the fixed fallback copy", notice)
	}
	h.emit(ft, agent.AssistantText{ID: "m", Text: "done"})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

func TestInvalidModelFallbackRefusedWhenErrorNamesAnotherModel(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
	h.c.Submit("one")
	h.nextAgentOptions()
	a := h.nextAgent()
	err := &agent.ModelUnavailableError{Model: "another-model", Err: errors.New("rejected")}
	h.finish(h.nextTurn(a), agent.Result{}, err)
	h.untilState(core.StateError)
	h.noAgent()
	if q := h.quiet(30 * time.Millisecond); countEvent(q, core.EvNotice) != 0 {
		t.Fatalf("unexpected fallback notice in %s", seq(q))
	}
}

func TestAgentModelFallbackEventEmitsNoticeWithoutRestart(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
	h.c.Submit("one")
	h.nextAgentOptions()
	a := h.nextAgent()
	ft := h.nextTurn(a)
	h.emit(ft, agent.ModelFallback{Requested: "stale-sonnet", Effective: ""})
	notice := h.untilKind(core.EvNotice)
	want := `The model "stale-sonnet" isn't available; using Claude's default model`
	if notice.Text != want {
		t.Fatalf("notice %q, want %q", notice.Text, want)
	}
	h.emit(ft, agent.AssistantText{ID: "m", Text: "done"})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
	h.noAgent()
}

func TestInvalidModelFallbackKeepsRejectedAttemptCost(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
	h.c.Submit("one")
	h.nextAgentOptions()
	a := h.nextAgent()
	h.finish(h.nextTurn(a), agent.Result{CostUSD: 0.5}, invalidModelErr())
	h.untilKind(core.EvNotice)
	h.nextAgentOptions()
	b := h.nextAgent()
	ft := h.nextTurn(b)
	h.emit(ft, agent.AssistantText{ID: "m", Text: "done"})
	h.finish(ft, agent.Result{CostUSD: 0.25}, nil)
	evs := h.untilState(core.StateDone)
	var usage *core.Usage
	for i := range evs {
		if evs[i].Kind == core.EvTurnDone {
			usage = evs[i].Usage
		}
	}
	if usage == nil || usage.CostUSD != 0.75 {
		t.Fatalf("fallback usage %+v, want rejected 0.5 plus retry 0.25", usage)
	}
}

func TestInvalidModelFallbackIsForgottenAfterReselection(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
	h.c.Submit("one")
	h.nextAgentOptions()
	a := h.nextAgent()
	h.finish(h.nextTurn(a), agent.Result{}, invalidModelErr())
	h.untilKind(core.EvNotice)
	h.nextAgentOptions()
	b := h.nextAgent()
	ft := h.nextTurn(b)
	h.emit(ft, agent.AssistantText{ID: "m", Text: "first"})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)

	set := h.c.Settings()
	set.Model = "another-model"
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	set.Model = "stale-sonnet"
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}

	h.c.Submit("two")
	retryOpts := h.nextAgentOptions()
	if retryOpts.Model != "stale-sonnet" {
		t.Fatalf("A-B-A reselection used model %q instead of retrying the requested stale model", retryOpts.Model)
	}
	retry := h.nextAgent()
	h.finish(h.nextTurn(retry), agent.Result{}, invalidModelErr())
	h.untilKind(core.EvNotice)
	fallbackOpts := h.nextAgentOptions()
	if fallbackOpts.Model != "" {
		t.Fatalf("second verified rejection did not fall back to the default: %+v", fallbackOpts)
	}
	fallback := h.nextAgent()
	ft2 := h.nextTurn(fallback)
	h.emit(ft2, agent.AssistantText{ID: "m", Text: "second"})
	h.finish(ft2, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

func TestAgentModelFallbackNoticeDedupedAcrossSession(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Model = "stale-sonnet" }))
	h.c.Submit("one")
	h.nextAgentOptions()
	a := h.nextAgent()
	ft := h.nextTurn(a)
	ev := agent.ModelFallback{Requested: "stale-sonnet"}
	h.emit(ft, ev)
	h.emit(ft, ev)
	first := h.until(func(e core.Event) bool { return e.Kind == core.EvNotice })
	h.emit(ft, agent.AssistantText{ID: "m", Text: "first"})
	h.finish(ft, agent.Result{}, nil)
	rest1 := h.untilState(core.StateDone)

	h.c.Submit("two")
	ft2 := h.nextTurn(a)
	h.emit(ft2, ev)
	h.emit(ft2, agent.AssistantText{ID: "m2", Text: "second"})
	h.finish(ft2, agent.Result{}, nil)
	rest2 := h.untilState(core.StateDone)

	notices := countEvent(first, core.EvNotice) + countEvent(rest1, core.EvNotice) + countEvent(rest2, core.EvNotice)
	if notices != 1 {
		t.Fatalf("native fallback notices = %d, want one per session", notices)
	}
	h.noAgent()
}

func TestAgentModelFallbackNoticeMatchesSessionKindAndRequestedModel(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) {
		s.Agent = core.AgentOpenCode
		s.Model = "stale-sonnet"
	}))
	h.c.Submit("one")
	h.nextAgentOptions()
	a := h.nextAgent()
	ft := h.nextTurn(a)
	set := h.c.Settings()
	set.Agent = core.AgentClaude
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	h.emit(ft, agent.ModelFallback{Requested: "another-model"})
	if q := h.quiet(30 * time.Millisecond); countEvent(q, core.EvNotice) != 0 {
		t.Fatalf("mismatched native fallback produced a notice in %s", seq(q))
	}
	h.emit(ft, agent.ModelFallback{Requested: "stale-sonnet"})
	notice := h.untilKind(core.EvNotice)
	want := `The model "stale-sonnet" isn't available; trying another image-capable OpenCode model`
	if notice.Text != want {
		t.Fatalf("notice %q, want attempted session kind in %q", notice.Text, want)
	}
	h.emit(ft, agent.AssistantText{ID: "m", Text: "done"})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
	h.noAgent()
}

func TestInvalidModelFallbackRefusedAfterSelectionRoundTrip(t *testing.T) {
	roundTrip := func(t *testing.T, h *harness) {
		t.Helper()
		set := h.c.Settings()
		set.Agent = core.AgentOpenCode
		set.Model = "another-model"
		set.Effort = "low"
		if err := h.c.UpdateSettings(set); err != nil {
			t.Fatal(err)
		}
		set.Agent = core.AgentClaude
		set.Model = "stale-sonnet"
		set.Effort = "high"
		if err := h.c.UpdateSettings(set); err != nil {
			t.Fatal(err)
		}
	}
	settings := withSettings(func(s *core.Settings) {
		s.Model = "stale-sonnet"
		s.Effort = "high"
	})
	assertNoRetry := func(t *testing.T, h *harness, evs []core.Event) {
		t.Helper()
		if countEvent(evs, core.EvNotice) != 0 {
			t.Fatalf("A-B-A selection produced a fallback notice in %s", seq(evs))
		}
		select {
		case o := <-h.agentOpts:
			t.Fatalf("A-B-A selection retried the failing selection: %+v", o)
		case <-time.After(40 * time.Millisecond):
		}
		h.noAgent()
	}

	t.Run("original factory", func(t *testing.T) {
		factoryStarted := make(chan struct{})
		releaseFactory := make(chan struct{})
		var once sync.Once
		release := func() { once.Do(func() { close(releaseFactory) }) }
		defer release()
		h := newHarness(t, settings,
			withAgentStartErrors(invalidModelErr()),
			withDeps(func(d *Dependencies) {
				base := d.NewAgent
				d.NewAgent = func(ctx context.Context, o agent.Options) (AgentSession, error) {
					if o.Model == "stale-sonnet" {
						select {
						case <-factoryStarted:
						default:
							close(factoryStarted)
						}
						<-releaseFactory
					}
					return base(ctx, o)
				}
			}),
		)
		h.c.Submit("one")
		select {
		case <-factoryStarted:
		case <-time.After(waitFor):
			t.Fatal("original factory did not start")
		}
		roundTrip(t, h)
		release()
		if got := h.nextAgentOptions(); got.Model != "stale-sonnet" {
			t.Fatalf("original factory options %+v", got)
		}
		evs := h.untilState(core.StateError)
		assertNoRetry(t, h, evs)
	})

	t.Run("original turn", func(t *testing.T) {
		h := newHarness(t, settings)
		h.c.Submit("one")
		h.nextAgentOptions()
		a := h.nextAgent()
		ft := h.nextTurn(a)
		roundTrip(t, h)
		h.finish(ft, agent.Result{}, invalidModelErr())
		evs := h.untilState(core.StateError)
		assertNoRetry(t, h, evs)
	})
}

func TestInvalidModelFallbackSettingsRaceDoesNotReplay(t *testing.T) {
	fallbackStarted := make(chan struct{})
	releaseFactory := make(chan struct{})
	release := func() {
		select {
		case <-releaseFactory:
		default:
			close(releaseFactory)
		}
	}
	defer release()
	h := newHarness(t,
		withSettings(func(s *core.Settings) {
			s.Model = "stale-sonnet"
			s.Effort = "high"
		}),
		withDeps(func(d *Dependencies) {
			base := d.NewAgent
			d.NewAgent = func(ctx context.Context, o agent.Options) (AgentSession, error) {
				if o.Model == "" {
					select {
					case <-fallbackStarted:
					default:
						close(fallbackStarted)
					}
					<-releaseFactory
				}
				return base(ctx, o)
			}
		}),
	)
	h.c.Submit("one")
	h.nextAgentOptions()
	a := h.nextAgent()
	h.finish(h.nextTurn(a), agent.Result{}, invalidModelErr())
	select {
	case <-fallbackStarted:
	case <-time.After(waitFor):
		t.Fatal("fallback factory did not start")
	}

	set := h.c.Settings()
	set.Agent = core.AgentOpenCode
	set.Model = "another-model"
	set.Effort = "low"
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	set.Agent = core.AgentClaude
	set.Model = "stale-sonnet"
	set.Effort = "high"
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	release()
	fallbackOpts := h.nextAgentOptions()
	if fallbackOpts.Kind != core.AgentClaude || fallbackOpts.Model != "" || fallbackOpts.Effort != "high" {
		t.Fatalf("fallback factory did not use the pinned selection: %+v", fallbackOpts)
	}
	fallback := h.nextAgent()
	select {
	case ft := <-fallback.turns:
		t.Fatalf("user message replayed after settings changed: %q", ft.text)
	case <-time.After(40 * time.Millisecond):
	}
	h.untilState(core.StateError)
	eventually(t, "raced fallback process closed", func() bool { return fallback.closes.Load() > 0 })
}

func TestModelUnavailableErrorUnwrapsAndMatches(t *testing.T) {
	base := errors.New("base")
	err := &agent.ModelUnavailableError{Model: "stale", Err: base}
	if !errors.Is(err, agent.ErrModelUnavailable) || !errors.Is(err, base) {
		t.Fatalf("typed error does not match sentinel and cause")
	}
	if err.Error() != base.Error() {
		t.Fatalf("typed error text %q, want underlying error byte-for-byte %q", err.Error(), base.Error())
	}
}
