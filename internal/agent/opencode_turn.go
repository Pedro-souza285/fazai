package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
)

const (
	maxOpenCodeAssistantMessages       = 1024
	maxOpenCodePermissionOptions       = 16
	maxOpenCodePermissionOptionIDBytes = 256
	maxOpenCodeIdleDrainFrames         = 16 // commands, options, title and usage, a few times over
)

var (
	errOpenCodeForbiddenWire   = errors.New("agent: OpenCode attempted forbidden tool activity")
	errOpenCodeCancelTimeout   = errors.New("agent: OpenCode did not acknowledge cancellation")
	errOpenCodeToolMapFull     = errors.New("agent: OpenCode session tool call identity map is full")
	errOpenCodeUncertainCancel = errors.New("agent: OpenCode cancellation proof is uncertain")
)

type openCodePromptContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type openCodePromptParams struct {
	SessionID string                  `json:"sessionId"`
	Prompt    []openCodePromptContent `json:"prompt"`
}

// Turn sends one user message through the exact ACP session/prompt request and streams the
// privacy-preserving event grammar on the calling goroutine. The process has a single reader:
// this method itself, serialized by turnSem. Frames left behind a terminal response are not
// discarded; the next Turn inspects them before another prompt can be written.
func (s *OpenCode) Turn(ctx context.Context, text string, fn func(Event)) (Result, error) {
	if fn == nil {
		fn = func(Event) {}
	}
	if strings.TrimSpace(text) == "" {
		return Result{}, errors.New("OpenCode needs a non-empty message")
	}
	select {
	case s.turnSem <- struct{}{}:
	default:
		return Result{}, ErrBusy
	}
	defer func() { <-s.turnSem }()

	if s.Spent() {
		return Result{}, joinOpenCodeTurnError(s.proc.closedErr(), s.proc.Close())
	}
	if ctx.Err() != nil {
		return Result{Cancelled: true}, nil
	}
	if !s.initSent {
		s.initSent = true
		fn(copyOpenCodeInit(s.init))
	}

	// Initialization stops at a response boundary, but the server may already have queued
	// post-response metadata or hostile activity. Inspect every queued frame before writing
	// a prompt; draining here is what makes a late forbidden frame unable to trigger a second turn.
	cancelled, err := s.drainOpenCodeIdle(ctx, s.proc.inbound, fn)
	if cancelled {
		return Result{Cancelled: true}, nil
	}
	if err != nil {
		return Result{}, err
	}

	promptText := text
	if !s.continuityUsed {
		promptText = withContinuity(s.continuity, text)
	}
	// send bounds the complete encoded line too; this precheck keeps an oversize user input
	// from being mistaken for a child failure and needlessly retiring a healthy session.
	if len(promptText)+512 > maxLineBytes {
		return Result{}, errors.New("OpenCode message is too large")
	}
	promptID := json.RawMessage(strconv.FormatUint(s.nextRequestID.Add(1), 10))
	request := openCodeACPRequest{
		JSONRPC: "2.0",
		ID:      promptID,
		Method:  "session/prompt",
		Params: openCodePromptParams{
			SessionID: s.sessionID,
			Prompt:    []openCodePromptContent{{Type: "text", Text: promptText}},
		},
	}
	if err := s.proc.send(ctx, request); err != nil {
		if ctx.Err() != nil {
			if s.Spent() {
				if cerr := s.proc.Close(); cerr != nil {
					return Result{Cancelled: true}, cerr
				}
			}
			return Result{Cancelled: true}, nil
		}
		return Result{}, joinOpenCodeTurnError(err, s.proc.Close())
	}
	return s.runOpenCodeTurn(ctx, promptID, time.Now(), fn, promptText, text)
}

// drainOpenCodeIdle inspects currently queued post-response frames before a prompt. The channel
// is receive-only and parameterized so tests can prove the bound synchronously without sending
// into the live process reader queue. The reader refills it meanwhile, so the cap allows for what
// OpenCode sends after a turn; more than that retires the process rather than racing the reader.
func (s *OpenCode) drainOpenCodeIdle(ctx context.Context, inbound <-chan rpcMessage, fn func(Event)) (bool, error) {
	drained := 0
	for {
		if ctx.Err() != nil {
			return true, nil
		}
		select {
		case msg, ok := <-inbound:
			if !ok {
				return false, joinOpenCodeTurnError(s.proc.closedErr(), s.proc.Close())
			}
			drained++
			if err := s.admitOpenCodeIdleFrame(msg, fn); err != nil {
				return false, err
			}
			if drained >= maxOpenCodeIdleDrainFrames {
				return false, s.failOpenCodeTurn(errors.New("agent: OpenCode pre-prompt metadata queue is not bounded"))
			}
		default:
			return false, nil
		}
	}
}

