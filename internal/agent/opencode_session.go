package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
)

const (
	openCodeACPInitializeTimeout = 10 * time.Second
	openCodeACPSessionTimeout    = 15 * time.Second
	openCodeACPSelectTimeout     = 10 * time.Second
	openCodeACPRefuseTimeout     = time.Second
	openCodeMaxBareToolName      = 128
)

var (
	openCodeSessionIDPattern = regexp.MustCompile(`^ses_[0-9a-f]{12}[0-9A-Za-z]{14}$`)
	openCodeBareToolPattern  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	// Quoted input or credential keys are enough evidence that the text is a serialized
	// wire fragment rather than a human-readable provider diagnostic.
	openCodeACPErrorSerializedKey = regexp.MustCompile(`(?i)"(?:sessionid|prompt|params|arguments|data|access_token|refresh_token|api[_-]?key|authorization|password|secret|token)"\s*:`)
	// Bracketed prose such as [429] is useful; arrays become object-like evidence when they
	// contain quoted items, separators or nested structures.
	openCodeACPErrorArrayLike = regexp.MustCompile(`\[[^\]]*(?:"|'|,|\{)[^\]]*\]`)
)

// OpenCode is one initialized, isolated `opencode acp` session. The initialization path owns
// the only stream reader; the later Turn implementation uses the unexported helpers and tracker
// here so tool identity is checked before any effect can run. Exact v2.5 source order proves
// session metadata is emitted only after the session/new response. The only legitimate startup
// metadata that can still be queued behind the final selection response is a correlated
// available_commands_update or a configuration-consistent config_option_update; neither carries
// tool effects. Turn must validate exact session correlation and configuration safety for every
// queued or live frame before and while prompting; initialization does not claim that an unread
// post-response frame was inspected.
type OpenCode struct {
	proc *rpcProcess

	sessionID      string
	model          string
	requestedModel string
	effort         string
	mode           string
	// diagCapability is the exact MCP capability, retained only so a child echo of it can be
	// redacted from a terminal diagnostic. Source account credentials are never copied here.
	diagCapability string
	tools          *openCodeToolIndex
	init           Init

	continuity       []Entry
	continuityUsed   bool
	interruptTimeout time.Duration

	selection    openCodeSelection
	hasSelection bool
	configFlight *openCodeConfigFlight

	turnSem  chan struct{}
	tracker  *openCodeToolTracker
	initSent bool

	nextRequestID atomic.Uint64
}

// NewOpenCode prepares the reviewed isolated launch, starts `opencode acp`, performs the
// bounded ACP initialize/session-new handshake and verifies the custom mode, model selection
// and locally supplied fazai inventory before OnInit. No prompt or model effect is started here.
func NewOpenCode(ctx context.Context, opts Options) (*OpenCode, error) {
	return newOpenCode(ctx, opts, prepareOpenCodeLaunch)
}

type openCodePrepareFunc func(context.Context, Options) (*openCodeLaunchSpec, error)
type openCodeProcessStarter func(context.Context, rpcLaunch) (*rpcProcess, error)

func newOpenCode(ctx context.Context, opts Options, prepare openCodePrepareFunc) (*OpenCode, error) {
	return newOpenCodeWithProcessStarter(ctx, opts, prepare, startRPCProcess)
}

func newOpenCodeWithProcessStarter(ctx context.Context, opts Options, prepare openCodePrepareFunc, startProcess openCodeProcessStarter) (*OpenCode, error) {
	toolIndex, err := newOpenCodeToolIndex(opts.KnownTools)
	if err != nil {
		return nil, err
	}
	if prepare == nil {
		return nil, errors.New("agent: no OpenCode launch preparer")
	}
	if startProcess == nil {
		return nil, errors.New("agent: no OpenCode process starter")
	}
	spec, err := prepare(ctx, opts)
	if err != nil {
		return nil, err
	}
	proc, err := startProcess(ctx, rpcLaunch{
		exe:     spec.exe,
		args:    spec.args,
		env:     spec.env,
		cwd:     spec.cwd,
		cleanup: spec.cleanup,
	})
	if err != nil {
		return nil, err
	}
	interruptTimeout := opts.InterruptTimeout
	if interruptTimeout <= 0 {
		interruptTimeout = defaultInterruptTimeout
	}
	s := &OpenCode{
		proc:             proc,
		mode:             "fazai",
		tools:            toolIndex,
		requestedModel:   opts.Model,
		diagCapability:   opts.SessionCapability,
		continuity:       append([]Entry(nil), opts.Continuity...),
		interruptTimeout: interruptTimeout,
		turnSem:          make(chan struct{}, 1),
		tracker:          newOpenCodeToolTracker(toolIndex),
	}
	if err := s.initialize(ctx, spec, opts); err != nil {
		proc.fail(err)
		return nil, joinModelRetryCleanupError(err, proc.Close())
	}
	return s, nil
}

