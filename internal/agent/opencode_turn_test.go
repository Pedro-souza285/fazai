package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func startOpenCodeTurnFake(t *testing.T, scenario string, mutate func(*Options)) openCodeFakeStart {
	t.Helper()
	started := startOpenCodeFake(t, scenario, mutate)
	if started.err != nil {
		t.Fatalf("newOpenCode: %v", started.err)
	}
	return started
}

func runOpenCodeTurn(s *OpenCode, ctx context.Context, text string) (Result, error, []Event) {
	var events []Event
	res, err := s.Turn(ctx, text, func(ev Event) { events = append(events, ev) })
	return res, err, events
}

func openCodeTurnTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

type openCodeTurnOutcome struct {
	res Result
	err error
}

func waitOpenCodeTurnOutcome(t *testing.T, out <-chan openCodeTurnOutcome) openCodeTurnOutcome {
	t.Helper()
	select {
	case got := <-out:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for OpenCode Turn outcome")
		return openCodeTurnOutcome{}
	}
}

func openCodeEOFKillProcessStarter(ctx context.Context, launch rpcLaunch) (*rpcProcess, error) {
	return startRPCProcessWithKill(ctx, launch, func(*procGroup) error { return nil })
}

func startOpenCodeTurnFakeEOFKill(t *testing.T, scenario string, mutate func(*Options)) openCodeFakeStart {
	t.Helper()
	started := startOpenCodeFakeWithProcessStarter(t, scenario, mutate, nil, openCodeEOFKillProcessStarter)
	if started.err != nil {
		t.Fatalf("newOpenCode: %v", started.err)
	}
	return started
}

func waitForOpenCodeReaderQueue(t *testing.T, s *OpenCode, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for len(s.proc.inbound) < want && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(s.proc.inbound) < want {
		t.Fatalf("OpenCode reader queue len = %d, want at least %d", len(s.proc.inbound), want)
	}
}

func openCodePromptFrames(frames []openCodeLoggedFrame) []openCodeLoggedFrame {
	var out []openCodeLoggedFrame
	for _, frame := range frames {
		if frame.Method == "session/prompt" {
			out = append(out, frame)
		}
	}
	return out
}

func openCodePromptTexts(t *testing.T, frames []openCodeLoggedFrame) []string {
	t.Helper()
	var out []string
	for _, frame := range openCodePromptFrames(frames) {
		var prompt []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(frame.Params["prompt"], &prompt); err != nil {
			t.Fatal(err)
		}
		if len(prompt) != 1 || prompt[0].Type != "text" {
			t.Fatalf("prompt blocks = %+v", prompt)
		}
		out = append(out, prompt[0].Text)
	}
	return out
}

func openCodePermissionResponses(frames []openCodeLoggedFrame) []json.RawMessage {
	var out []json.RawMessage
	for _, frame := range frames {
		if frame.Method == "" && len(frame.Result) != 0 {
			out = append(out, frame.Result)
		}
	}
	return out
}

func openCodeDeltas(events []Event) []string {
	var out []string
	for _, ev := range events {
		if delta, ok := ev.(Delta); ok {
			out = append(out, delta.Text)
		}
	}
	return out
}

func openCodeAssistantTexts(events []Event) []AssistantText {
	var out []AssistantText
	for _, ev := range events {
		if text, ok := ev.(AssistantText); ok {
			out = append(out, text)
		}
	}
	return out
}

func openCodeToolUses(events []Event) []ToolUse {
	var out []ToolUse
	for _, ev := range events {
		if tool, ok := ev.(ToolUse); ok {
			out = append(out, tool)
		}
	}
	return out
}

func openCodeForbiddenCount(events []Event) int {
	count := 0
	for _, ev := range events {
		if _, ok := ev.(ForbiddenTool); ok {
			count++
		}
	}
	return count
}

func openCodeIdleMetadataMessage() rpcMessage {
	params := json.RawMessage(`{"sessionId":"` + openCodeACPTestSession + `","update":{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"compact","description":"Compact the session"}]}}`)
	return rpcMessage{JSONRPC: "2.0", Method: "session/update", Params: params}
}

func prefilledOpenCodeIdleQueue(count int) chan rpcMessage {
	queue := make(chan rpcMessage, count)
	for range count {
		queue <- openCodeIdleMetadataMessage()
	}
	return queue
}

func waitForOpenCodeLogMethod(t *testing.T, path, method string) {
	t.Helper()
	marker := []byte(`"method":"` + method + `"`)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		data, _ := os.ReadFile(path)
		if bytes.Contains(data, marker) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("method %s did not appear in OpenCode fake log", method)
}