func joinOpenCodeTurnError(err, cleanupErr error) error {
	if cleanupErr == nil {
		return err
	}
	if err == nil {
		return cleanupErr
	}
	return errors.Join(err, cleanupErr)
}

// failOpenCodeTurn retires the process synchronously after a protocol or transport failure.
// The fixed adapter error is preserved alongside any group-reap/private-root cleanup failure.
func (s *OpenCode) failOpenCodeTurn(err error) error {
	s.proc.fail(err)
	return joinOpenCodeTurnError(err, s.proc.Close())
}

// forbiddenOpenCodeTurn first refuses a client request when there is a response surface, then
// kills before emitting the deliberately empty ForbiddenTool marker. No child-controlled name,
// argument, title or diagnostic is copied into either the event or the returned error.
func (s *OpenCode) forbiddenOpenCodeTurn(msg rpcMessage, fn func(Event)) error {
	if len(msg.ID) != 0 {
		s.refuseACPClientRequest(msg)
	}
	s.proc.fail(errOpenCodeForbiddenWire)
	fn(ForbiddenTool{})
	return joinOpenCodeTurnError(ErrForbiddenTool, s.proc.Close())
}

// admitOpenCodeIdleFrame validates frames already queued before a prompt. Only benign session
// metadata can be admitted there; tool activity is forbidden even when its name is otherwise
// known because it cannot belong to an accepted turn.
func (s *OpenCode) admitOpenCodeIdleFrame(msg rpcMessage, fn func(Event)) error {
	if msg.JSONRPC != "2.0" {
		return s.failOpenCodeTurn(errors.New("agent: OpenCode ACP framing invalid"))
	}
	if msg.Method == "" {
		return s.failOpenCodeTurn(errors.New("agent: OpenCode sent an unexpected response before prompt"))
	}
	if len(msg.ID) != 0 {
		return s.forbiddenOpenCodeTurn(msg, fn)
	}
	if msg.Method != "session/update" {
		return s.failOpenCodeTurn(errors.New("agent: OpenCode sent an unauthorized notification"))
	}
	update, err := decodeOpenCodeSessionUpdate(msg.Params)
	if err != nil || update.SessionID != s.sessionID {
		return s.failOpenCodeTurn(errors.New("agent: OpenCode session update invalid"))
	}
	switch update.Kind {
	case "available_commands_update", "usage_update", "session_info_update":
		return nil // OpenCode may still send the last turn's title or usage
	case "config_option_update":
		if err := s.admitOpenCodeConfigUpdate(update); err != nil {
			return s.failOpenCodeTurn(err)
		}
		return nil
	case "agent_message_chunk", "agent_thought_chunk", "user_message_chunk":
		return s.failOpenCodeTurn(errors.New("agent: OpenCode sent stale pre-prompt activity"))
	default:
		return s.forbiddenOpenCodeTurn(msg, fn)
	}
}

type openCodeTurnState struct {
	activity         bool
	cancelling       bool
	cancelDeadline   time.Time
	interruptTimeout time.Duration
	assistant        map[string][]byte
	assistantOrder   []string
	assistantBytes   int
	sent             map[string]int // bytes of each message already handed on
	lastSent         string
	streaming        string // the message the latest chunk belongs to
}

func newOpenCodeTurnState(interruptTimeout time.Duration) *openCodeTurnState {
	return &openCodeTurnState{interruptTimeout: interruptTimeout, assistant: map[string][]byte{}, sent: map[string]int{}}
}

func (st *openCodeTurnState) ensureCancelDeadline() time.Time {
	if st.cancelDeadline.IsZero() {
		st.cancelDeadline = time.Now().Add(st.interruptTimeout)
	}
	return st.cancelDeadline
}