// Done is closed only after the process is reaped, stragglers are killed and the private tree
// cleanup has run.
func (s *OpenCode) Done() <-chan struct{} { return s.proc.Done() }

// Spent reports whether this process can no longer be used.
func (s *OpenCode) Spent() bool { return s.proc.Spent() }

// Close closes ACP stdin, then bounds the graceful exit before killing the whole process group.
func (s *OpenCode) Close() error { return s.proc.Close() }

// Model is the startup-validated effective model selection. It never performs protocol I/O.
func (s *OpenCode) Model() string { return s.model }

// Effort is the startup-validated effective effort selection. It never performs protocol I/O.
func (s *OpenCode) Effort() string { return s.effort }

func (s *OpenCode) initialize(ctx context.Context, spec *openCodeLaunchSpec, opts Options) error {
	selectedProvider, selectedBase, selectedVariant, err := verifiedOpenCodeSpecModelParts(spec, opts)
	if err != nil {
		return err
	}

	var init openCodeInitializeResult
	if err := s.acpCall(ctx, openCodeACPInitializeTimeout, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
		"clientInfo":         map[string]string{"name": "fazai", "version": "dev"},
	}, &init); err != nil {
		return err
	}
	if err := init.validate(); err != nil {
		return s.protocolError("agent: OpenCode initialize isolation proof invalid")
	}

	var created openCodeNewSessionResult
	if err := s.acpCall(ctx, openCodeACPSessionTimeout, "session/new", map[string]any{
		"cwd":        spec.cwd,
		"mcpServers": []any{},
	}, &created); err != nil {
		return err
	}
	if !openCodeSessionIDPattern.MatchString(created.SessionID) {
		return s.protocolError("agent: OpenCode session ID invalid")
	}
	selection, err := validateOpenCodeConfigOptions(created.ConfigOptions)
	if err != nil {
		return s.protocolError("agent: OpenCode session configuration invalid")
	}
	if err := verifyOpenCodeSelectionIsolation(selection); err != nil {
		return s.protocolError("agent: OpenCode session isolation invalid")
	}
	s.sessionID = created.SessionID
	s.selection = selection
	s.hasSelection = true

	selection, err = s.configureOpenCodeSession(ctx, created.SessionID, selection, selectedProvider, selectedBase, selectedVariant, spec.effort, opts.Model)
	if err != nil {
		return err
	}
	s.model = selection.model
	s.effort = selection.effort
	s.mode = selection.mode

	initEvent := Init{
		SessionID:    created.SessionID,
		Model:        selection.model,
		Tools:        s.tools.canonicalNames(),
		Capabilities: []string{mcpServerName},
	}
	s.init = copyOpenCodeInit(initEvent)
	if opts.OnInit != nil {
		if err := opts.OnInit(copyOpenCodeInit(initEvent)); err != nil {
			return fmt.Errorf("the session was not accepted: %w", err)
		}
	}
	return nil
}

// verifiedOpenCodeSpecModelParts proves the internal prepare/initialize handoff before any ACP
// frame is sent. Production preparation always selects a complete vision-catalog model; an empty,
// malformed, user-request-contradicting or fallback-repeating spec is therefore a bug in the fake
// or preparer and fails closed as an ordinary error.
func verifiedOpenCodeSpecModelParts(spec *openCodeLaunchSpec, opts Options) (provider, base, variant string, err error) {
	if spec == nil || spec.model == "" {
		return "", "", "", errors.New("agent: OpenCode launch has no selected model")
	}
	if !validToken(spec.model) {
		return "", "", "", errors.New("agent: OpenCode launch model selection is invalid")
	}
	provider, base, variant, err = openCodeSessionModelParts(spec.model)
	if err != nil {
		return "", "", "", errors.New("agent: OpenCode launch model selection is invalid")
	}
	if opts.Model != "" && spec.model != opts.Model {
		return "", "", "", errors.New("agent: OpenCode launch model contradicts the requested model")
	}
	if opts.OpenCodeFallbackFrom != "" && validToken(opts.OpenCodeFallbackFrom) {
		if _, rejectedBase, rejectErr := openCodeModelReference(opts.OpenCodeFallbackFrom); rejectErr == nil && base == rejectedBase {
			return "", "", "", errors.New("agent: OpenCode launch model retries the rejected model")
		}
	}
	return provider, base, variant, nil
}