func TestOpenCodeTurnTextDeltaFinalUsageAndWarmTwoTurns(t *testing.T) {
	onInitCalls := 0
	started := startOpenCodeTurnFake(t, "happy", func(o *Options) {
		o.Continuity = []Entry{{Role: RoleUser, Text: "earlier question"}, {Role: RoleAssistant, Text: "earlier answer"}}
		o.OnInit = func(Init) error {
			onInitCalls++
			return nil
		}
	})
	s := started.session
	if s.Model() != "provider/good" || s.Effort() != "medium" {
		t.Fatalf("effective selection model=%q effort=%q", s.Model(), s.Effort())
	}

	res, err, events := runOpenCodeTurn(s, openCodeTurnTestContext(t), "first turn")
	if err != nil {
		t.Fatalf("first Turn: %v", err)
	}
	if res.SessionID != openCodeACPTestSession || res.Model != "provider/good" || res.Cancelled {
		t.Fatalf("first result = %+v", res)
	}
	if res.Usage.InputTokens != 10 || res.Usage.OutputTokens != 8 || res.Usage.CacheReadInputTokens != 2 ||
		res.Usage.CacheCreationInputTokens != 1 || res.Usage.Turns != 1 {
		t.Fatalf("first usage = %+v", res.Usage)
	}
	if len(events) == 0 {
		t.Fatal("first Turn emitted no Init event")
	}
	initEvent, ok := events[0].(Init)
	if !ok || initEvent.SessionID != openCodeACPTestSession || initEvent.Model != "provider/good" ||
		len(initEvent.Tools) != 2 || initEvent.Tools[0] != "mcp__fazai__screenshot" || len(initEvent.Capabilities) != 1 || initEvent.Capabilities[0] != "fazai" {
		t.Fatalf("first event Init = %#v (present %v)", events[0], ok)
	}
	initEvent.Tools[0] = "mutated"
	if s.init.Tools[0] != "mcp__fazai__screenshot" {
		t.Fatal("Init event aliases session tool state")
	}
	if got := fmt.Sprint(openCodeDeltas(events)); got != "[Hel lo]" {
		t.Fatalf("deltas = %v; all events %#v", got, events)
	}
	texts := openCodeAssistantTexts(events)
	if len(texts) != 1 || texts[0].ID != "msg-1" || texts[0].Text != "Hello" || texts[0].Replace {
		t.Fatalf("assistant finals = %+v", texts)
	}

	res, err, events = runOpenCodeTurn(s, openCodeTurnTestContext(t), "second turn")
	if err != nil {
		t.Fatalf("second warm Turn: %v", err)
	}
	if res.SessionID != openCodeACPTestSession || res.Usage.Turns != 1 {
		t.Fatalf("second result = %+v", res)
	}
	for _, ev := range events {
		if _, ok := ev.(Init); ok {
			t.Fatalf("second warm Turn repeated Init: %#v", events)
		}
	}
	if onInitCalls != 1 {
		t.Fatalf("OnInit startup callback ran %d times across warm turns", onInitCalls)
	}
	texts = openCodeAssistantTexts(events)
	if len(texts) != 1 || texts[0].ID != "msg-2" || texts[0].Text != "Hello" {
		t.Fatalf("second assistant finals = %+v", texts)
	}

	textsOut := openCodePromptTexts(t, readOpenCodeACPLog(t, started.logPath))
	if len(textsOut) != 2 {
		t.Fatalf("prompt count = %d", len(textsOut))
	}
	if !strings.Contains(textsOut[0], "<earlier_conversation>") || !strings.Contains(textsOut[0], "earlier answer") ||
		!strings.HasSuffix(textsOut[0], "first turn") {
		t.Fatalf("first prompt lacks one-time continuity: %q", textsOut[0])
	}
	if strings.Contains(textsOut[1], "<earlier_conversation>") || textsOut[1] != "second turn" {
		t.Fatalf("second prompt replayed continuity: %q", textsOut[1])
	}
}

func TestOpenCodeTurnNoUsageStillCountsCorrelatedTurn(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-no-usage", nil)
	res, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if res.Usage.InputTokens != 0 || res.Usage.OutputTokens != 0 || res.Usage.Turns != 1 {
		t.Fatalf("usage = %+v", res.Usage)
	}
}

func TestOpenCodeTurnLateBenignMetadataAllowsWarmTurn(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-late-benign", nil)
	if _, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "one"); err != nil {
		t.Fatalf("first Turn: %v", err)
	}
	waitForOpenCodeReaderQueue(t, started.session, 4)
	if _, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "two"); err != nil {
		t.Fatalf("second warm Turn after benign metadata: %v", err)
	}
	if got := len(openCodePromptFrames(readOpenCodeACPLog(t, started.logPath))); got != 2 {
		t.Fatalf("prompt count = %d, want two warm prompts", got)
	}
}

// Each message arrives before what follows it, and one that grows late adds only its new text.
func TestOpenCodeMessagesKeepTheirPlace(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-text-tool-text", nil)
	_, err, events := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ev := range events {
		switch e := ev.(type) {
		case AssistantText:
			got = append(got, e.ID+":"+e.Text)
		case ToolUse:
			got = append(got, "tool")
		}
	}
	if want := []string{"a:Looking now.", "tool", "b:Done.", "a: Really.", "msg-1:Hello"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("events %q, want %q", got, want)
	}
}

