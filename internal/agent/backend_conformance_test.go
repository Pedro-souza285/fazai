package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// conformanceSession is the small lifecycle surface every subprocess backend shares. The tests
// below exercise real child processes through this interface; backend-specific hooks only read
// the fake's stdio record or classify model behavior that is legitimately backend-specific.
type conformanceSession interface {
	Turn(context.Context, string, func(Event)) (Result, error)
	Done() <-chan struct{}
	Spent() bool
	Close() error
}

type conformanceScenario int

const (
	conformanceWarm conformanceScenario = iota
	conformanceStream
	conformanceTool
	conformanceCancelAck
	conformanceCancelTimeout
	conformanceProcessLoss
	conformanceReplacement
	conformanceModel
)

type conformanceFixture struct {
	session        conformanceSession
	record         string
	streamFinal    string
	streamDeltas   int
	toolID         string
	imagePayload   string
	selectedModel  string
	selectedEffort string
}

type conformanceBackend struct {
	name                string
	newFixture          func(*testing.T, conformanceScenario, []Entry) *conformanceFixture
	requireTurnText     func(*testing.T, *conformanceFixture, int, []Event, string, []Entry)
	requireSelection    func(*testing.T, *conformanceFixture)
	requireModelOutcome func(*testing.T, *conformanceFixture, []Event, Result, error)
}

func backendConformanceTable() []conformanceBackend {
	return []conformanceBackend{
		{
			name:                "claude",
			newFixture:          newClaudeConformanceFixture,
			requireTurnText:     requireClaudeConformanceTurnText,
			requireSelection:    requireClaudeConformanceSelection,
			requireModelOutcome: requireClaudeConformanceModelOutcome,
		},
		{
			name:                "codex",
			newFixture:          newCodexConformanceFixture,
			requireTurnText:     requireCodexConformanceTurnText,
			requireSelection:    requireCodexConformanceSelection,
			requireModelOutcome: requireCodexConformanceModelOutcome,
		},
		{
			name:                "opencode",
			newFixture:          newOpenCodeConformanceFixture,
			requireTurnText:     requireOpenCodeConformanceTurnText,
			requireSelection:    requireOpenCodeConformanceSelection,
			requireModelOutcome: requireOpenCodeConformanceModelOutcome,
		},
	}
}

func conformanceContinuityEntries() []Entry {
	return []Entry{
		{Role: RoleUser, Text: "earlier user text"},
		{Role: RoleStep, Text: "earlier step text"},
		{Role: RoleAssistant, Text: "earlier assistant text"},
	}
}

func newClaudeConformanceFixture(t *testing.T, scenario conformanceScenario, continuity []Entry) *conformanceFixture {
	t.Helper()
	fakeScenario := "basic"
	model := "opus"
	switch scenario {
	case conformanceWarm, conformanceStream, conformanceReplacement:
	case conformanceTool:
		fakeScenario = "toolimage"
	case conformanceCancelAck:
		fakeScenario = "hangonce"
	case conformanceCancelTimeout:
		fakeScenario = "deaf"
	case conformanceProcessLoss:
		fakeScenario = "basiclose"
	case conformanceModel:
		fakeScenario = "modelmachine"
		model = "stale-model"
	default:
		t.Fatalf("unknown Claude conformance scenario %d", scenario)
	}
	sess, rec := startSession(t, fakeScenario, func(o *Options) {
		o.Model = model
		o.Effort = "high"
		o.Continuity = append([]Entry(nil), continuity...)
	})
	return &conformanceFixture{
		session:        sess,
		record:         rec,
		streamFinal:    "Hello world!",
		streamDeltas:   3,
		toolID:         "toolu_1",
		imagePayload:   fakeImagePayload,
		selectedModel:  "opus",
		selectedEffort: "high",
	}
}