// configureOpenCodeSession selects model, then effort through the exact v2.5 ACP configOptions
// surface. The isolated catalog must already have exactly one visible mode and fazai current;
// because that invariant is verified before selection, no mode-switch path is needed here.
// An unsupported effort is ignored. An absent or positively rejected explicit model is typed
// for the controller's safe fallback; catalog-selected defaults keep the same diagnostic ordinary.
func (s *OpenCode) configureOpenCodeSession(ctx context.Context, sessionID string, selection openCodeSelection, requestedProvider, modelBase, modelVariant, configuredEffort, requestedModel string) (openCodeSelection, error) {
	var err error
	if modelBase != "" {
		if !selection.models[modelBase] {
			return selection, openCodeStartupModelUnavailable(requestedModel)
		}
		if selection.model != modelBase {
			selection, err = s.setOpenCodeConfig(ctx, sessionID, selection, "model", modelBase, requestedProvider, requestedModel)
			if err != nil {
				return selection, err
			}
		}
	}
	effort := configuredEffort
	if modelVariant != "" && selection.efforts[modelVariant] {
		effort = modelVariant
	}
	if effort != "" && selection.efforts[effort] && selection.effort != effort {
		selection, err = s.setOpenCodeConfig(ctx, sessionID, selection, "effort", effort, "", "")
		if err != nil {
			return selection, err
		}
	}
	if err := verifyOpenCodeSelectionIsolation(selection); err != nil {
		return selection, s.protocolError("agent: OpenCode session isolation invalid")
	}
	if selection.mode != "fazai" || selection.model != modelBase {
		return selection, s.protocolError("agent: OpenCode selection verification failed")
	}
	if effort != "" && selection.efforts[effort] && selection.effort != effort {
		return selection, s.protocolError("agent: OpenCode effort verification failed")
	}
	return selection, nil
}

func (s *OpenCode) setOpenCodeConfig(ctx context.Context, sessionID string, selection openCodeSelection, id, value, requestedProvider, requestedModel string) (openCodeSelection, error) {
	var response struct {
		ConfigOptions []openCodeConfigOption `json:"configOptions"`
	}
	s.configFlight = &openCodeConfigFlight{id: id, value: value, base: selection}
	err := s.acpCall(ctx, openCodeACPSelectTimeout, "session/set_config_option", map[string]any{
		"sessionId": sessionID,
		"configId":  id,
		"value":     value,
	}, &response)
	s.configFlight = nil
	if err != nil {
		if id == "model" && isOpenCodeInvalidModelError(err, requestedProvider, value) {
			return selection, openCodeStartupModelUnavailable(requestedModel)
		}
		return selection, err
	}
	next, err := validateOpenCodeConfigOptions(response.ConfigOptions)
	if err != nil {
		return selection, s.protocolError("agent: OpenCode session configuration invalid")
	}
	if err := verifyOpenCodeSelectionIsolation(next); err != nil {
		return selection, s.protocolError("agent: OpenCode session isolation invalid")
	}
	if err := verifyOpenCodeSetResponse(selection, next, id, value); err != nil {
		return selection, s.protocolError("agent: OpenCode selection response contradicts request")
	}
	s.selection = next
	s.hasSelection = true
	return next, nil
}

func openCodeModelUnavailable(model string) error {
	return &ModelUnavailableError{Model: model, Err: errors.New("agent: OpenCode model isn't available")}
}

// openCodeStartupModelUnavailable types only the user's explicit request. A catalog-selected
// default or fallback base has no user request to retry safely, so the same diagnostic stays ordinary.
func openCodeStartupModelUnavailable(requestedModel string) error {
	if requestedModel != "" {
		return openCodeModelUnavailable(requestedModel)
	}
	return errors.New("agent: OpenCode model isn't available")
}

// openCodeSessionModelParts reuses the launch package's one model-reference validation path,
// then exposes the separately verified #variant for ACP effort selection.
func openCodeSessionModelParts(model string) (provider, base, variant string, err error) {
	_, variant, _ = strings.Cut(model, "#")
	provider, base, err = openCodeModelReference(model)
	if err != nil {
		return "", "", "", err
	}
	return provider, base, variant, nil
}

func copyOpenCodeInit(in Init) Init {
	in.Tools = append([]string(nil), in.Tools...)
	in.Capabilities = append([]string(nil), in.Capabilities...)
	return in
}

