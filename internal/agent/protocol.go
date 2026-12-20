package agent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
)

// maxLineBytes bounds one stream-json line. The MCP layer caps a tool result at 8 MiB and a
// base64 image grows by a third plus JSON framing, so 12 MiB leaves room for the largest
// legitimate tool-result line while a runaway line cannot exhaust memory. Together with the
// small inbound queue this bounds the parsed data held in memory.
const maxLineBytes = 12 << 20

// errLineTooLong fails the session closed: the stream can no longer be trusted to be framed.
var errLineTooLong = errors.New("Claude sent an oversized message")

// lineReader reads newline-delimited lines of any length up to its limit.
type lineReader struct {
	r   *bufio.Reader
	buf []byte
	max int
}

func newLineReader(r io.Reader, max int) *lineReader {
	return &lineReader{r: bufio.NewReaderSize(r, 64<<10), max: max}
}

// next returns the next non-empty line without its newline. The slice is valid until the next
// call. At EOF it returns any unterminated final line first, then io.EOF.
func (l *lineReader) next() ([]byte, error) {
	for {
		if cap(l.buf) > 4<<20 {
			l.buf = nil // do not pin the memory of one huge line
		}
		l.buf = l.buf[:0]
		for {
			chunk, err := l.r.ReadSlice('\n')
			l.buf = append(l.buf, chunk...)
			if len(l.buf) > l.max {
				return nil, errLineTooLong
			}
			if err == bufio.ErrBufferFull {
				continue
			}
			if err != nil {
				if err == io.EOF && len(bytes.TrimSpace(l.buf)) > 0 {
					return bytes.TrimSpace(l.buf), nil
				}
				return nil, err
			}
			break
		}
		if line := bytes.TrimSpace(l.buf); len(line) > 0 {
			return line, nil
		}
	}
}

// header is decoded first so large payloads (tool-result images) are not parsed twice.
type header struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
}

type mcpServerInfo struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

type initMsg struct {
	SessionID      string          `json:"session_id"`
	Model          string          `json:"model"`
	Tools          []string        `json:"tools"`
	MCPServers     []mcpServerInfo `json:"mcp_servers"`
	PermissionMode string          `json:"permissionMode"`
	APIKeySource   string          `json:"apiKeySource"`
}

type streamMsg struct {
	ParentToolUseID json.RawMessage `json:"parent_tool_use_id"`
	Event           struct {
		Type    string `json:"type"`
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
		ContentBlock struct {
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"content_block"`
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	} `json:"event"`
}

type contentBlock struct {
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type assistantMsg struct {
	UUID              string          `json:"uuid"`
	ParentToolUseID   json.RawMessage `json:"parent_tool_use_id"`
	Error             string          `json:"error"`
	IsAPIErrorMessage bool            `json:"is_api_error_message"`
	Message           struct {
		ID      string         `json:"id"`
		Error   string         `json:"error"`
		Content []contentBlock `json:"content"`
	} `json:"message"`
}

type resultMsg struct {
	Subtype       string  `json:"subtype"`
	IsError       bool    `json:"is_error"`
	Result        string  `json:"result"`
	DurationMS    float64 `json:"duration_ms"`
	DurationAPIMS float64 `json:"duration_api_ms"`
	NumTurns      int     `json:"num_turns"`
	SessionID     string  `json:"session_id"`
	TotalCostUSD  float64 `json:"total_cost_usd"`
	Usage         struct {
		InputTokens              int64 `json:"input_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		OutputTokens             int64 `json:"output_tokens"`
	} `json:"usage"`
}

type controlResponseMsg struct {
	Response struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
		Error     string `json:"error"`
	} `json:"response"`
}

type controlRequestMsg struct {
	RequestID string `json:"request_id"`
	Request   struct {
		Subtype  string          `json:"subtype"`
		ToolName string          `json:"tool_name"`
		Input    json.RawMessage `json:"input"`
	} `json:"request"`
}

// isNested reports a message belonging to a nested agent. fazai starts none, so nested activity
// means Claude is doing something fazai did not ask for and the session fails closed.
func isNested(parent json.RawMessage) bool {
	p := bytes.TrimSpace(parent)
	return len(p) > 0 && !bytes.Equal(p, []byte("null"))
}

// isToolBlock reports content block types that invoke a tool (tool_use, server_tool_use, ...).
func isToolBlock(typ string) bool { return strings.HasSuffix(typ, "tool_use") }

// subscriptionSources are the apiKeySource values that mean no API key is in use. The CLI
// documents 'none' (claude.ai OAuth login, bearer token or cloud provider); 'oauth' is a legacy
// member current CLIs never emit. 'ANTHROPIC_API_KEY', 'apiKeyHelper', '/login managed key' and
// the legacy user/project/org/temporary all mean API-key billing, and anything unknown is
// refused rather than guessed.
var subscriptionSources = map[string]bool{"none": true, "oauth": true}