func conformanceCodexStreamOps() []map[string]any {
	turnID := "turn-conformance-stream"
	itemID := "agent-conformance-stream"
	started := fakeAgentItem(itemID, "", "")
	final := fakeAgentItem(itemID, "hello streamed world", "final_answer")
	ops := append([]map[string]any{}, validTurnPrefix(turnID)...)
	return append(ops,
		opNotify("item/started", fakeItemParams("item/started", turnID, started)),
		opNotify("item/agentMessage/delta", fakeDeltaParams(turnID, itemID, "hello ")),
		opNotify("item/agentMessage/delta", fakeDeltaParams(turnID, itemID, "streamed")),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, final)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", final))),
	)
}

func conformanceCodexToolOps() []map[string]any {
	turnID := "turn-conformance-tool"
	toolStarted := fakeMCPItem("tool-1", "inProgress", "fazai", "screenshot", nil)
	toolDone := fakeMCPItem("tool-1", "completed", "fazai", "screenshot", fakeMCPImageResult())
	agentStarted := fakeAgentItem("agent-conformance-tool", "", "")
	agentDone := fakeAgentItem("agent-conformance-tool", "done", "final_answer")
	ops := append([]map[string]any{}, validTurnPrefix(turnID)...)
	return append(ops,
		opNotify("item/started", fakeItemParams("item/started", turnID, toolStarted)),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, toolDone)),
		opNotify("item/started", fakeItemParams("item/started", turnID, agentStarted)),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, agentDone)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "completed", toolDone, agentDone))),
	)
}

func conformanceCodexCancelStartOps(turnID string) []map[string]any {
	started := fakeAgentItem("agent-conformance-cancel", "", "")
	ops := append([]map[string]any{}, validTurnPrefix(turnID)...)
	return append(ops,
		opNotify("item/started", fakeItemParams("item/started", turnID, started)),
		opNotify("item/agentMessage/delta", fakeDeltaParams(turnID, "agent-conformance-cancel", "working")),
	)
}

func conformanceCodexCancelAckOps(turnID string) []map[string]any {
	done := fakeAgentItem("agent-conformance-cancel", "late text", "final_answer")
	return []map[string]any{
		opAnswer(map[string]any{}),
		opNotify("item/completed", fakeItemParams("item/completed", turnID, done)),
		opNotify("turn/completed", fakeTurnParams(fakeTurnObject(turnID, "interrupted", done))),
	}
}

