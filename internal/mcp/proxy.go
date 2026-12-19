package mcp

import (
	"context"
	"crypto/rand"
	"time"
)

// Proxy executes tool operations for the server: the daemon over IPC in
// `fazai mcp`, or a fake in tests.
type Proxy interface {
	ListTools(ctx context.Context) ([]Tool, error)
	CallTool(ctx context.Context, p CallParams) (CallResult, error)
}

// Caller is the part of *ipc.Client the proxy needs.
type Caller interface {
	Call(ctx context.Context, method string, params, out any) error
}

// cancelTimeout bounds the best-effort tools.cancel sent when a call's
// context is canceled.
const cancelTimeout = time.Second

// IPCProxy forwards tool operations to the daemon. It injects the session
// capability and a fresh unpredictable request id into tools.call only; neither
// ever comes from model input.
type IPCProxy struct {
	c       Caller
	session string
}

// NewIPCProxy wraps an IPC client; session is the FAZAI_MCP_SESSION capability.
func NewIPCProxy(c Caller, session string) *IPCProxy {
	return &IPCProxy{c: c, session: session}
}

func (p *IPCProxy) ListTools(ctx context.Context) ([]Tool, error) {
	var res listResult
	if err := p.c.Call(ctx, "tools.list", nil, &res); err != nil {
		return nil, err
	}
	if res.Tools == nil {
		res.Tools = []Tool{}
	}
	return res.Tools, nil
}

func (p *IPCProxy) CallTool(ctx context.Context, params CallParams) (CallResult, error) {
	// Admit nothing pre-canceled: *ipc.Client would still write the request,
	// and a call that never left has nothing to cancel.
	if err := ctx.Err(); err != nil {
		return CallResult{}, err
	}
	params.Session = p.session
	params.RequestID = rand.Text()
	var res CallResult
	err := p.c.Call(ctx, "tools.call", params, &res)
	if err != nil {
		if ctx.Err() != nil {
			// The call may still be running daemon-side; ask it to stop with a
			// fresh bounded context. Best-effort: the original error is kept.
			cctx, cancel := context.WithTimeout(context.Background(), cancelTimeout)
			_ = p.c.Call(cctx, "tools.cancel", CancelParams{Session: p.session, RequestID: params.RequestID}, nil)
			cancel()
		}
		return CallResult{}, err
	}
	if res.Content == nil {
		res.Content = []Content{}
	}
	return res, nil
}