type openCodeInvalidModelProof struct {
	providerID string
	modelID    string
}

type openCodeACPError struct {
	method       string
	code         int
	detail       string
	invalidModel *openCodeInvalidModelProof
}

func (e *openCodeACPError) Error() string {
	text := fmt.Sprintf("agent: OpenCode %s failed with ACP error %d", e.method, e.code)
	if e.detail != "" {
		text += ": " + e.detail
	}
	return text
}

// newOpenCodeACPError keeps only the exact invalid-model proof and a sanitized human-readable
// detail. The wire data object and the unsanitized message string are never retained. Startup
// methods deliberately keep the original generic diagnostic; the detail is narrow to prompts.
func newOpenCodeACPError(method string, wire *rpcError, capability, sessionID string, promptSecrets ...string) *openCodeACPError {
	err := &openCodeACPError{
		method:       method,
		code:         wire.Code,
		invalidModel: openCodeInvalidModelProofFromWire(wire),
	}
	if method == "session/prompt" {
		secrets := append([]string{capability, sessionID}, promptSecrets...)
		err.detail = openCodeSafeACPErrorDetail(wire.Message, secrets...)
	}
	return err
}

func openCodeSafeACPErrorDetail(raw string, secrets ...string) string {
	// Inspect the complete message before sanitizeDiag keeps only its tail: a long prefix can
	// otherwise push a serialized input object outside the scanned suffix. ANSI sequences are
	// stripped first because CSI itself uses square brackets; control removal also keeps those
	// sequences or NUL bytes from splitting a hostile key.
	shape := ansiRE.ReplaceAllString(raw, "")
	shape = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, shape)
	if openCodeUnsafeACPErrorText(shape) {
		return ""
	}
	return sanitizeDiag(shape, secrets...)
}

func openCodeUnsafeACPErrorText(text string) bool {
	return strings.ContainsAny(text, "{}") || openCodeACPErrorSerializedKey.MatchString(text) || openCodeACPErrorArrayLike.MatchString(text)
}

// openCodeInvalidModelProofFromWire recognizes exactly the v2.5 InvalidModelError mapping:
// invalidParams, message `model not found: <value>`, data.modelId equal to that whole value and
// data.providerId present. Only the two compared identifiers survive validation; the raw wire
// message and data object are not retained in the returned error.
func openCodeInvalidModelProofFromWire(err *rpcError) *openCodeInvalidModelProof {
	if err == nil || err.Code != -32602 {
		return nil
	}
	const prefix = "model not found: "
	if !strings.HasPrefix(err.Message, prefix) {
		return nil
	}
	messageModel := strings.TrimPrefix(err.Message, prefix)
	var fields map[string]json.RawMessage
	if json.Unmarshal(err.Data, &fields) != nil || len(fields) != 2 {
		return nil
	}
	var data struct {
		ProviderID string
		ModelID    string
	}
	if json.Unmarshal(fields["providerId"], &data.ProviderID) != nil || json.Unmarshal(fields["modelId"], &data.ModelID) != nil ||
		data.ProviderID == "" || data.ModelID == "" || data.ModelID != messageModel {
		return nil
	}
	return &openCodeInvalidModelProof{providerID: data.ProviderID, modelID: data.ModelID}
}

func isOpenCodeInvalidModelError(err error, provider, value string) bool {
	var acpErr *openCodeACPError
	if !errors.As(err, &acpErr) || acpErr.invalidModel == nil {
		return false
	}
	return acpErr.invalidModel.providerID == provider && acpErr.invalidModel.modelID == value
}

type openCodeACPRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  any             `json:"params"`
}

// acpCall serializes initialization requests itself. While a call is in flight every inbound
// frame is inspected: ACP responses must match the exact raw request ID, only benign session
// metadata notifications may be skipped, and any agent-to-client capability request is first
// explicitly refused and then fails the process closed.
func (s *OpenCode) acpCall(ctx context.Context, timeout time.Duration, method string, params, out any) error {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	id := json.RawMessage(strconv.FormatUint(s.nextRequestID.Add(1), 10))
	if err := s.proc.send(cctx, openCodeACPRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params}); err != nil {
		return err
	}
	for {
		msg, err := s.proc.recv(cctx)
		if err != nil {
			return err
		}
		if msg.JSONRPC != "2.0" {
			return s.protocolError("agent: OpenCode ACP framing invalid")
		}
		if msg.Method != "" {
			if err := s.admitACPMethod(msg); err != nil {
				return err
			}
			continue
		}
		if !bytes.Equal(msg.ID, id) {
			return s.protocolError("agent: OpenCode ACP response ordering violation")
		}
		if msg.Error != nil {
			return newOpenCodeACPError(method, msg.Error, s.diagCapability, s.sessionID)
		}
		if err := json.Unmarshal(msg.Result, out); err != nil {
			return s.protocolError("agent: OpenCode ACP response invalid")
		}
		return nil
	}
}