func newCodexConformanceFixture(t *testing.T, scenario conformanceScenario, continuity []Entry) *conformanceFixture {
	t.Helper()
	var turns []fakeCodexTurnOps
	switch scenario {
	case conformanceWarm:
		secondLast := fakeTokenUsage{input: 11, cached: 3, written: 2, output: 7}
		secondTotal := fakeTokenUsage{input: 22, cached: 6, written: 4, output: 14}
		turns = []fakeCodexTurnOps{
			{Start: fakeSuccessfulTurnOps("turn-conformance-one", "agent-conformance-one", "first answer")},
			{Start: fakeSuccessfulTurnOpsUsage("turn-conformance-two", "agent-conformance-two", "second answer", secondLast, secondTotal)},
		}
	case conformanceStream:
		turns = []fakeCodexTurnOps{{Start: conformanceCodexStreamOps()}}
	case conformanceTool:
		turns = []fakeCodexTurnOps{{Start: conformanceCodexToolOps()}}
	case conformanceCancelAck:
		turnID := "turn-conformance-cancel-ack"
		turns = []fakeCodexTurnOps{
			{Start: conformanceCodexCancelStartOps(turnID), Interrupt: conformanceCodexCancelAckOps(turnID)},
			{Start: fakeSuccessfulTurnOps("turn-conformance-after-cancel", "agent-conformance-after-cancel", "warm")},
		}
	case conformanceCancelTimeout:
		turnID := "turn-conformance-cancel-timeout"
		turns = []fakeCodexTurnOps{{Start: conformanceCodexCancelStartOps(turnID)}}
	case conformanceProcessLoss:
		turnID := "turn-conformance-loss"
		lossOps := append(append([]map[string]any{}, validTurnPrefix(turnID)...), map[string]any{"op": "exit"})
		turns = []fakeCodexTurnOps{
			{Start: fakeSuccessfulTurnOps("turn-conformance-before-loss", "agent-conformance-before-loss", "before loss answer")},
			{Start: lossOps},
		}
	case conformanceReplacement:
		turns = []fakeCodexTurnOps{{Start: fakeSuccessfulTurnOps("turn-conformance-replacement", "agent-conformance-replacement", "replacement answer")}}
	case conformanceModel:
		turns = []fakeCodexTurnOps{{Start: fakeSuccessfulTurnOps("turn-conformance-model", "agent-conformance-model", "model answer")}}
	default:
		t.Fatalf("unknown Codex conformance scenario %d", scenario)
	}
	mod := func(o *Options) {
		o.Continuity = append([]Entry(nil), continuity...)
		switch scenario {
		case conformanceCancelAck:
			o.InterruptTimeout = 500 * time.Millisecond
		case conformanceCancelTimeout:
			o.InterruptTimeout = 120 * time.Millisecond
		case conformanceModel:
			o.Model = "gone-model"
		}
	}
	sess, rec := newTurnSession(t, turnScriptScenario(t, turns...), mod)
	return &conformanceFixture{
		session:        sess,
		record:         rec,
		streamFinal:    "hello streamed world",
		streamDeltas:   3,
		toolID:         "tool-1",
		imagePayload:   fakeCodexRemoteData,
		selectedModel:  "gpt-5.2-codex",
		selectedEffort: "high",
	}
}

func newOpenCodeConformanceFixture(t *testing.T, scenario conformanceScenario, continuity []Entry) *conformanceFixture {
	t.Helper()
	fakeScenario := "happy"
	switch scenario {
	case conformanceWarm, conformanceStream, conformanceReplacement:
	case conformanceTool:
		fakeScenario = "turn-tool"
	case conformanceCancelAck:
		fakeScenario = "turn-cancel-ack"
	case conformanceCancelTimeout:
		fakeScenario = "turn-cancel-timeout"
	case conformanceProcessLoss:
		fakeScenario = "turn-process-loss-second"
	case conformanceModel:
		fakeScenario = "turn-prompt-invalid-model"
	default:
		t.Fatalf("unknown OpenCode conformance scenario %d", scenario)
	}
	started := startOpenCodeTurnFake(t, fakeScenario, func(o *Options) {
		o.Continuity = append([]Entry(nil), continuity...)
		switch scenario {
		case conformanceCancelAck:
			o.InterruptTimeout = 500 * time.Millisecond
		case conformanceCancelTimeout:
			o.InterruptTimeout = 120 * time.Millisecond
		case conformanceModel:
			o.Model = "provider/good#low"
		}
	})
	return &conformanceFixture{
		session:        started.session,
		record:         started.logPath,
		streamFinal:    "Hello",
		streamDeltas:   2,
		toolID:         "call-1",
		imagePayload:   fakeOpenCodeImagePayload,
		selectedModel:  "provider/good",
		selectedEffort: "medium",
	}
}