func TestOpenCodeTurnToolMetadataAndPartialUpdates(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-tool", nil)
	_, err, events := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "use a tool")
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	tools := openCodeToolUses(events)
	if len(tools) != 1 || tools[0].ID != "call-1" || tools[0].Name != "mcp__fazai__screenshot" {
		t.Fatalf("tool events = %+v; all events %#v", tools, events)
	}
	if len(tools[0].Input) != 0 {
		t.Fatalf("tool input was retained: %q", string(tools[0].Input))
	}
	if strings.Contains(fmt.Sprintf("%#v", events), "child-controlled") {
		t.Fatalf("raw child-controlled tool payload reached events: %#v", events)
	}
}

func TestOpenCodeTurnValidPermissionHandshakeSelectsOnlyAllowOnce(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-permission", nil)
	_, err, events := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "use a tool")
	if err != nil {
		t.Fatalf("Turn: %v", err)
	}
	if len(openCodeToolUses(events)) != 1 || openCodeForbiddenCount(events) != 0 {
		t.Fatalf("events = %#v", events)
	}
	responses := openCodePermissionResponses(readOpenCodeACPLog(t, started.logPath))
	if len(responses) != 1 {
		t.Fatalf("permission response count = %d", len(responses))
	}
	response := string(responses[0])
	if !strings.Contains(response, `"outcome":"selected"`) || !strings.Contains(response, `"optionId":"once"`) {
		t.Fatalf("permission response = %s", response)
	}
	if strings.Contains(response, `"optionId":"always"`) {
		t.Fatalf("allow_always selected: %s", response)
	}
}

func TestOpenCodeTurnForbiddenFamilies(t *testing.T) {
	scenarios := []string{
		"turn-tool-native",
		"turn-tool-unknown",
		"turn-tool-foreign",
		"turn-tool-bad-status",
		"turn-tool-missing-title",
		"turn-tool-update-unknown",
		"turn-tool-update-mismatch",
		"turn-tool-complete-early",
		"turn-tool-late-update",
		"turn-native-plan",
		"turn-native-compaction",
		"turn-native-subagent",
		"turn-fs-request",
		"turn-terminal-request",
		"turn-unknown-request",
		"turn-permission-inactive",
		"turn-permission-mismatch",
		"turn-permission-native",
		"turn-permission-no-allow",
		"turn-permission-two-allow",
		"turn-permission-bad-kind",
		"turn-permission-oversized-option",
		"turn-permission-duplicate-option",
		"turn-permission-wrong-session",
	}
	for _, scenario := range scenarios {
		t.Run(scenario, func(t *testing.T) {
			started := startOpenCodeTurnFake(t, scenario, nil)
			_, err, events := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
			if !errors.Is(err, ErrForbiddenTool) {
				t.Fatalf("err = %T %v, want ErrForbiddenTool", err, err)
			}
			if got := openCodeForbiddenCount(events); got != 1 {
				t.Fatalf("ForbiddenTool count = %d; events %#v", got, events)
			}
			if !started.session.Spent() {
				t.Fatal("session remains warm after forbidden activity")
			}
			waitOpenCodeDone(t, started.session, 5*time.Second)
			if got := started.cleanups.Load(); got != 1 {
				t.Fatalf("cleanup ran %d times", got)
			}
		})
	}
}

func TestOpenCodeTurnOrderedNativePermissionDenialAndCleanup(t *testing.T) {
	// Keep the group signal as a no-op only for this fixture. fail still closes stdin, so the
	// simple fake reader must consume the already-written refusal before EOF and exit naturally;
	// this proves write ordering without a delay or a signal race.
	started := startOpenCodeFakeWithProcessStarter(t, "turn-permission-native", nil, nil,
		func(ctx context.Context, launch rpcLaunch) (*rpcProcess, error) {
			return startRPCProcessWithKill(ctx, launch, func(*procGroup) error { return nil })
		})
	if started.err != nil {
		t.Fatalf("newOpenCode: %v", started.err)
	}
	_, err, events := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
	if !errors.Is(err, ErrForbiddenTool) {
		t.Fatalf("err = %v", err)
	}
	if openCodeForbiddenCount(events) != 1 {
		t.Fatalf("events = %#v", events)
	}
	responses := openCodePermissionResponses(readOpenCodeACPLog(t, started.logPath))
	if len(responses) != 1 || !strings.Contains(string(responses[0]), `"outcome":"cancelled"`) {
		t.Fatalf("native permission refusal responses = %q", responses)
	}
	waitOpenCodeDone(t, started.session, 5*time.Second)
	if got := started.cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times after ordered refusal", got)
	}
}

func TestOpenCodeTurnToolCallIDTombstonesAcrossWarmTurns(t *testing.T) {
	for _, tc := range []struct {
		scenario     string
		reusedOnTurn int
	}{
		{"turn-tool-replay-second", 2},
		{"turn-tool-replay-third", 3},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			started := startOpenCodeTurnFake(t, tc.scenario, nil)
			for turn := 1; turn < tc.reusedOnTurn; turn++ {
				if _, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), fmt.Sprintf("turn %d", turn)); err != nil {
					t.Fatalf("warm turn %d: %v", turn, err)
				}
			}
			_, err, events := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "replay")
			if !errors.Is(err, ErrForbiddenTool) {
				t.Fatalf("replayed toolCallId err = %v, want ErrForbiddenTool", err)
			}
			if openCodeForbiddenCount(events) != 1 {
				t.Fatalf("events = %#v", events)
			}
		})
	}
}