func (s *OpenCode) noteOpenCodePromptAccepted() {
	// The warm process now carries the replayed history in its own conversation context.
	// It must never be prepended again on this process, including after a safe cancellation.
	s.continuityUsed = true
}

func (st *openCodeTurnState) addAssistantText(id, text string) error {
	if _, ok := st.assistant[id]; !ok {
		if len(st.assistantOrder) >= maxOpenCodeAssistantMessages {
			return errors.New("agent: OpenCode assistant message state is full")
		}
		st.assistant[id] = nil
		st.assistantOrder = append(st.assistantOrder, id)
		st.assistantBytes += len(id)
	}
	st.assistantBytes += len(text)
	if st.assistantBytes > maxLineBytes {
		return errors.New("agent: OpenCode assistant text is too large")
	}
	st.assistant[id] = append(st.assistant[id], text...)
	return nil
}

// flushAssistant hands on every message that grew since the last flush, in order. A message that
// grew after a later one was handed on sends only its new text: the rest is already history.
func (st *openCodeTurnState) flushAssistant(emit func(Event)) {
	for _, id := range st.assistantOrder {
		text := st.assistant[id]
		n, seen := st.sent[id]
		if seen && n == len(text) {
			continue
		}
		st.sent[id] = len(text)
		if seen && id != st.lastSent {
			text = text[n:]
		}
		st.lastSent = id
		emit(AssistantText{ID: id, Text: string(text)})
	}
}