func readFakeClaudeUserTexts(t *testing.T, record string) []string {
	t.Helper()
	data, err := os.ReadFile(record + ".input")
	if err != nil {
		t.Fatalf("read fake Claude input record: %v", err)
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil
	}
	var texts []string
	for n, line := range strings.Split(trimmed, "\n") {
		var frame map[string]any
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			t.Fatalf("fake Claude input line %d is invalid: %v", n+1, err)
		}
		if frame["type"] != "user" {
			t.Fatalf("fake Claude input line %d type = %#v", n+1, frame["type"])
		}
		message, ok := frame["message"].(map[string]any)
		if !ok || message["role"] != "user" {
			t.Fatalf("fake Claude input line %d message = %#v", n+1, frame["message"])
		}
		content, ok := message["content"].([]any)
		if !ok || len(content) != 1 {
			t.Fatalf("fake Claude input line %d content parts = %#v, want exactly one text part", n+1, message["content"])
		}
		part, ok := content[0].(map[string]any)
		if !ok || len(part) != 2 || part["type"] != "text" {
			t.Fatalf("fake Claude input line %d part = %#v, want only type=text and text", n+1, content[0])
		}
		text, ok := part["text"].(string)
		if !ok {
			t.Fatalf("fake Claude input line %d text = %#v", n+1, part["text"])
		}
		texts = append(texts, text)
	}
	return texts
}

func requireConformancePromptText(t *testing.T, got, prompt string, entries []Entry) {
	t.Helper()
	if len(entries) == 0 {
		if got != prompt {
			t.Fatalf("turn text = %q, want exactly %q with no continuity", got, prompt)
		}
		return
	}
	if !strings.Contains(got, continuityOpen) || !strings.Contains(got, continuityClose) {
		t.Fatalf("turn text lacks the continuity envelope: %q", got)
	}
	for _, entry := range entries {
		if !strings.Contains(got, entry.Text) {
			t.Fatalf("turn text lacks continuity entry %q: %q", entry.Text, got)
		}
	}
	if !strings.HasSuffix(got, prompt) {
		t.Fatalf("turn text = %q, want suffix %q", got, prompt)
	}
}

func requireClaudeConformanceTurnText(t *testing.T, fix *conformanceFixture, turn int, _ []Event, prompt string, entries []Entry) {
	t.Helper()
	texts := readFakeClaudeUserTexts(t, fix.record)
	if turn >= len(texts) {
		t.Fatalf("fake Claude recorded %d user turns, want turn %d", len(texts), turn+1)
	}
	requireConformancePromptText(t, texts[turn], prompt, entries)
}

func requireCodexConformanceTurnText(t *testing.T, fix *conformanceFixture, turn int, _ []Event, prompt string, entries []Entry) {
	t.Helper()
	_, requests := readFakeCodexRecord(t, fix.record)
	starts := requestsForMethod(requests, "turn/start")
	if turn >= len(starts) {
		t.Fatalf("fake Codex recorded %d turn/start requests, want turn %d", len(starts), turn+1)
	}
	params := starts[turn]["params"].(map[string]any)
	input, ok := params["input"].([]any)
	if !ok || len(input) != 1 {
		t.Fatalf("turn/start input = %#v, want exactly one text part", params["input"])
	}
	part, ok := input[0].(map[string]any)
	if !ok {
		t.Fatalf("turn/start input part = %#v", input[0])
	}
	requireExactKeys(t, "turn/start text input", part, "type", "text")
	if part["type"] != "text" {
		t.Fatalf("turn/start input type = %#v", part["type"])
	}
	text, _ := part["text"].(string)
	requireConformancePromptText(t, text, prompt, entries)
}

func requireOpenCodeConformanceTurnText(t *testing.T, fix *conformanceFixture, turn int, _ []Event, prompt string, entries []Entry) {
	t.Helper()
	texts := openCodePromptTexts(t, readOpenCodeACPLog(t, fix.record))
	if turn >= len(texts) {
		t.Fatalf("fake OpenCode recorded %d prompts, want turn %d", len(texts), turn+1)
	}
	requireConformancePromptText(t, texts[turn], prompt, entries)
}

func requireClaudeConformanceSelection(t *testing.T, fix *conformanceFixture) {
	t.Helper()
	record := readRecord(t, fix.record)
	for flag, want := range map[string]string{"--model": fix.selectedModel, "--effort": fix.selectedEffort} {
		got, ok := argAfter(record.Args, flag)
		if !ok || got != want {
			t.Fatalf("%s = %q (found %v), want %q", flag, got, ok, want)
		}
	}
}