func (s *OpenCode) protocolError(message string) error {
	err := errors.New(message)
	s.proc.fail(err)
	return err
}

func (s *OpenCode) admitACPMethod(msg rpcMessage) error {
	if len(msg.ID) != 0 {
		s.refuseACPClientRequest(msg)
		return s.protocolError("agent: OpenCode made an unauthorized client request")
	}
	if msg.Method != "session/update" || s.sessionID == "" {
		return s.protocolError("agent: OpenCode sent an unauthorized notification")
	}
	update, err := decodeOpenCodeSessionUpdate(msg.Params)
	if err != nil || update.SessionID != s.sessionID {
		return s.protocolError("agent: OpenCode session update invalid")
	}
	switch update.Kind {
	case "available_commands_update":
		return nil
	case "config_option_update":
		return s.admitOpenCodeConfigUpdate(update)
	default:
		return s.protocolError("agent: OpenCode sent an unauthorized session update before initialization")
	}
}

func (s *OpenCode) admitOpenCodeConfigUpdate(update openCodeSessionUpdate) error {
	if !s.hasSelection {
		return s.protocolError("agent: OpenCode config update arrived before session configuration")
	}
	updated, err := validateOpenCodeConfigOptions(update.ConfigOptions)
	if err != nil {
		return s.protocolError("agent: OpenCode config update invalid")
	}
	if err := verifyOpenCodeSelectionIsolation(updated); err != nil {
		return s.protocolError("agent: OpenCode config update violates isolation")
	}
	if !s.admittedOpenCodeConfigSelection(updated) {
		return s.protocolError("agent: OpenCode config update contradicts the validated selection")
	}
	return nil
}

func (s *OpenCode) refuseACPClientRequest(msg rpcMessage) {
	ctx, cancel := context.WithTimeout(context.Background(), openCodeACPRefuseTimeout)
	_ = s.proc.send(ctx, openCodeACPRefusal(msg))
	cancel()
}

func openCodeACPRefusal(msg rpcMessage) rpcMessage {
	response := rpcMessage{JSONRPC: "2.0", ID: append(json.RawMessage(nil), msg.ID...)}
	if msg.Method == "session/request_permission" {
		response.Result = json.RawMessage(`{"outcome":{"outcome":"cancelled"}}`)
	} else {
		response.Error = &rpcError{Code: -32601, Message: "Method not found"}
	}
	return response
}