func TestOpenCodeTurnLateForbiddenBlocksSecondPrompt(t *testing.T) {
	started := startOpenCodeTurnFakeEOFKill(t, "turn-late-forbidden", nil)
	if _, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "one"); err != nil {
		t.Fatalf("first Turn: %v", err)
	}
	waitForOpenCodeReaderQueue(t, started.session, 1)
	_, err, events := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "two")
	if !errors.Is(err, ErrForbiddenTool) {
		t.Fatalf("second Turn err = %v, want ErrForbiddenTool", err)
	}
	if openCodeForbiddenCount(events) != 1 {
		t.Fatalf("events = %#v", events)
	}
	if got := len(openCodePromptFrames(readOpenCodeACPLog(t, started.logPath))); got != 1 {
		t.Fatalf("prompt count = %d, want no second prompt", got)
	}
}

func TestOpenCodeTurnLateStaleActivityRejectedBeforeSecondPrompt(t *testing.T) {
	started := startOpenCodeTurnFakeEOFKill(t, "turn-late-stale-activity", nil)
	if _, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "one"); err != nil {
		t.Fatalf("first Turn: %v", err)
	}
	waitForOpenCodeReaderQueue(t, started.session, 1)
	_, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "two")
	if err == nil || errors.Is(err, ErrForbiddenTool) || !strings.Contains(err.Error(), "stale pre-prompt activity") {
		t.Fatalf("second Turn err = %v, want stale-activity failure", err)
	}
	if got := len(openCodePromptFrames(readOpenCodeACPLog(t, started.logPath))); got != 1 {
		t.Fatalf("prompt count = %d, want no second prompt", got)
	}
}

func TestOpenCodeIdleDrainIsBoundedAndObservesCancellation(t *testing.T) {
	t.Run("bounded", func(t *testing.T) {
		started := startOpenCodeTurnFake(t, "happy", nil)
		queue := prefilledOpenCodeIdleQueue(maxOpenCodeIdleDrainFrames + 1)
		cancelled, err := started.session.drainOpenCodeIdle(context.Background(), queue, func(Event) {})
		if cancelled || err == nil || !strings.Contains(err.Error(), "pre-prompt metadata queue") {
			t.Fatalf("drain cancelled=%v err=%v", cancelled, err)
		}
		if !started.session.Spent() {
			t.Fatal("overfull idle metadata queue did not retire the session")
		}
		if got := len(openCodePromptFrames(readOpenCodeACPLog(t, started.logPath))); got != 0 {
			t.Fatalf("prompt count = %d, want no prompt after drain failure", got)
		}
	})
	t.Run("cancelled during drain", func(t *testing.T) {
		started := startOpenCodeTurnFake(t, "happy", nil)
		queue := prefilledOpenCodeIdleQueue(maxOpenCodeIdleDrainFrames + 1)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		cancelled, err := started.session.drainOpenCodeIdle(ctx, queue, func(Event) {})
		if err != nil || !cancelled {
			t.Fatalf("cancelled drain cancelled=%v err=%v", cancelled, err)
		}
		if started.session.Spent() {
			t.Fatal("cancellation before drain effects spent the session")
		}
	})
}

func TestOpenCodeTurnSchemaAndStateMutationsFailClosed(t *testing.T) {
	for _, tc := range []struct {
		scenario string
		want     string
	}{
		{"turn-chunk-image", "session update invalid"},
		{"turn-chunk-no-message", "session update invalid"},
		{"turn-usage-negative-update", "session update invalid"},
		{"turn-bad-stop", "prompt response invalid"},
		{"turn-negative-usage", "prompt response invalid"},
		{"turn-wrong-response-id", "response ordering violation"},
		{"turn-null-result", "prompt response invalid"},
		{"turn-active-terminal", "contradicts active tool state"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			started := startOpenCodeTurnFake(t, tc.scenario, nil)
			_, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want path containing %q", err, tc.want)
			}
			if errors.Is(err, ErrForbiddenTool) {
				t.Fatalf("schema/state failure misclassified as forbidden: %v", err)
			}
			if !started.session.Spent() {
				t.Fatal("session remains warm after schema/state failure")
			}
		})
	}
}