func requireCodexConformanceSelection(t *testing.T, fix *conformanceFixture) {
	t.Helper()
	_, requests := readFakeCodexRecord(t, fix.record)
	starts := requestsForMethod(requests, "turn/start")
	if len(starts) == 0 {
		t.Fatal("no turn/start requests recorded")
	}
	for _, req := range starts {
		params := req["params"].(map[string]any)
		if params["model"] != fix.selectedModel || params["effort"] != fix.selectedEffort {
			t.Fatalf("turn/start selection = model %#v effort %#v, want %q/%q", params["model"], params["effort"], fix.selectedModel, fix.selectedEffort)
		}
	}
}

func requireOpenCodeConformanceSelection(t *testing.T, fix *conformanceFixture) {
	t.Helper()
	sess, ok := fix.session.(*OpenCode)
	if !ok {
		t.Fatalf("OpenCode conformance fixture session is %T", fix.session)
	}
	if sess.Model() != fix.selectedModel || sess.Effort() != fix.selectedEffort {
		t.Fatalf("OpenCode selection = model %q effort %q, want %q/%q", sess.Model(), sess.Effort(), fix.selectedModel, fix.selectedEffort)
	}
}

func requireClaudeConformanceModelOutcome(t *testing.T, fix *conformanceFixture, evs []Event, _ Result, err error) {
	t.Helper()
	if !errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("stale-model error = %v, want ErrModelUnavailable", err)
	}
	var unavailable *ModelUnavailableError
	if !errors.As(err, &unavailable) || unavailable.Model != "stale-model" {
		t.Fatalf("model error = %#v", err)
	}
	for _, ev := range evs {
		switch ev.(type) {
		case Delta, AssistantText:
			t.Fatalf("machine-marked stale-model diagnostic became assistant output: %T %+v", ev, ev)
		}
	}
	record := readRecord(t, fix.record)
	if got, _ := argAfter(record.Args, "--model"); got != "stale-model" {
		t.Fatalf("stale model was not the selected CLI model: %q", got)
	}
	if got, _ := argAfter(record.Args, "--effort"); got != fix.selectedEffort {
		t.Fatalf("effort = %q, want %q", got, fix.selectedEffort)
	}
}

func requireCodexConformanceModelOutcome(t *testing.T, fix *conformanceFixture, evs []Event, res Result, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("native model substitution Turn error: %v", err)
	}
	if errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("native substitution incorrectly typed as ErrModelUnavailable: %v", err)
	}
	var fallbacks []ModelFallback
	for _, ev := range evs {
		if fb, ok := ev.(ModelFallback); ok {
			fallbacks = append(fallbacks, fb)
		}
	}
	if len(fallbacks) != 1 || fallbacks[0].Requested != "gone-model" || fallbacks[0].Effective != fix.selectedModel {
		t.Fatalf("fallback events = %+v", fallbacks)
	}
	if res.Model != fix.selectedModel {
		t.Fatalf("effective result model = %q, want %q", res.Model, fix.selectedModel)
	}
	_, requests := readFakeCodexRecord(t, fix.record)
	starts := requestsForMethod(requests, "turn/start")
	if len(starts) != 1 {
		t.Fatalf("turn/start count = %d", len(starts))
	}
	params := starts[0]["params"].(map[string]any)
	if params["model"] != fix.selectedModel || params["effort"] != fix.selectedEffort {
		t.Fatalf("substituted turn selection = model %#v effort %#v", params["model"], params["effort"])
	}
}

