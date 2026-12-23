// Package agent owns one warm, privacy-preserving Claude Code process per conversation.
//
// A Session wraps `claude -p` in stream-json mode with only fazai's MCP tools. It never sends
// screenshots, audio or raw stream JSON anywhere (no disk, no logs): the stream is parsed in
// memory and reduced to typed events.
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

// Options configures a conversation process. Socket and SessionCapability are passed only to the
// fazai MCP child (through its MCP server config); the controller generates and authorizes the
// capability.
type Options struct {
	// Kind selects the agent CLI; empty means Claude. New is the Claude backend and rejects
	// every other kind rather than silently starting the wrong CLI.
	Kind core.AgentKind
	// Executable is the Claude Code CLI; empty means "claude" from PATH. Resolved to an absolute
	// path before the working directory changes.
	Executable string
	// MCPExecutable is the fazai binary that serves `fazai mcp`; empty means this process's own
	// executable.
	MCPExecutable     string
	Socket            string
	SessionCapability string
	// Model and Effort are optional. For Claude and Codex an empty Model keeps the CLI default;
	// for OpenCode it selects the first positive-vision catalog model in fazai's shared default
	// order. Effort is one of low, medium, high, xhigh, max.
	Model  string
	Effort core.Effort
	// OpenCodeFallbackFrom is the complete original OpenCode model reference rejected before any
	// model effect. Only the controller sets it, and only together with an empty Model after that
	// typed rejection: OpenCode then chooses the first different vision-capable catalog base rather
	// than retrying the rejected base or variant. Other backends ignore it.
	OpenCodeFallbackFrom string
	// PromptSuffix is appended verbatim to the shared system prompt, after one blank line.
	PromptSuffix string
	// Continuity is the conversation so far as text only, replayed into the first user message of
	// a replacement process after the previous one was lost or killed.
	Continuity []Entry
	// KnownTools is the daemon registry's exact bare fazai tool inventory. OpenCode requires it
	// because ACP reports no MCP tool catalog; other backends ignore it. Names are canonicalized
	// to mcp__fazai__<name> only after validation.
	KnownTools []string
	// OnInit runs synchronously on the stream reader once init verified the tool allowlist and
	// before any later message (so before any tool call) is admitted. An error kills the session.
	OnInit func(Init) error
	// InterruptTimeout bounds how long a cancelled turn waits for Claude to acknowledge the
	// interrupt and finish before the process is killed. Default 5 s.
	InterruptTimeout time.Duration
	// ShutdownTimeout bounds the graceful stop in Close before the process group is killed.
	// Default 2 s.
	ShutdownTimeout time.Duration
	// Env is the base environment to sanitize; nil means os.Environ().
	Env []string
}

// EntryRole identifies text retained for text-only continuity after process replacement.
type EntryRole string

const (
	RoleUser      EntryRole = "user"
	RoleAssistant EntryRole = "assistant"
	RoleStep      EntryRole = "step"
)

// NormalizeKind resolves the empty settings alias for the default backend.
func NormalizeKind(kind core.AgentKind) core.AgentKind {
	if kind == "" {
		return core.AgentClaude
	}
	return kind
}

// Entry is deliberately text-only: screenshots, tool results and raw stream JSON cannot be
// restored into a replacement process.
type Entry struct {
	Role EntryRole
	Text string
}

// Event is a typed observation from Claude's stream. ToolUse is metadata only; the daemon's MCP
// path performs and reports actual tool execution.
type Event interface {
	agentEvent()
}

// Init is verified session metadata. OnInit runs before this event is delivered, allowing the
// controller to authorize the session capability before any tool event is accepted.
type Init struct {
	SessionID string
	Model     string
	// Tools is the backend's verified admitted tool list: non-empty and mcp__fazai__* only.
	// Claude and Codex report it over init; OpenCode derives it from the daemon's exact KnownTools.
	Tools []string
	// Capabilities are the MCP server names verified to be exactly fazai for the session.
	Capabilities   []string
	PermissionMode string
}

// Delta is an incremental assistant text fragment. After reconciliation it also carries any text
// the stream's final assistant message had beyond the partial deltas, so concatenating a
// message's Deltas always yields its complete text (never a duplicate).
type Delta struct {
	Text string
}

// AssistantText is the complete text so far of one assistant message (by message ID), delivered
// after the deltas it reconciles. Consumers that already accumulated deltas can ignore it unless
// Replace is set, which means the streamed deltas diverged from the final text and Text wins.
type AssistantText struct {
	ID      string
	Text    string
	Replace bool
}

// ToolUse describes a tool call without executing it.
type ToolUse struct {
	ID    string
	Name  string
	Input json.RawMessage
}

// ModelFallback reports that the adapter found the requested model unusable before the turn and
// switched to Effective for it. An empty Effective is the CLI's own default. Model names are
// metadata only; consumers sanitize and bound them again before displaying them.
type ModelFallback struct {
	Requested string
	Effective string
}

func (Init) agentEvent()          {}
func (Delta) agentEvent()         {}
func (AssistantText) agentEvent() {}
func (ToolUse) agentEvent()       {}
func (ModelFallback) agentEvent() {}

// Usage is the token usage reported by Claude Code for a turn.
type Usage struct {
	InputTokens              int64
	CacheCreationInputTokens int64
	CacheReadInputTokens     int64
	OutputTokens             int64
	Turns                    int
}

// Result summarizes a terminal result. Cancelled cancellation is not an error, including when
// the process had to be killed after an interrupt timeout (the Session is then spent).
type Result struct {
	SessionID   string
	Duration    time.Duration
	APIDuration time.Duration
	Model       string
	CostUSD     float64
	Cancelled   bool
	Usage       Usage
}

// ErrClosed reports use after Close or an unrecoverable process exit. The controller should
// create a fresh Session with the conversation's text-only Continuity.
var ErrClosed = errors.New("Claude session is closed")

// ErrBusy reports a Turn started while another is still running on the same Session.
var ErrBusy = errors.New("Claude is already working on a turn")

// ErrModelUnavailable marks a positively identified rejection of the requested model. It is
// never used for process loss, network trouble or an arbitrary error message.
var ErrModelUnavailable = errors.New("agent: the selected model isn't available")

// ModelUnavailableError wraps the backend's ordinary error without changing its text, while
// making the verified model rejection inspectable with errors.Is(err, ErrModelUnavailable).
type ModelUnavailableError struct {
	Model string
	Err   error
}

func (e *ModelUnavailableError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return ErrModelUnavailable.Error()
}

func (e *ModelUnavailableError) Unwrap() error { return e.Err }

func (e *ModelUnavailableError) Is(target error) bool { return target == ErrModelUnavailable }

// joinModelRetryCleanupError joins a startup failure with the proof that its process/group and
// private root are gone. If that proof is absent, a stale model is no longer safe to retry in a
// fresh process: keep only its sanitized text as an ordinary error while preserving the actual
// cleanup error identity for the caller. Non-model startup failures keep their existing identity.
func joinModelRetryCleanupError(err, cleanupErr error) error {
	if cleanupErr == nil {
		return err
	}
	if err == nil {
		return cleanupErr
	}
	if errors.Is(err, ErrModelUnavailable) {
		err = errors.New(err.Error())
	}
	return errors.Join(err, cleanupErr)
}

// TurnError is a terminal Claude result that reports failure (not cancellation). The Session
// stays usable unless it is also spent.
type TurnError struct {
	Subtype string
	Message string
	Result  Result
}

func (e *TurnError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("Claude failed (%s)", e.Subtype)
	}
	return fmt.Sprintf("Claude failed: %s", e.Message)
}