type openCodeInitializeResult struct {
	ProtocolVersion int `json:"protocolVersion"`
	AgentInfo       struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"agentInfo"`
	AgentCapabilities struct {
		PromptCapabilities struct {
			Image bool `json:"image"`
		} `json:"promptCapabilities"`
	} `json:"agentCapabilities"`
}

func (r openCodeInitializeResult) validate() error {
	if r.ProtocolVersion != 1 || r.AgentInfo.Name != "OpenCode" || !r.AgentCapabilities.PromptCapabilities.Image {
		return errors.New("invalid initialize response")
	}
	version, ok := parseOpenCodeVersion([]byte(r.AgentInfo.Version))
	if !ok || !openCodeVersionAtLeast(version, openCodeMinPolicyVersion) {
		return errors.New("unsupported OpenCode version")
	}
	return nil
}

type openCodeNewSessionResult struct {
	SessionID     string                 `json:"sessionId"`
	ConfigOptions []openCodeConfigOption `json:"configOptions"`
}

type openCodeConfigValue struct {
	Value string `json:"value"`
	Name  string `json:"name"`
}

type openCodeConfigOption struct {
	ID           string                `json:"id"`
	Type         string                `json:"type"`
	Category     string                `json:"category"`
	CurrentValue string                `json:"currentValue"`
	Options      []openCodeConfigValue `json:"options"`
}

type openCodeSelection struct {
	model   string
	effort  string
	mode    string
	models  map[string]bool
	efforts map[string]bool
	modes   map[string]bool
}

type openCodeConfigFlight struct {
	id    string
	value string
	base  openCodeSelection
}

func validateOpenCodeConfigOptions(options []openCodeConfigOption) (openCodeSelection, error) {
	selection := openCodeSelection{
		models:  map[string]bool{},
		efforts: map[string]bool{},
		modes:   map[string]bool{},
	}
	if len(options) < 2 || len(options) > 3 {
		return selection, errors.New("wrong config option count")
	}
	seen := map[string]bool{}
	for _, option := range options {
		if seen[option.ID] {
			return selection, errors.New("duplicate config option")
		}
		seen[option.ID] = true
		var category string
		switch option.ID {
		case "model":
			category = "model"
		case "effort":
			category = "thought_level"
		case "mode":
			category = "mode"
		default:
			return selection, errors.New("unknown config option")
		}
		if option.Type != "select" || option.Category != category || option.CurrentValue == "" || len(option.Options) == 0 {
			return selection, errors.New("invalid config option shape")
		}
		values := map[string]bool{}
		for _, item := range option.Options {
			if item.Value == "" || item.Name == "" || values[item.Value] {
				return selection, errors.New("invalid config option value")
			}
			values[item.Value] = true
		}
		if !values[option.CurrentValue] {
			return selection, errors.New("current config value is not advertised")
		}
		switch option.ID {
		case "model":
			selection.model = option.CurrentValue
			selection.models = values
		case "effort":
			selection.effort = option.CurrentValue
			selection.efforts = values
		case "mode":
			selection.mode = option.CurrentValue
			selection.modes = values
		}
	}
	if len(selection.models) == 0 || len(selection.modes) == 0 {
		return selection, errors.New("missing model or mode config option")
	}
	return selection, nil
}

func sameOpenCodeCurrentSelection(a, b openCodeSelection) bool {
	return a.mode == b.mode && a.model == b.model && a.effort == b.effort
}

// verifyOpenCodeSetResponse checks the cross-field invariants of v2.5 resolveChange/configOptions:
// an effort switch rewrites only the current model's variant, while an actual model switch keeps a
// prior variant only for the same provider+model. Initialization never sends that same-model switch,
// so every model response here must expose variant reset as default, or no effort option at all.
func verifyOpenCodeSetResponse(before, next openCodeSelection, id, value string) error {
	if (id == "model" && next.model != value) || (id == "effort" && next.effort != value) {
		return errors.New("selected value mismatch")
	}
	if id == "effort" && next.model != before.model {
		return errors.New("effort switch changed the selected model")
	}
	if id != "model" {
		return nil
	}
	if len(next.efforts) == 0 {
		if next.effort != "" {
			return errors.New("model without effort variants still selects an effort")
		}
		return nil
	}
	if next.effort != "default" {
		return errors.New("changed model preserved a non-default effort")
	}
	return nil
}

// admittedOpenCodeConfigSelection accepts either the last response-validated selection or the
// exact target of the config request currently in flight. v2.5 patches its selection ref before
// the server switch, so a catalog/echo fold can legitimately publish the target before that
// request's response; every other current-value contradiction remains fail-closed.
func (s *OpenCode) admittedOpenCodeConfigSelection(updated openCodeSelection) bool {
	if sameOpenCodeCurrentSelection(s.selection, updated) {
		return true
	}
	flight := s.configFlight
	if flight == nil {
		return false
	}
	switch flight.id {
	case "model":
		effort := ""
		if len(updated.efforts) != 0 {
			effort = "default"
		}
		return updated.model == flight.value && updated.effort == effort
	case "effort":
		return updated.model == flight.base.model && updated.effort == flight.value
	default:
		return false
	}
}

// verifyOpenCodeSelectionIsolation is the part of isolation ACP can prove: the only visible
// primary mode is the private custom fazai agent and it is current. ACP intentionally has no
// MCP inventory response; the immutable one-server config plus KnownTools supplies the tool side.
func verifyOpenCodeSelectionIsolation(selection openCodeSelection) error {
	if len(selection.modes) != 1 || !selection.modes["fazai"] || selection.mode != "fazai" {
		return errors.New("visible/current modes are not exactly fazai")
	}
	if selection.model == "" || !selection.models[selection.model] {
		return errors.New("selected model is not advertised")
	}
	if len(selection.efforts) != 0 && !selection.efforts[selection.effort] {
		return errors.New("selected effort is not advertised")
	}
	return nil
}

// openCodeSessionUpdate is the privacy-preserving identity subset of session/update. Raw input,
// output, content and titles are deliberately not represented here.
type openCodeSessionUpdate struct {
	SessionID     string                 `json:"sessionId"`
	Kind          string                 `json:"-"`
	ToolCallID    string                 `json:"-"`
	Name          string                 `json:"-"`
	Status        string                 `json:"-"`
	HasTitle      bool                   `json:"-"`
	MessageID     string                 `json:"-"`
	Text          string                 `json:"-"`
	ConfigOptions []openCodeConfigOption `json:"-"`
}

func decodeOpenCodeSessionUpdate(params json.RawMessage) (openCodeSessionUpdate, error) {
	var wire struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			Kind              string                 `json:"sessionUpdate"`
			ToolCallID        string                 `json:"toolCallId"`
			Name              string                 `json:"name"`
			Status            string                 `json:"status"`
			Title             *string                `json:"title"`
			MessageID         string                 `json:"messageId"`
			Content           json.RawMessage        `json:"content"`
			ConfigOptions     []openCodeConfigOption `json:"configOptions"`
			AvailableCommands json.RawMessage        `json:"availableCommands"`
			Used              *float64               `json:"used"`
			Size              *float64               `json:"size"`
		} `json:"update"`
	}
	if err := json.Unmarshal(params, &wire); err != nil {
		return openCodeSessionUpdate{}, err
	}
	var text string
	switch wire.Update.Kind {
	case "available_commands_update":
		if err := validateOpenCodeAvailableCommands(wire.Update.AvailableCommands); err != nil {
			return openCodeSessionUpdate{}, err
		}
	case "agent_message_chunk", "agent_thought_chunk":
		var content struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if len(wire.Update.Content) == 0 || json.Unmarshal(wire.Update.Content, &content) != nil ||
			wire.Update.MessageID == "" || len(wire.Update.MessageID) > maxOpenCodeMessageIDBytes || content.Type != "text" {
			return openCodeSessionUpdate{}, errors.New("message chunk identity or content shape is invalid")
		}
		text = content.Text
	case "usage_update":
		if wire.Update.Used == nil || wire.Update.Size == nil || *wire.Update.Used < 0 || *wire.Update.Size < 0 {
			return openCodeSessionUpdate{}, errors.New("usage update numbers are invalid")
		}
	}
	return openCodeSessionUpdate{
		SessionID:     wire.SessionID,
		Kind:          wire.Update.Kind,
		ToolCallID:    wire.Update.ToolCallID,
		Name:          wire.Update.Name,
		Status:        wire.Update.Status,
		HasTitle:      wire.Update.Title != nil,
		MessageID:     wire.Update.MessageID,
		Text:          text,
		ConfigOptions: wire.Update.ConfigOptions,
	}, nil
}

// validateOpenCodeAvailableCommands checks only the SDK-required envelope shape. Command names
// and descriptions are untrusted display metadata, so they are dropped here rather than retained.
func validateOpenCodeAvailableCommands(raw json.RawMessage) error {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return errors.New("availableCommands is missing or null")
	}
	var commands []struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
	}
	if err := json.Unmarshal(raw, &commands); err != nil {
		return errors.New("availableCommands is not an array")
	}
	for _, command := range commands {
		if command.Name == nil || command.Description == nil {
			return errors.New("availableCommands entry lacks string identity fields")
		}
	}
	return nil
}

// openCodePermissionIdentity is the identity subset of session/request_permission. The ACP
// wire carries no permission action; v2.5 fills name only by correlating the source tool call,
// so an absent or mismatched name can never be inferred from the display title.
type openCodePermissionIdentity struct {
	SessionID  string
	ToolCallID string
	Name       string
}

func decodeOpenCodePermissionIdentity(params json.RawMessage) (openCodePermissionIdentity, error) {
	var wire struct {
		SessionID string `json:"sessionId"`
		ToolCall  struct {
			ToolCallID string `json:"toolCallId"`
			Name       string `json:"name"`
		} `json:"toolCall"`
	}
	if err := json.Unmarshal(params, &wire); err != nil {
		return openCodePermissionIdentity{}, err
	}
	return openCodePermissionIdentity{SessionID: wire.SessionID, ToolCallID: wire.ToolCall.ToolCallID, Name: wire.ToolCall.Name}, nil
}

type openCodeToolIndex struct {
	wireToCanonical map[string]string
	canonical       []string
}

func newOpenCodeToolIndex(names []string) (*openCodeToolIndex, error) {
	if len(names) == 0 {
		return nil, errors.New("agent: OpenCode requires the local fazai tool inventory")
	}
	index := &openCodeToolIndex{wireToCanonical: make(map[string]string, len(names)), canonical: make([]string, 0, len(names))}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if len(name) > openCodeMaxBareToolName || !openCodeBareToolPattern.MatchString(name) {
			return nil, errors.New("agent: OpenCode local fazai tool inventory has an unsafe name")
		}
		if seen[name] {
			return nil, errors.New("agent: OpenCode local fazai tool inventory has a duplicate name")
		}
		seen[name] = true
		canonical := toolPrefix + name
		index.wireToCanonical["fazai_"+name] = canonical
		index.canonical = append(index.canonical, canonical)
	}
	return index, nil
}

func (i *openCodeToolIndex) canonicalNames() []string {
	return append([]string(nil), i.canonical...)
}

func (i *openCodeToolIndex) canonicalForWire(wire string) (string, bool) {
	canonical, ok := i.wireToCanonical[wire]
	return canonical, ok
}

const (
	// ACP declares toolCallId unique within a session, so completion tombstones cannot be
	// reset for a warm turn. The bound retires the session instead of making an old ID
	// replayable after memory pressure.
	maxOpenCodeTrackedCallsPerSession = 4096
	maxOpenCodeToolCallIDBytes        = 256
	maxOpenCodeMessageIDBytes         = 256
)

type openCodeTrackedCall struct {
	wireName       string
	canonical      string
	status         string
	permissionSeen bool
}

// openCodeToolTracker is the identity map for the whole ACP session. It stores no arguments,
// results, titles or other payload. Permission identity is accepted once per active call because
// v2.5's MCP executor performs its one permission assertion before invoking the MCP tool.
type openCodeToolTracker struct {
	index     *openCodeToolIndex
	active    map[string]openCodeTrackedCall
	completed map[string]bool
	started   int
}

func newOpenCodeToolTracker(index *openCodeToolIndex) *openCodeToolTracker {
	return &openCodeToolTracker{index: index, active: map[string]openCodeTrackedCall{}, completed: map[string]bool{}}
}

func (t *openCodeToolTracker) start(id, wireName string) (string, error) {
	if id == "" {
		return "", errors.New("agent: OpenCode tool call has no ID")
	}
	if len(id) > maxOpenCodeToolCallIDBytes {
		return "", errors.New("agent: OpenCode tool call ID is too long")
	}
	canonical, ok := t.index.canonicalForWire(wireName)
	if !ok {
		return "", errors.New("agent: OpenCode tool call is not a known fazai tool")
	}
	if _, exists := t.active[id]; exists || t.completed[id] {
		return "", errors.New("agent: OpenCode duplicate tool call ID")
	}
	if t.started >= maxOpenCodeTrackedCallsPerSession {
		return "", errOpenCodeToolMapFull
	}
	t.started++
	t.active[id] = openCodeTrackedCall{wireName: wireName, canonical: canonical, status: "pending"}
	return canonical, nil
}

// update validates the state part of a tool_call_update. The exact v2.5 wire is partial:
// metadata-only updates may omit status, progress repeats in_progress, malformed input can fail
// before execution, and a local fazai MCP completion is only legitimate after in_progress.
func (t *openCodeToolTracker) update(id, wireName, status string) error {
	call, ok := t.active[id]
	if !ok {
		return errors.New("agent: OpenCode tool update does not correlate to an active tool call")
	}
	if wireName != "" && wireName != call.wireName {
		return errors.New("agent: OpenCode tool update identity mismatch")
	}
	if status == "" {
		return nil
	}
	switch status {
	case "in_progress":
		if call.status != "pending" && call.status != "in_progress" {
			return errors.New("agent: OpenCode tool state transition invalid")
		}
		call.status = status
		t.active[id] = call
		return nil
	case "failed":
		if call.status != "pending" && call.status != "in_progress" {
			return errors.New("agent: OpenCode tool state transition invalid")
		}
	case "completed":
		if call.status != "in_progress" {
			return errors.New("agent: OpenCode tool completion before execution")
		}
	default:
		return errors.New("agent: OpenCode tool status invalid")
	}
	delete(t.active, id)
	t.completed[id] = true
	return nil
}

func (t *openCodeToolTracker) permission(id, wireName string) (string, error) {
	call, ok := t.active[id]
	if !ok {
		return "", errors.New("agent: OpenCode permission request does not correlate to an active tool call")
	}
	if wireName == "" || wireName != call.wireName {
		return "", errors.New("agent: OpenCode permission request tool identity mismatch")
	}
	if call.permissionSeen {
		return "", errors.New("agent: OpenCode duplicate permission request for tool call")
	}
	call.permissionSeen = true
	t.active[id] = call
	return call.canonical, nil
}