func requireOpenCodeConformanceModelOutcome(t *testing.T, fix *conformanceFixture, evs []Event, _ Result, err error) {
	t.Helper()
	if !errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("stale-model error = %v, want ErrModelUnavailable", err)
	}
	var unavailable *ModelUnavailableError
	if !errors.As(err, &unavailable) || unavailable.Model != "provider/good#low" {
		t.Fatalf("model error = %#v", err)
	}
	if len(evs) != 1 {
		t.Fatalf("pre-effect stale-model events = %#v, want only Init", evs)
	}
	if _, ok := evs[0].(Init); !ok {
		t.Fatalf("pre-effect stale-model first event = %T %#v, want Init", evs[0], evs[0])
	}
	if !fix.session.Spent() {
		t.Fatal("pre-effect stale-model session remains warm")
	}
}

func runConformanceTurn(t *testing.T, sess conformanceSession, text string) ([]Event, Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var evs turnEvents
	res, err := sess.Turn(ctx, text, evs.fn)
	return evs.snapshot(), res, err
}

func requireConformanceTextShape(t *testing.T, evs []Event, wantInits int) (string, AssistantText, int) {
	t.Helper()
	if len(evs) == 0 {
		t.Fatal("no events observed")
	}
	var streamed strings.Builder
	var finals []AssistantText
	initCount := 0
	deltaCount := 0
	seenFinal := false
	for _, ev := range evs {
		switch ev := ev.(type) {
		case Init:
			initCount++
		case Delta:
			if seenFinal {
				t.Fatalf("delta arrived after the final assistant text: events %v", eventTypes(evs))
			}
			deltaCount++
			streamed.WriteString(ev.Text)
		case AssistantText:
			seenFinal = true
			finals = append(finals, ev)
		}
	}
	if initCount != wantInits {
		t.Fatalf("Init count = %d, want %d; events %v", initCount, wantInits, eventTypes(evs))
	}
	if len(finals) != 1 {
		t.Fatalf("AssistantText count = %d, want exactly one; events %v", len(finals), eventTypes(evs))
	}
	final := finals[0]
	if final.ID == "" || final.Text == "" || final.Replace {
		t.Fatalf("final assistant text = %+v", final)
	}
	return streamed.String(), final, deltaCount
}

func requireConformanceReconciledText(t *testing.T, evs []Event, wantInits int) AssistantText {
	t.Helper()
	streamed, final, _ := requireConformanceTextShape(t, evs, wantInits)
	if streamed != final.Text {
		t.Fatalf("concatenated deltas %q differ from final assistant text %q", streamed, final.Text)
	}
	return final
}

func TestBackendConformanceWarmTwoTurnsContinuityAndSelection(t *testing.T) {
	for _, backend := range backendConformanceTable() {
		t.Run(backend.name, func(t *testing.T) {
			entries := conformanceContinuityEntries()
			fix := backend.newFixture(t, conformanceWarm, entries)
			evs1, res1, err := runConformanceTurn(t, fix.session, "first request")
			if err != nil {
				t.Fatalf("first Turn: %v", err)
			}
			evs2, res2, err := runConformanceTurn(t, fix.session, "second request")
			if err != nil {
				t.Fatalf("second Turn: %v", err)
			}
			if res1.SessionID == "" || res1.SessionID != res2.SessionID {
				t.Fatalf("warm turn session ids = %q, %q", res1.SessionID, res2.SessionID)
			}
			if res1.Cancelled || res2.Cancelled || fix.session.Spent() {
				t.Fatalf("warm outcomes cancelled %v/%v spent %v", res1.Cancelled, res2.Cancelled, fix.session.Spent())
			}
			requireConformanceReconciledText(t, evs1, 1)
			requireConformanceReconciledText(t, evs2, 0)
			backend.requireTurnText(t, fix, 0, evs1, "first request", entries)
			backend.requireTurnText(t, fix, 1, evs2, "second request", nil)
			backend.requireSelection(t, fix)
		})
	}
}

