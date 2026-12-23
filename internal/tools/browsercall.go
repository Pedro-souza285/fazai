package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/browser"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

const (
	browserDisconnectedMessage = "Browser extension is not connected"
	maxBrowserTextLen          = 64 << 10
)

// browserRequest is one validated browser protocol command plus the human-facing step text.
type browserRequest struct {
	name    string
	method  string
	payload any
	title   string
	detail  string
	// convert turns the protocol reply into the MCP result; nil means read its "text" field.
	convert func(context.Context, json.RawMessage) (mcp.CallResult, error)
}

// prepareBrowserCall captures the registry generation and browser connection when the call is
// prepared. Run revalidates context, generation and the exact session before calling the bridge,
// and again before returning its result, so a reset, cancel or reconnected profile can never act
// on stale grounding or hand back a result from a superseded session.
func prepareBrowserCall(r *Registry, bridge *browser.Bridge, req browserRequest, args map[string]any) (Prepared, error) {
	raw, err := json.Marshal(req.payload)
	if err != nil {
		return Prepared{}, fmt.Errorf("tools: %s: encode arguments: %w", req.name, err)
	}
	if bridge == nil {
		return Prepared{}, errors.New(browserDisconnectedMessage)
	}
	// Capture generation before asking the bridge about the session, so a Reset that lands while
	// Connection is running is still detected at Run/result time.
	gen := r.generation()
	connection, err := bridge.Connection()
	if err != nil {
		return Prepared{}, browserToolError(req.name, err)
	}
	if r.generation() != gen {
		return Prepared{}, fmt.Errorf("tools: %s: conversation reset since this call was prepared; prepare again", req.name)
	}
	step := core.Step{Tool: req.name, Title: req.title, Detail: stepDetail(req.detail, args)}
	convert := req.convert
	return Prepared{Step: step, Run: func(ctx context.Context) (mcp.CallResult, error) {
		if err := verifyBrowserCall(ctx, r, bridge, req.name, gen, connection); err != nil {
			return mcp.CallResult{}, err
		}
		reply, err := bridge.Call(ctx, connection, req.method, raw)
		if err != nil {
			return mcp.CallResult{}, browserToolError(req.name, err)
		}
		verify := func() error { return verifyBrowserReply(ctx, r, bridge, req, gen, connection) }
		if err := verify(); err != nil {
			return mcp.CallResult{}, err
		}
		if convert != nil {
			out, err := convert(ctx, reply)
			if err != nil {
				return mcp.CallResult{}, browserToolError(req.name, err)
			}
			if err := verify(); err != nil {
				return mcp.CallResult{}, err
			}
			return out, nil
		}
		out, err := browserTextResult(req.name, reply)
		if err != nil {
			return mcp.CallResult{}, err
		}
		if err := verify(); err != nil {
			return mcp.CallResult{}, err
		}
		return out, nil
	}}, nil
}

// verifyBrowserReply checks that a reply still belongs to this conversation. A read must also come
// from the current connection; an action that was carried out reports its result even when the
// connection went right after it, or the model would do it again.
func verifyBrowserReply(ctx context.Context, r *Registry, bridge *browser.Bridge, req browserRequest, gen uint64, connection string) error {
	if !browser.Mutates(req.method) {
		return verifyBrowserCall(ctx, r, bridge, req.name, gen, connection)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.generation() != gen {
		return fmt.Errorf("tools: %s: conversation reset since this call was prepared; prepare again", req.name)
	}
	return nil
}

func verifyBrowserCall(ctx context.Context, r *Registry, bridge *browser.Bridge, name string, gen uint64, connection string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.generation() != gen {
		return fmt.Errorf("tools: %s: conversation reset since this call was prepared; prepare again", name)
	}
	current, err := bridge.Connection()
	if err != nil {
		return browserToolError(name, err)
	}
	if current != connection {
		return fmt.Errorf("tools: %s: browser connection changed since this call was prepared; prepare again", name)
	}
	// Connection may have taken a moment; catch a reset or cancel that raced it.
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.generation() != gen {
		return fmt.Errorf("tools: %s: conversation reset since this call was prepared; prepare again", name)
	}
	return nil
}

// browserToolError keeps the exact disconnected message and raw context errors, and wraps other
// failures with the tool name for context.
func browserToolError(name string, err error) error {
	if err == nil {
		return nil
	}
	switch {
	case err.Error() == browserDisconnectedMessage:
		return errors.New(browserDisconnectedMessage)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	default:
		return fmt.Errorf("tools: %s: %w", name, err)
	}
}

// browserTextResult reads the required "text" string from a protocol result object. Extra result
// fields (ids, tabs, urls) are not exposed to the model.
func browserTextResult(name string, raw json.RawMessage) (mcp.CallResult, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return mcp.CallResult{}, fmt.Errorf("tools: %s: malformed browser result", name)
	}
	textRaw, ok := object["text"]
	if !ok {
		return mcp.CallResult{}, fmt.Errorf("tools: %s: browser result is missing text", name)
	}
	var text *string
	if err := json.Unmarshal(textRaw, &text); err != nil || text == nil {
		return mcp.CallResult{}, fmt.Errorf("tools: %s: browser result text must be a string", name)
	}
	if len(*text) > maxBrowserTextLen {
		return mcp.CallResult{}, fmt.Errorf("tools: %s: browser result text is larger than %d bytes", name, maxBrowserTextLen)
	}
	if !utf8.ValidString(*text) {
		return mcp.CallResult{}, fmt.Errorf("tools: %s: browser result text is not valid UTF-8", name)
	}
	return textResult(*text), nil
}