// verifyInit fails closed unless Claude runs exactly as asked: a non-empty tool list made only
// of mcp__fazai__* tools (so no built-in leaked in), exactly one MCP server which is fazai and
// connected, a permission mode that does not auto-approve, and no API-key billing.
func verifyInit(m initMsg) (Init, error) {
	if len(m.Tools) == 0 {
		return Init{}, errors.New("Claude reported no tools; the fazai MCP server did not load")
	}
	for _, t := range m.Tools {
		if !strings.HasPrefix(t, toolPrefix) || len(t) == len(toolPrefix) {
			return Init{}, fmt.Errorf("Claude reported an unexpected tool %q", clip(t, 60))
		}
	}
	if len(m.MCPServers) != 1 {
		return Init{}, fmt.Errorf("Claude reported %d MCP servers instead of fazai alone", len(m.MCPServers))
	}
	srv := m.MCPServers[0]
	if srv.Name != mcpServerName {
		return Init{}, fmt.Errorf("Claude loaded an unexpected MCP server %q", clip(srv.Name, 60))
	}
	if !strings.EqualFold(srv.Status, "connected") {
		return Init{}, fmt.Errorf("the fazai MCP server is %q, not connected", clip(srv.Status, 40))
	}
	switch m.PermissionMode {
	case "default", "manual":
	default:
		return Init{}, fmt.Errorf("Claude is in permission mode %q", clip(m.PermissionMode, 40))
	}
	if !subscriptionSources[m.APIKeySource] {
		return Init{}, fmt.Errorf("Claude is not using the subscription login (credential source %q)", clip(m.APIKeySource, 40))
	}
	return Init{
		SessionID:      m.SessionID,
		Model:          m.Model,
		Tools:          append([]string(nil), m.Tools...),
		Capabilities:   []string{srv.Name},
		PermissionMode: m.PermissionMode,
	}, nil
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// msToDuration converts Claude's fractional milliseconds to a Duration at nanosecond
// precision. It reports false for negative, non-finite or overflowing values; zero (a missing
// field) is valid.
func msToDuration(ms float64) (time.Duration, bool) {
	if math.IsNaN(ms) || math.IsInf(ms, 0) || ms < 0 {
		return 0, false
	}
	ns := math.Round(ms * float64(time.Millisecond))
	if ns >= math.MaxInt64 {
		return 0, false
	}
	return time.Duration(ns), true
}

// validate rejects a result whose numbers cannot be real: they feed usage and billing
// displays, so a malformed one fails the session instead of being silently corrected.
func (m resultMsg) validate() error {
	if _, ok := msToDuration(m.DurationMS); !ok {
		return errors.New("Claude sent an invalid duration")
	}
	if _, ok := msToDuration(m.DurationAPIMS); !ok {
		return errors.New("Claude sent an invalid API duration")
	}
	if math.IsNaN(m.TotalCostUSD) || math.IsInf(m.TotalCostUSD, 0) || m.TotalCostUSD < 0 {
		return errors.New("Claude sent an invalid cost")
	}
	u := m.Usage
	if m.NumTurns < 0 || u.InputTokens < 0 || u.CacheCreationInputTokens < 0 || u.CacheReadInputTokens < 0 || u.OutputTokens < 0 {
		return errors.New("Claude sent invalid usage numbers")
	}
	return nil
}

// toResult converts a validated terminal result message.
func (m resultMsg) toResult(model string) Result {
	dur, _ := msToDuration(m.DurationMS)
	api, _ := msToDuration(m.DurationAPIMS)
	return Result{
		SessionID:   m.SessionID,
		Duration:    dur,
		APIDuration: api,
		Model:       model,
		CostUSD:     m.TotalCostUSD,
		Usage: Usage{
			InputTokens:              m.Usage.InputTokens,
			CacheCreationInputTokens: m.Usage.CacheCreationInputTokens,
			CacheReadInputTokens:     m.Usage.CacheReadInputTokens,
			OutputTokens:             m.Usage.OutputTokens,
			Turns:                    m.NumTurns,
		},
	}
}

// reconciler turns partial deltas plus the assistant messages into a stream without duplicated
// text. Claude Code may emit one assistant event per content block of the same message ID
// (per-block), or repeat the text accumulated so far (cumulative), or repeat an event; the
// text already streamed decides which reading fits.
type reconciler struct {
	id        string
	streamed  []byte
	confirmed string
}

func (r *reconciler) messageStart(id string) {
	r.id, r.streamed, r.confirmed = id, r.streamed[:0], ""
}

// delta records a streamed text fragment and returns it as an event.
func (r *reconciler) delta(text string) Event {
	r.streamed = append(r.streamed, text...)
	return Delta{Text: text}
}

// score rates how well candidate full text x agrees with what was streamed: 3 equal, 2 already
// streamed (a prefix), 1 extends the stream, 0 contradicts it.
func score(streamed, x string) int {
	switch {
	case x == streamed:
		return 3
	case strings.HasPrefix(streamed, x):
		return 2
	case strings.HasPrefix(x, streamed):
		return 1
	}
	return 0
}

// assistant reconciles the text of one assistant event with what was streamed. It returns the
// events to emit: a Delta for any text that was not streamed, then the AssistantText.
func (r *reconciler) assistant(id, text string) []Event {
	if id != "" && id != r.id {
		r.messageStart(id)
	}
	if text == "" {
		return nil
	}
	streamed := string(r.streamed)
	full := text
	if r.confirmed != "" {
		perBlock := r.confirmed + text
		full = perBlock
		if strings.HasPrefix(text, r.confirmed) {
			cs, ps := score(streamed, text), score(streamed, perBlock)
			// Tie: text that strictly grows on what we have is cumulative.
			if cs > ps || (cs == ps && len(text) > len(r.confirmed)) {
				full = text
			}
		}
	}
	r.confirmed = full
	var out []Event
	replace := false
	switch {
	case strings.HasPrefix(streamed, full):
		// Everything was streamed already (deltas may even be ahead of this event).
	case strings.HasPrefix(full, streamed):
		out = append(out, Delta{Text: full[len(streamed):]})
		r.streamed = append(r.streamed[:0], full...)
	default:
		replace = true
		r.streamed = append(r.streamed[:0], full...)
	}
	return append(out, AssistantText{ID: r.id, Text: full, Replace: replace})
}