func TestBackendConformanceIncrementalDeltaFinalReconciliation(t *testing.T) {
	for _, backend := range backendConformanceTable() {
		t.Run(backend.name, func(t *testing.T) {
			fix := backend.newFixture(t, conformanceStream, nil)
			evs, _, err := runConformanceTurn(t, fix.session, "stream text")
			if err != nil {
				t.Fatalf("Turn: %v", err)
			}
			streamed, final, deltaCount := requireConformanceTextShape(t, evs, 1)
			if streamed != final.Text {
				t.Fatalf("concatenated deltas %q differ from final assistant text %q", streamed, final.Text)
			}
			if final.Text != fix.streamFinal {
				t.Fatalf("final text = %q, want scripted %q", final.Text, fix.streamFinal)
			}
			if deltaCount != fix.streamDeltas {
				t.Fatalf("Delta count = %d, want backend fixture count %d; events %v", deltaCount, fix.streamDeltas, eventTypes(evs))
			}
		})
	}
}

func TestBackendConformanceCanonicalToolUseAndProtocolImageDiscard(t *testing.T) {
	for _, backend := range backendConformanceTable() {
		t.Run(backend.name, func(t *testing.T) {
			fix := backend.newFixture(t, conformanceTool, nil)
			evs, _, err := runConformanceTurn(t, fix.session, "use the screenshot tool")
			if err != nil {
				t.Fatalf("Turn: %v", err)
			}
			requireConformanceReconciledText(t, evs, 1)
			var tools []ToolUse
			for _, ev := range evs {
				if tool, ok := ev.(ToolUse); ok {
					tools = append(tools, tool)
				}
			}
			if len(tools) != 1 {
				t.Fatalf("ToolUse count = %d, events %v", len(tools), eventTypes(evs))
			}
			if tools[0].ID != fix.toolID || tools[0].Name != "mcp__fazai__screenshot" {
				t.Fatalf("ToolUse metadata = %+v", tools[0])
			}
			observed, err := json.Marshal(evs)
			if err != nil {
				t.Fatalf("marshal observed events: %v", err)
			}
			if strings.Contains(string(observed), fix.imagePayload) {
				t.Fatalf("raw protocol image payload reached observer events: %s", observed)
			}
		})
	}
}

type conformanceTurnOutcome struct {
	res Result
	err error
	at  time.Time
}

type conformanceCancelOutcome struct {
	res         Result
	err         error
	cancelSeen  bool
	afterCancel int
	sinceCancel time.Duration
}

func runConformanceCancellation(t *testing.T, sess conformanceSession) conformanceCancelOutcome {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var evs turnEvents
	out := make(chan conformanceTurnOutcome, 1)
	var mu sync.Mutex
	cancelSeen := false
	afterCancel := 0
	var cancelAt time.Time
	go func() {
		res, err := sess.Turn(ctx, "cancel me", func(ev Event) {
			evs.fn(ev)
			mu.Lock()
			if cancelSeen {
				afterCancel++
			}
			if _, ok := ev.(Delta); ok && !cancelSeen {
				cancelSeen = true
				cancelAt = time.Now()
				mu.Unlock()
				cancel()
			} else {
				mu.Unlock()
			}
		})
		out <- conformanceTurnOutcome{res: res, err: err, at: time.Now()}
	}()
	select {
	case got := <-out:
		mu.Lock()
		result := conformanceCancelOutcome{res: got.res, err: got.err, cancelSeen: cancelSeen, afterCancel: afterCancel}
		if cancelSeen {
			result.sinceCancel = got.at.Sub(cancelAt)
		}
		mu.Unlock()
		return result
	case <-time.After(4 * time.Second):
		t.Fatal("cancelled turn did not return")
		return conformanceCancelOutcome{}
	}
}