func (s *OpenCode) runOpenCodeTurn(ctx context.Context, promptID json.RawMessage, start time.Time, fn func(Event), wirePrompt, userPrompt string) (Result, error) {
	st := newOpenCodeTurnState(s.interruptTimeout)
	ctxDone := ctx.Done()
	var cancelTimer *time.Timer
	var cancelTimeout <-chan time.Time
	defer func() {
		if cancelTimer != nil {
			cancelTimer.Stop()
		}
	}()

	emit := func(ev Event) {
		if st.cancelling || ctx.Err() != nil {
			return
		}
		fn(ev)
	}
	result := func(cancelled bool, usage Usage) Result {
		return Result{
			SessionID: s.sessionID,
			Duration:  time.Since(start),
			Model:     s.model,
			Cancelled: cancelled,
			Usage:     usage,
		}
	}
	finishKilledCancel := func() (Result, error) {
		cerr := s.proc.Close()
		res := result(true, Usage{})
		if cerr != nil {
			return res, cerr
		}
		return res, nil
	}
	startCancel := func() error {
		if st.cancelling {
			return nil
		}
		st.cancelling = true
		deadline := st.ensureCancelDeadline()
		if err := s.sendOpenCodeCancel(deadline); err != nil {
			s.proc.fail(err)
			return err
		}
		remaining := time.Until(deadline)
		if remaining < 0 {
			remaining = 0
		}
		cancelTimer = time.NewTimer(remaining)
		cancelTimeout = cancelTimer.C
		return nil
	}

	for {
		if !st.cancelling && ctx.Err() != nil {
			if err := startCancel(); err != nil {
				return finishKilledCancel()
			}
		}
		select {
		case msg, ok := <-s.proc.inbound:
			if st.cancelling && !time.Now().Before(st.cancelDeadline) {
				s.proc.fail(errOpenCodeCancelTimeout)
				return finishKilledCancel()
			}
			if !ok {
				closedErr := s.proc.closedErr()
				cerr := s.proc.Close()
				if st.cancelling {
					res := result(true, Usage{})
					if cerr != nil {
						return res, cerr
					}
					return res, nil
				}
				return Result{}, joinOpenCodeTurnError(closedErr, cerr)
			}
			if !st.cancelling && ctx.Err() != nil {
				if err := startCancel(); err != nil {
					return finishKilledCancel()
				}
			}
			if msg.JSONRPC != "2.0" {
				return Result{}, s.failOpenCodeTurn(errors.New("agent: OpenCode ACP framing invalid"))
			}
			if msg.Method != "" {
				var err error
				if len(msg.ID) != 0 {
					err = s.handleOpenCodeClientRequest(ctx, msg, st)
				} else {
					err = s.handleOpenCodeTurnNotification(msg, st, emit)
				}
				if err != nil {
					if errors.Is(err, errOpenCodeForbiddenWire) {
						return Result{}, s.forbiddenOpenCodeTurn(msg, fn)
					}
					return Result{}, s.failOpenCodeTurn(err)
				}
				continue
			}

			if !bytes.Equal(msg.ID, promptID) {
				return Result{}, s.failOpenCodeTurn(errors.New("agent: OpenCode ACP response ordering violation"))
			}
			if msg.Error != nil {
				if st.cancelling || ctx.Err() != nil {
					// Exact v2.5 proves cancellation with a terminal cancelled result, not an error.
					// Any error raced by cancellation is uncertain: retire and report only the cancel.
					s.proc.fail(errOpenCodeUncertainCancel)
					return finishKilledCancel()
				}
				acpErr := newOpenCodeACPError("session/prompt", msg.Error, s.diagCapability, s.sessionID, wirePrompt, userPrompt)
				provider, base, _, modelErr := openCodeSessionModelParts(s.model)
				if modelErr == nil && s.requestedModel != "" && !st.activity && isOpenCodeInvalidModelError(acpErr, provider, base) {
					// The wire knows only the effective provider/base. The typed retry must still
					// name the originally requested reference, including any #variant, and is
					// useful only after the whole process group and private tree are gone.
					return Result{}, joinModelRetryCleanupError(openCodeModelUnavailable(s.requestedModel), s.proc.Close())
				}
				return Result{}, s.failOpenCodeTurn(acpErr)
			}

			terminal, err := decodeOpenCodePromptResult(msg.Result)
			if err != nil {
				return Result{}, s.failOpenCodeTurn(errors.New("agent: OpenCode prompt response invalid"))
			}
			s.noteOpenCodePromptAccepted()
			if len(s.tracker.active) != 0 {
				if st.cancelling {
					s.proc.fail(errOpenCodeUncertainCancel)
					return finishKilledCancel()
				}
				return Result{}, s.failOpenCodeTurn(errors.New("agent: OpenCode terminal response contradicts active tool state"))
			}
			if terminal.StopReason == "cancelled" {
				if !st.cancelling {
					return Result{}, s.failOpenCodeTurn(errors.New("agent: OpenCode reported cancellation without a cancel request"))
				}
				res := result(true, terminal.Usage)
				return res, nil
			}
			if st.cancelling {
				// A non-cancelled terminal after the cancel request cannot prove whether it was
				// already complete or merely raced the notification. Retire the process; the user
				// cancellation itself remains a non-error once reaping is proven.
				s.proc.fail(errOpenCodeUncertainCancel)
				return finishKilledCancel()
			}
			st.flushAssistant(emit)
			res := result(false, terminal.Usage)
			switch terminal.StopReason {
			case "max_tokens", "max_turn_requests":
				return res, &TurnError{
					Subtype: terminal.StopReason,
					Message: "OpenCode stopped before completing the turn",
					Result:  res,
				}
			default:
				return res, nil
			}

		case <-ctxDone:
			ctxDone = nil
		case <-cancelTimeout:
			s.proc.fail(errOpenCodeCancelTimeout)
			return finishKilledCancel()
		}
	}
}

func (s *OpenCode) sendOpenCodeCancel(deadline time.Time) error {
	params, err := json.Marshal(map[string]string{"sessionId": s.sessionID})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	return s.proc.send(ctx, rpcMessage{
		JSONRPC: "2.0",
		Method:  "session/cancel",
		Params:  params,
	})
}

