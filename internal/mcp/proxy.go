package mcp

import "context"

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

// IPCProxy forwards tool operations to the daemon. It injects the session
// capability into tools.call only; the capability never comes from model input.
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
	params.Session = p.session
	var res CallResult
	if err := p.c.Call(ctx, "tools.call", params, &res); err != nil {
		return CallResult{}, err
	}
	if res.Content == nil {
		res.Content = []Content{}
	}
	return res, nil
}