func requireBoundedCancelOutcome(t *testing.T, outcome conformanceCancelOutcome) {
	t.Helper()
	if outcome.err != nil {
		t.Fatalf("cancelled Turn error: %v", outcome.err)
	}
	if !outcome.cancelSeen {
		t.Fatal("the fixture never reached an incremental delta, so cancellation was not exercised")
	}
	if !outcome.res.Cancelled {
		t.Fatalf("cancelled result = %+v", outcome.res)
	}
	if outcome.afterCancel != 0 {
		t.Fatalf("%d observer events arrived after cancellation", outcome.afterCancel)
	}
	if outcome.sinceCancel > 2*time.Second {
		t.Fatalf("cancellation took %v after the cancel request", outcome.sinceCancel)
	}
}

func TestBackendConformanceCancellation(t *testing.T) {
	for _, backend := range backendConformanceTable() {
		t.Run(backend.name+"/acknowledged", func(t *testing.T) {
			fix := backend.newFixture(t, conformanceCancelAck, nil)
			outcome := runConformanceCancellation(t, fix.session)
			requireBoundedCancelOutcome(t, outcome)
			if fix.session.Spent() {
				t.Fatal("acknowledged cancellation spent the warm process")
			}
			evs, res, err := runConformanceTurn(t, fix.session, "warm follow-up")
			if err != nil {
				t.Fatalf("warm follow-up after cancellation: %v", err)
			}
			if res.Cancelled || res.SessionID != outcome.res.SessionID {
				t.Fatalf("follow-up result = %+v, cancelled result %+v", res, outcome.res)
			}
			requireConformanceReconciledText(t, evs, 0)
		})
		t.Run(backend.name+"/timeout-reaped", func(t *testing.T) {
			fix := backend.newFixture(t, conformanceCancelTimeout, nil)
			outcome := runConformanceCancellation(t, fix.session)
			requireBoundedCancelOutcome(t, outcome)
			if !fix.session.Spent() {
				t.Fatal("unacknowledged cancellation did not spend the process")
			}
			select {
			case <-fix.session.Done():
			default:
				t.Fatal("unacknowledged cancellation returned before the process was reaped")
			}
		})
	}
}

func TestBackendConformanceProcessLossThenReplacementContinuity(t *testing.T) {
	for _, backend := range backendConformanceTable() {
		t.Run(backend.name, func(t *testing.T) {
			lost := backend.newFixture(t, conformanceProcessLoss, nil)
			evs1, res1, err := runConformanceTurn(t, lost.session, "before loss")
			if err != nil {
				t.Fatalf("warm Turn before process loss: %v", err)
			}
			final := requireConformanceReconciledText(t, evs1, 1)
			if res1.SessionID == "" {
				t.Fatalf("warm result before loss = %+v", res1)
			}
			_, _, err = runConformanceTurn(t, lost.session, "lose the process")
			if !errors.Is(err, ErrClosed) {
				t.Fatalf("process loss error = %v, want ErrClosed", err)
			}
			if !lost.session.Spent() {
				t.Fatal("process loss did not spend the session")
			}
			select {
			case <-lost.session.Done():
			case <-time.After(2 * time.Second):
				t.Fatal("lost process was not reaped")
			}

			entries := []Entry{
				{Role: RoleUser, Text: "before loss"},
				{Role: RoleAssistant, Text: final.Text},
				{Role: RoleStep, Text: "text-only step before loss"},
			}
			replacement := backend.newFixture(t, conformanceReplacement, entries)
			evs, _, err := runConformanceTurn(t, replacement.session, "new request")
			if err != nil {
				t.Fatalf("replacement Turn: %v", err)
			}
			requireConformanceReconciledText(t, evs, 1)
			backend.requireTurnText(t, replacement, 0, evs, "new request", entries)
		})
	}
}

func TestBackendConformanceStaleModelClassificationOrSubstitution(t *testing.T) {
	for _, backend := range backendConformanceTable() {
		t.Run(backend.name, func(t *testing.T) {
			fix := backend.newFixture(t, conformanceModel, nil)
			evs, res, err := runConformanceTurn(t, fix.session, "model check")
			backend.requireModelOutcome(t, fix, evs, res, err)
		})
	}
}