func TestOpenCodeTurnIncompleteStopReasonsAreTurnErrorsWithPartialText(t *testing.T) {
	for _, stopReason := range []string{"max_tokens", "max_turn_requests"} {
		t.Run(stopReason, func(t *testing.T) {
			scenario := "turn-max-tokens"
			if stopReason == "max_turn_requests" {
				scenario = "turn-max-turn-requests"
			}
			started := startOpenCodeTurnFake(t, scenario, nil)
			res, err, events := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
			var turnErr *TurnError
			if !errors.As(err, &turnErr) {
				t.Fatalf("err = %T %v, want TurnError", err, err)
			}
			if turnErr.Subtype != stopReason || turnErr.Result.Usage.Turns != 1 || turnErr.Result.Usage.InputTokens != 10 {
				t.Fatalf("TurnError = %+v", turnErr)
			}
			if res.Usage.Turns != 1 || res.Usage.InputTokens != 10 {
				t.Fatalf("result = %+v", res)
			}
			texts := openCodeAssistantTexts(events)
			if len(texts) != 1 || texts[0].Text != "Hello" {
				t.Fatalf("partial final text events = %+v", texts)
			}
			if started.session.Spent() {
				t.Fatal("incomplete terminal spent the warm session")
			}
		})
	}
}

func TestOpenCodeTurnRefusalIsCompletedAssistantRefusal(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-refusal", nil)
	res, err, events := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
	if err != nil {
		t.Fatalf("refusal Turn: %v", err)
	}
	if res.Usage.Turns != 1 || len(openCodeAssistantTexts(events)) != 1 {
		t.Fatalf("result=%+v events=%#v", res, events)
	}
}

func TestOpenCodeTurnProcessLoss(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-process-loss", nil)
	_, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
	if !errors.Is(err, ErrClosed) {
		t.Fatalf("err = %T %v, want ErrClosed", err, err)
	}
	if !started.session.Spent() {
		t.Fatal("session not spent after process loss")
	}
	waitOpenCodeDone(t, started.session, 5*time.Second)
	if got := started.cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
}

func TestOpenCodeTurnPreEffectInvalidModelTypedOnlyAfterSynchronousCleanup(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-prompt-invalid-model", nil)
	_, err, events := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
	if !errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("err = %T %v, want ErrModelUnavailable", err, err)
	}
	if err.Error() != "agent: OpenCode model isn't available" {
		t.Fatalf("stale-model fallback captured provider diagnostic text: %q", err.Error())
	}
	if len(events) != 1 {
		t.Fatalf("events for pre-effect model failure = %#v", events)
	}
	if _, ok := events[0].(Init); !ok {
		t.Fatalf("first pre-effect event is %#v, want Init", events[0])
	}
	if !started.session.Spent() {
		t.Fatal("stale-model session remains warm")
	}
	waitOpenCodeDone(t, started.session, 5*time.Second)
	if got := started.cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times before typed fallback returned", got)
	}
}

func TestOpenCodeTurnInvalidModelFallbackRetainsRequestedVariant(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-prompt-invalid-model", func(o *Options) {
		o.Model = "provider/good#low"
	})
	_, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
	var modelErr *ModelUnavailableError
	if !errors.As(err, &modelErr) {
		t.Fatalf("err = %T %v, want ModelUnavailableError", err, err)
	}
	if modelErr.Model != "provider/good#low" {
		t.Fatalf("typed fallback model = %q, want original requested variant", modelErr.Model)
	}
	if started.session.Model() != "provider/good" {
		t.Fatalf("effective model accessor = %q", started.session.Model())
	}
}

func TestOpenCodeTurnInvalidModelDefaultIsNotTypedForReplay(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-prompt-invalid-model", func(o *Options) {
		o.Model = ""
	})
	_, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
	if err == nil || errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("default model error = %v, must not be typed for fallback replay", err)
	}
}

func TestOpenCodeTurnInvalidModelAfterOutputIsNotFallback(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-prompt-invalid-model-after-text", nil)
	_, err, events := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
	if err == nil || errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("err = %v, must not permit unsafe stale-model replay", err)
	}
	if len(openCodeDeltas(events)) == 0 {
		t.Fatalf("output proof missing from events %#v", events)
	}
}

func TestOpenCodeTurnInvalidModelCleanupFailureRemovesFallbackType(t *testing.T) {
	syntheticCleanupErr := errors.New("synthetic turn cleanup failure")
	started := startOpenCodeFakePrepared(t, "turn-prompt-invalid-model", nil, func(spec *openCodeLaunchSpec) {
		base := spec.cleanup
		spec.cleanup = func() error { return errors.Join(base(), syntheticCleanupErr) }
	})
	if started.err != nil {
		t.Fatalf("newOpenCode: %v", started.err)
	}
	_, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
	if err == nil || errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("unproven cleanup still exposes fallback type: %v", err)
	}
	if !errors.Is(err, syntheticCleanupErr) {
		t.Fatalf("cleanup failure identity missing: %v", err)
	}
}

func TestOpenCodeTurnPromptACPErrorCleanupFailureKeepsTypedIdentity(t *testing.T) {
	syntheticCleanupErr := errors.New("synthetic provider-error cleanup failure")
	started := startOpenCodeFakePrepared(t, "turn-prompt-acp-error", nil, func(spec *openCodeLaunchSpec) {
		base := spec.cleanup
		spec.cleanup = func() error { return errors.Join(base(), syntheticCleanupErr) }
	})
	if started.err != nil {
		t.Fatalf("newOpenCode: %v", started.err)
	}
	_, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
	var acpErr *openCodeACPError
	if !errors.As(err, &acpErr) {
		t.Fatalf("err = %T %v, want openCodeACPError in joined cleanup failure", err, err)
	}
	if !errors.Is(err, syntheticCleanupErr) {
		t.Fatalf("provider-error cleanup identity missing: %v", err)
	}
	if errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("provider-error cleanup failure typed for stale-model retry: %v", err)
	}
}