func (s *OpenCode) handleOpenCodeTurnNotification(msg rpcMessage, st *openCodeTurnState, emit func(Event)) error {
	if msg.Method != "session/update" {
		return errors.New("agent: OpenCode sent an unauthorized notification")
	}
	update, err := decodeOpenCodeSessionUpdate(msg.Params)
	if err != nil || update.SessionID != s.sessionID {
		return errors.New("agent: OpenCode session update invalid")
	}
	switch update.Kind {
	case "agent_message_chunk":
		s.noteOpenCodePromptAccepted()
		st.activity = true
		if n := len(st.assistantOrder); n > 0 && st.streaming != update.MessageID {
			st.flushAssistant(emit) // the previous message is complete
		}
		st.streaming = update.MessageID
		if err := st.addAssistantText(update.MessageID, update.Text); err != nil {
			return err
		}
		if update.Text != "" {
			emit(Delta{Text: update.Text})
		}
		return nil
	case "agent_thought_chunk", "usage_update", "session_info_update":
		s.noteOpenCodePromptAccepted()
		st.activity = true
		return nil
	case "tool_call":
		s.noteOpenCodePromptAccepted()
		st.activity = true
		if update.Status != "pending" || !update.HasTitle {
			return errOpenCodeForbiddenWire
		}
		canonical, err := s.tracker.start(update.ToolCallID, update.Name)
		if err != nil {
			if errors.Is(err, errOpenCodeToolMapFull) {
				return err
			}
			return errOpenCodeForbiddenWire
		}
		st.flushAssistant(emit) // what was said before the tool call comes before it
		emit(ToolUse{ID: update.ToolCallID, Name: canonical})
		return nil
	case "tool_call_update":
		s.noteOpenCodePromptAccepted()
		st.activity = true
		if err := s.tracker.update(update.ToolCallID, update.Name, update.Status); err != nil {
			return errOpenCodeForbiddenWire
		}
		return nil
	case "available_commands_update":
		return nil
	case "config_option_update":
		return s.admitOpenCodeConfigUpdate(update)
	default:
		return errOpenCodeForbiddenWire
	}
}

func (s *OpenCode) handleOpenCodeClientRequest(ctx context.Context, msg rpcMessage, st *openCodeTurnState) error {
	if msg.Method != "session/request_permission" {
		return errOpenCodeForbiddenWire
	}
	permission, err := decodeOpenCodePermissionRequest(msg.Params)
	if err != nil || permission.SessionID != s.sessionID {
		return errOpenCodeForbiddenWire
	}
	if _, err := s.tracker.permission(permission.ToolCallID, permission.Name); err != nil {
		return errOpenCodeForbiddenWire
	}
	s.noteOpenCodePromptAccepted()
	st.activity = true

	// Cancellation can race a request that was already queued. Recheck immediately before
	// choosing the approval outcome so no allow_once is written after the user's cancel.
	if !st.cancelling && ctx.Err() == nil {
		return s.sendOpenCodePermissionApproval(ctx, msg, permission.AllowOnceOptionID, st)
	}
	return s.sendOpenCodePermissionRefusal(msg, st)
}

func (s *OpenCode) sendOpenCodePermissionApproval(ctx context.Context, msg rpcMessage, optionID string, st *openCodeTurnState) error {
	approval := openCodeACPPermissionApproval(msg.ID, optionID)
	writeCtx, cancel := context.WithTimeout(ctx, openCodeACPRefuseTimeout)
	err := s.proc.send(writeCtx, approval)
	cancel()
	if err == nil {
		return nil
	}
	if ctx.Err() == nil {
		return err
	}
	// A pre-write cancellation leaves the process warm and proves no approval bytes were
	// sent. Answer the permission with a refusal before the normal cancellation write.
	// If cancellation raced an actual write, send has already spent the process because a
	// partial frame cannot be distinguished; preserve that reaping path unchanged.
	if s.proc.Spent() {
		return nil
	}
	st.ensureCancelDeadline()
	return s.sendOpenCodePermissionRefusal(msg, st)
}