func TestOpenCodeTurnPromptACPErrorIncludesSanitizedMessage(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-prompt-acp-error", nil)
	res, err, events := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
	if err == nil {
		t.Fatal("prompt ACP error unexpectedly succeeded")
	}
	var acpErr *openCodeACPError
	if !errors.As(err, &acpErr) {
		t.Fatalf("err = %T %v, want openCodeACPError", err, err)
	}
	want := "agent: OpenCode session/prompt failed with ACP error -32000: openai rate limit exceeded [429]; retry after 12s"
	if err.Error() != want {
		t.Fatalf("err = %q, want %q", err.Error(), want)
	}
	if errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("provider error typed for stale-model retry: %v", err)
	}
	if res != (Result{}) {
		t.Fatalf("terminal error returned a partial result: %+v", res)
	}
	if len(events) != 1 {
		t.Fatalf("events for pre-effect provider failure = %#v", events)
	}
	if _, ok := events[0].(Init); !ok {
		t.Fatalf("first pre-effect event is %#v, want Init", events[0])
	}
	if strings.Contains(err.Error(), "data-field-must-not-leak") || strings.Contains(err.Error(), openCodeACPTestSession) {
		t.Fatalf("error retained wire data or session identity: %q", err.Error())
	}
	if !started.session.Spent() {
		t.Fatal("provider error left session warm")
	}
	waitOpenCodeDone(t, started.session, 5*time.Second)
	if got := started.cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	if got := len(openCodePromptFrames(readOpenCodeACPLog(t, started.logPath))); got != 1 {
		t.Fatalf("prompt count = %d, want no retry inside the spent session", got)
	}
}

func TestOpenCodeTurnPromptACPErrorScrubsHostileMessage(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-prompt-acp-error-hostile", func(o *Options) {
		o.SessionCapability = "capability-test-secret-9"
	})
	_, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
	if err == nil {
		t.Fatal("hostile prompt ACP error unexpectedly succeeded")
	}
	text := err.Error()
	if !strings.Contains(text, "openai rate limit") || !strings.Contains(text, "retry soon") {
		t.Fatalf("sanitized error lost actionable prose: %q", text)
	}
	for _, bad := range []string{
		"capability-test-secret-9", "hunter2", "abc.def", "QUJDREVG", openCodeACPTestSession,
		"data-field-must-not-leak", "\x1b", "\x00", "\n",
	} {
		if strings.Contains(text, bad) {
			t.Fatalf("%q leaked in prompt ACP diagnostic %q", bad, text)
		}
	}
	if !strings.Contains(text, "[redacted]") {
		t.Fatalf("sanitized error does not show redaction evidence: %q", text)
	}
	if errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("hostile provider error typed for stale-model retry: %v", err)
	}
}

func TestOpenCodeTurnPromptACPErrorUnsafeOrEmptyFallsBackGeneric(t *testing.T) {
	for _, scenario := range []string{
		"turn-prompt-acp-error-serialized-input",
		"turn-prompt-acp-error-long-serialized-input",
		"turn-prompt-acp-error-array-input",
		"turn-prompt-acp-error-empty",
		"turn-prompt-acp-error-controls",
	} {
		t.Run(scenario, func(t *testing.T) {
			started := startOpenCodeTurnFake(t, scenario, nil)
			_, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "draw the screen please")
			if err == nil {
				t.Fatal("unsafe prompt ACP error unexpectedly succeeded")
			}
			want := "agent: OpenCode session/prompt failed with ACP error -32000"
			if err.Error() != want {
				t.Fatalf("err = %q, want generic fallback %q", err.Error(), want)
			}
			for _, bad := range []string{"draw the screen please", openCodeACPTestSession, "hunter2"} {
				if strings.Contains(err.Error(), bad) {
					t.Fatalf("%q leaked in generic fallback %q", bad, err.Error())
				}
			}
			var acpErr *openCodeACPError
			if !errors.As(err, &acpErr) {
				t.Fatalf("err = %T %v, want openCodeACPError", err, err)
			}
			if errors.Is(err, ErrModelUnavailable) {
				t.Fatalf("unsafe provider error typed for stale-model retry: %v", err)
			}
			if !started.session.Spent() {
				t.Fatal("unsafe provider error left session warm")
			}
		})
	}
}

func TestOpenCodeTurnPromptACPErrorRedactsPlainPromptEcho(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-prompt-acp-error-prompt-echo", nil)
	prompt := "draw the screen please"
	_, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), prompt)
	if err == nil {
		t.Fatal("prompt-echoing ACP error unexpectedly succeeded")
	}
	text := err.Error()
	if strings.Contains(text, prompt) {
		t.Fatalf("exact prompt echoed in diagnostic: %q", text)
	}
	if !strings.Contains(text, "openai outage while handling [redacted]; retry soon") {
		t.Fatalf("prompt echo was not redacted in place: %q", text)
	}
}

func TestOpenCodeTurnPromptACPErrorMessageIsBounded(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-prompt-acp-error-long", nil)
	_, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
	if err == nil {
		t.Fatal("long prompt ACP error unexpectedly succeeded")
	}
	text := err.Error()
	if got := len([]rune(text)); got > 480 {
		t.Fatalf("prompt ACP diagnostic length = %d runes, want bounded: %q", got, text)
	}
	if !strings.Contains(text, "openai outage final") || !strings.Contains(text, "…") {
		t.Fatalf("bounded diagnostic lost the useful tail or truncation marker: %q", text)
	}
}

func TestOpenCodeTurnCancelAcknowledgedAndWarmReuse(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-cancel-ack", nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	out := make(chan openCodeTurnOutcome, 1)
	go func() {
		res, err, _ := runOpenCodeTurn(started.session, ctx, "long")
		out <- openCodeTurnOutcome{res: res, err: err}
	}()
	waitForOpenCodeLogMethod(t, started.logPath, "session/prompt")
	cancel()
	got := waitOpenCodeTurnOutcome(t, out)
	if got.err != nil || !got.res.Cancelled {
		t.Fatalf("cancel result=%+v err=%v", got.res, got.err)
	}
	if started.session.Spent() {
		t.Fatal("safe acknowledged cancellation spent the session")
	}
	frames := readOpenCodeACPLog(t, started.logPath)
	var cancelFrame *openCodeLoggedFrame
	for i := range frames {
		if frames[i].Method == "session/cancel" {
			cancelFrame = &frames[i]
		}
	}
	if cancelFrame == nil || string(cancelFrame.Params["sessionId"]) != strconvQuote(openCodeACPTestSession) || len(cancelFrame.Params) != 1 {
		t.Fatalf("cancel frame = %+v", cancelFrame)
	}
	if _, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "warm again"); err != nil {
		t.Fatalf("warm turn after acknowledged cancellation: %v", err)
	}
}

func runOpenCodeCancelScenario(t *testing.T, scenario string) (Result, error, openCodeFakeStart) {
	t.Helper()
	started := startOpenCodeTurnFake(t, scenario, func(o *Options) { o.InterruptTimeout = 80 * time.Millisecond })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	out := make(chan openCodeTurnOutcome, 1)
	go func() {
		res, err, _ := runOpenCodeTurn(started.session, ctx, "long")
		out <- openCodeTurnOutcome{res: res, err: err}
	}()
	waitForOpenCodeLogMethod(t, started.logPath, "session/prompt")
	cancel()
	got := waitOpenCodeTurnOutcome(t, out)
	return got.res, got.err, started
}

func TestOpenCodeTurnCancelTimeoutKillsAndReaps(t *testing.T) {
	res, err, started := runOpenCodeCancelScenario(t, "turn-cancel-timeout")
	if err != nil || !res.Cancelled {
		t.Fatalf("cancel timeout result=%+v err=%v", res, err)
	}
	if !started.session.Spent() {
		t.Fatal("cancel timeout left session warm")
	}
	waitOpenCodeDone(t, started.session, 5*time.Second)
	if got := started.cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
}

func TestOpenCodeTurnCancelEndTurnIsUncertainAndRetired(t *testing.T) {
	res, err, started := runOpenCodeCancelScenario(t, "turn-cancel-end-turn")
	if err != nil || !res.Cancelled {
		t.Fatalf("cancel/end_turn result=%+v err=%v", res, err)
	}
	if !started.session.Spent() {
		t.Fatal("uncertain cancel proof left session warm")
	}
}

func TestOpenCodeTurnCancelModelErrorIsNotStaleModelFallback(t *testing.T) {
	res, err, started := runOpenCodeCancelScenario(t, "turn-cancel-model-error")
	if err != nil || !res.Cancelled {
		t.Fatalf("cancel/model-error result=%+v err=%v", res, err)
	}
	if errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("cancelled model error exposed stale fallback: %v", err)
	}
	if !started.session.Spent() {
		t.Fatal("uncertain cancel model error left session warm")
	}
}

func TestOpenCodeTurnCancelRacingPermissionRefusesInsteadOfApproving(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-cancel-permission", nil)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	out := make(chan openCodeTurnOutcome, 1)
	go func() {
		var res Result
		var err error
		var once sync.Once
		res, err = started.session.Turn(ctx, "use a tool", func(ev Event) {
			if _, ok := ev.(ToolUse); ok {
				// The permission request is already behind this notification in the pipe. Cancel
				// here so the permission handler must observe it when re-checking before reply.
				once.Do(cancel)
			}
		})
		out <- openCodeTurnOutcome{res: res, err: err}
	}()
	got := waitOpenCodeTurnOutcome(t, out)
	if got.err != nil || !got.res.Cancelled {
		t.Fatalf("cancel permission result=%+v err=%v", got.res, got.err)
	}
	responses := openCodePermissionResponses(readOpenCodeACPLog(t, started.logPath))
	if len(responses) != 1 || !strings.Contains(string(responses[0]), `"outcome":"cancelled"`) {
		t.Fatalf("permission race responses = %q", responses)
	}
	if strings.Contains(string(responses[0]), `"optionId":"once"`) {
		t.Fatalf("approval written after cancellation: %s", responses[0])
	}
}