func (s *OpenCode) sendOpenCodePermissionRefusal(msg rpcMessage, st *openCodeTurnState) error {
	deadline := time.Now().Add(openCodeACPRefuseTimeout)
	if !st.cancelDeadline.IsZero() && st.cancelDeadline.Before(deadline) {
		deadline = st.cancelDeadline
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	err := s.proc.send(ctx, openCodeACPRefusal(msg))
	cancel()
	return err
}

type openCodePermissionRequest struct {
	SessionID         string
	ToolCallID        string
	Name              string
	AllowOnceOptionID string
}

// decodeOpenCodePermissionRequest validates the identity and option envelope without retaining
// titles, arguments, locations, diffs or other display payload. allow_always may be present on
// the exact v2.5 wire, but it is never selected; the response names exactly the one allow_once ID.
func decodeOpenCodePermissionRequest(params json.RawMessage) (openCodePermissionRequest, error) {
	trimmed := bytes.TrimSpace(params)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return openCodePermissionRequest{}, errors.New("permission request is not an object")
	}
	var wire struct {
		SessionID string `json:"sessionId"`
		ToolCall  struct {
			ToolCallID string `json:"toolCallId"`
			Name       string `json:"name"`
		} `json:"toolCall"`
		Options []struct {
			OptionID *string `json:"optionId"`
			Name     *string `json:"name"`
			Kind     *string `json:"kind"`
		} `json:"options"`
	}
	if err := json.Unmarshal(params, &wire); err != nil {
		return openCodePermissionRequest{}, err
	}
	if len(wire.Options) == 0 || len(wire.Options) > maxOpenCodePermissionOptions {
		return openCodePermissionRequest{}, errors.New("permission options shape invalid")
	}
	seen := make(map[string]bool, len(wire.Options))
	allowOnce := ""
	allowOnceCount := 0
	for _, option := range wire.Options {
		if option.OptionID == nil || option.Name == nil || option.Kind == nil || *option.OptionID == "" || len(*option.OptionID) > maxOpenCodePermissionOptionIDBytes || seen[*option.OptionID] || !validOpenCodePermissionKind(*option.Kind) {
			return openCodePermissionRequest{}, errors.New("permission option identity invalid")
		}
		seen[*option.OptionID] = true
		if *option.Kind == "allow_once" {
			allowOnceCount++
			allowOnce = *option.OptionID
		}
	}
	if allowOnceCount != 1 {
		return openCodePermissionRequest{}, errors.New("permission request does not have exactly one allow_once option")
	}
	return openCodePermissionRequest{
		SessionID:         wire.SessionID,
		ToolCallID:        wire.ToolCall.ToolCallID,
		Name:              wire.ToolCall.Name,
		AllowOnceOptionID: allowOnce,
	}, nil
}

func validOpenCodePermissionKind(kind string) bool {
	switch kind {
	case "allow_once", "allow_always", "reject_once", "reject_always":
		return true
	default:
		return false
	}
}

func openCodeACPPermissionApproval(id json.RawMessage, optionID string) rpcMessage {
	result, _ := json.Marshal(map[string]any{
		"outcome": map[string]any{"outcome": "selected", "optionId": optionID},
	})
	return rpcMessage{JSONRPC: "2.0", ID: append(json.RawMessage(nil), id...), Result: result}
}

type openCodePromptResult struct {
	StopReason string
	Usage      Usage
}

type openCodePromptUsage struct {
	TotalTokens       *int64 `json:"totalTokens"`
	InputTokens       *int64 `json:"inputTokens"`
	OutputTokens      *int64 `json:"outputTokens"`
	ThoughtTokens     *int64 `json:"thoughtTokens"`
	CachedReadTokens  *int64 `json:"cachedReadTokens"`
	CachedWriteTokens *int64 `json:"cachedWriteTokens"`
}

func decodeOpenCodePromptResult(raw json.RawMessage) (openCodePromptResult, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return openCodePromptResult{}, errors.New("prompt response is not an object")
	}
	var wire struct {
		StopReason string               `json:"stopReason"`
		Usage      *openCodePromptUsage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return openCodePromptResult{}, err
	}
	switch wire.StopReason {
	case "end_turn", "max_tokens", "max_turn_requests", "refusal", "cancelled":
	default:
		return openCodePromptResult{}, errors.New("prompt stop reason invalid")
	}
	var usage Usage
	if wire.Usage != nil {
		u := wire.Usage
		if u.TotalTokens == nil || u.InputTokens == nil || u.OutputTokens == nil ||
			*u.TotalTokens < 0 || *u.InputTokens < 0 || *u.OutputTokens < 0 ||
			(u.ThoughtTokens != nil && *u.ThoughtTokens < 0) ||
			(u.CachedReadTokens != nil && *u.CachedReadTokens < 0) ||
			(u.CachedWriteTokens != nil && *u.CachedWriteTokens < 0) {
			return openCodePromptResult{}, errors.New("prompt usage invalid")
		}
		usage.InputTokens = *u.InputTokens
		usage.OutputTokens = *u.OutputTokens
		if u.CachedReadTokens != nil {
			usage.CacheReadInputTokens = *u.CachedReadTokens
		}
		if u.CachedWriteTokens != nil {
			usage.CacheCreationInputTokens = *u.CachedWriteTokens
		}
	}
	usage.Turns = 1
	return openCodePromptResult{StopReason: wire.StopReason, Usage: usage}, nil
}