func TestOpenCodeTurnEmptyAndConcurrentPrompts(t *testing.T) {
	started := startOpenCodeTurnFake(t, "turn-busy-hold", func(o *Options) { o.InterruptTimeout = 80 * time.Millisecond })
	if _, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "   "); err == nil {
		t.Fatal("empty prompt accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	out := make(chan openCodeTurnOutcome, 1)
	go func() {
		res, err, _ := runOpenCodeTurn(started.session, ctx, "long")
		out <- openCodeTurnOutcome{res: res, err: err}
	}()
	waitForOpenCodeLogMethod(t, started.logPath, "session/prompt")
	if _, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "concurrent"); !errors.Is(err, ErrBusy) {
		t.Fatalf("concurrent Turn err = %v, want ErrBusy", err)
	}
	cancel()
	got := waitOpenCodeTurnOutcome(t, out)
	if got.err != nil || !got.res.Cancelled {
		t.Fatalf("first cancellation result=%+v err=%v", got.res, got.err)
	}
}

func TestOpenCodeNilProcessStarterFailsBeforePrepare(t *testing.T) {
	prepareCalled := false
	_, err := newOpenCodeWithProcessStarter(context.Background(), Options{KnownTools: []string{"screenshot"}}, func(context.Context, Options) (*openCodeLaunchSpec, error) {
		prepareCalled = true
		return nil, errors.New("prepare must not run")
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "no OpenCode process starter") {
		t.Fatalf("err = %v", err)
	}
	if prepareCalled {
		t.Fatal("prepare ran before the nil process starter guard")
	}
}

func TestOpenCodeTurnSpentEntryJoinsCleanupError(t *testing.T) {
	syntheticCleanupErr := errors.New("synthetic spent-entry cleanup failure")
	started := startOpenCodeFakePrepared(t, "happy", nil, func(spec *openCodeLaunchSpec) {
		base := spec.cleanup
		spec.cleanup = func() error { return errors.Join(base(), syntheticCleanupErr) }
	})
	if started.err != nil {
		t.Fatalf("newOpenCode: %v", started.err)
	}
	_ = started.session.Close()
	if !started.session.Spent() {
		t.Fatal("session is not spent after Close")
	}
	_, err, _ := runOpenCodeTurn(started.session, openCodeTurnTestContext(t), "go")
	if err == nil || !errors.Is(err, syntheticCleanupErr) {
		t.Fatalf("spent entry err = %v, want joined cleanup failure", err)
	}
}

func TestOpenCodePermissionApprovalPreWriteCancellationWritesRefusal(t *testing.T) {
	started := startOpenCodeTurnFake(t, "happy", nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	msg := rpcMessage{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`"perm-prewrite"`),
		Method:  "session/request_permission",
	}
	st := newOpenCodeTurnState(started.session.interruptTimeout)
	if err := started.session.sendOpenCodePermissionApproval(ctx, msg, "once", st); err != nil {
		t.Fatalf("pre-write cancellation path: %v", err)
	}
	if started.session.Spent() {
		t.Fatal("pre-write cancellation spent a provably unwritten approval")
	}
	if err := started.session.Close(); err != nil {
		t.Fatalf("close after refusal: %v", err)
	}
	responses := openCodePermissionResponses(readOpenCodeACPLog(t, started.logPath))
	if len(responses) != 1 || !strings.Contains(string(responses[0]), `"outcome":"cancelled"`) {
		t.Fatalf("pre-write cancellation responses = %q", responses)
	}
	if strings.Contains(string(responses[0]), `"optionId":"once"`) {
		t.Fatalf("approval reached wire after pre-write cancellation: %s", responses[0])
	}
	if st.cancelDeadline.IsZero() {
		t.Fatal("pre-write cancellation did not establish the single cancel deadline")
	}
}

func TestOpenCodeTurnModelAndEffortAccessors(t *testing.T) {
	started := startOpenCodeTurnFake(t, "happy", nil)
	if started.session.Model() != "provider/good" || started.session.Effort() != "medium" {
		t.Fatalf("Model/Effort = %q/%q", started.session.Model(), started.session.Effort())
	}
}

func TestOpenCodeTurnDecodePermissionRejectsOversizedEchoID(t *testing.T) {
	oversized := strings.Repeat("x", maxOpenCodePermissionOptionIDBytes+1)
	params := json.RawMessage(`{"sessionId":"` + openCodeACPTestSession + `","toolCall":{"toolCallId":"call-1","name":"fazai_screenshot"},"options":[{"optionId":"` + oversized + `","name":"Allow","kind":"allow_once"}]}`)
	if _, err := decodeOpenCodePermissionRequest(params); err == nil {
		t.Fatal("oversized permission optionId accepted")
	}
}
