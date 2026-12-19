package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

// MaxMessageBytes bounds one inbound line. Oversize lines are drained to the
// next newline so the stream resynchronizes.
const MaxMessageBytes = 8 << 20

// ProtocolVersion is reported when a client sends none; a requested version is
// echoed back instead.
const ProtocolVersion = "2025-06-18"

// ServerVersion is reported in serverInfo; cmd/fazai sets the build version.
var ServerVersion = "dev"

var errTooLong = errors.New("message exceeds the 8 MiB limit")

// Serve speaks MCP JSON-RPC over newline-delimited in/out until EOF or ctx.
// Requests are handled concurrently; replies are serialized on out. Nothing is
// written to out but replies, and nothing is logged. If in is an io.Closer it
// is closed when ctx ends so a blocked read wakes up.
func Serve(ctx context.Context, in io.Reader, out io.Writer, proxy Proxy) error {
	ctx, cancel := context.WithCancel(ctx)
	s := &server{
		ctx: ctx, in: bufio.NewReaderSize(in, 64<<10),
		enc: json.NewEncoder(out), proxy: proxy, pending: map[string]context.CancelFunc{},
	}
	if c, ok := in.(io.Closer); ok {
		done := make(chan struct{})
		defer close(done)
		go func() {
			select {
			case <-ctx.Done():
				_ = c.Close()
			case <-done:
			}
		}()
	}
	// Cancel in-flight calls before waiting for them: a blocked call (e.g. an
	// approval wait) must not hold Serve open after the client is gone.
	defer func() {
		cancel()
		s.wg.Wait()
	}()
	for {
		line, err := s.readLine()
		if errors.Is(err, errTooLong) {
			s.writeErr(nil, codeInvalidRequest, errTooLong.Error())
			continue
		}
		if len(bytes.TrimSpace(line)) > 0 {
			s.dispatch(line)
		}
		if err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("mcp: read: %w", err)
		}
	}
}

type server struct {
	ctx   context.Context
	in    *bufio.Reader
	enc   *json.Encoder
	wmu   sync.Mutex
	proxy Proxy
	wg    sync.WaitGroup

	mu      sync.Mutex
	pending map[string]context.CancelFunc // request id → cancel, for notifications/cancelled
}

// readLine returns one line, resyncing past an oversize one with errTooLong.
// A partial final line comes back with its read error so it can still be used.
func (s *server) readLine() (line []byte, err error) {
	for {
		var frag []byte
		frag, err = s.in.ReadSlice('\n')
		line = append(line, frag...)
		switch {
		case err == bufio.ErrBufferFull:
			if len(line) > MaxMessageBytes {
				for err == bufio.ErrBufferFull {
					_, err = s.in.ReadSlice('\n')
				}
				if err != nil {
					return nil, err
				}
				return nil, errTooLong
			}
		case err != nil:
			return line, err
		case len(line) > MaxMessageBytes:
			return nil, errTooLong
		default:
			return line, nil
		}
	}
}

func (s *server) dispatch(line []byte) {
	var req request
	if err := json.Unmarshal(line, &req); err != nil {
		var v any
		if json.Unmarshal(line, &v) == nil {
			s.writeErr(nil, codeInvalidRequest, "request must be a JSON object")
			return
		}
		s.writeErr(nil, codeParseError, "invalid JSON")
		return
	}
	notify := len(req.ID) == 0
	if req.JSONRPC != jsonrpcVersion || req.Method == "" {
		if !notify {
			s.writeErr(req.ID, codeInvalidRequest, "not a JSON-RPC 2.0 request")
		}
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		hctx := s.ctx
		if !notify {
			var cancel context.CancelFunc
			hctx, cancel = context.WithCancel(s.ctx)
			key := string(req.ID)
			s.mu.Lock()
			s.pending[key] = cancel
			s.mu.Unlock()
			defer func() {
				s.mu.Lock()
				delete(s.pending, key)
				s.mu.Unlock()
				cancel()
			}()
		}
		s.handle(hctx, &req, notify)
	}()
}

func (s *server) handle(ctx context.Context, req *request, notify bool) {
	var res any
	var rerr *rpcError
	switch req.Method {
	case "initialize":
		res = s.initialize(req.Params)
	case "ping":
		res = struct{}{}
	case "notifications/cancelled":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(req.Params, &p) == nil && len(p.RequestID) > 0 {
			s.mu.Lock()
			if cancel := s.pending[string(p.RequestID)]; cancel != nil {
				cancel()
			}
			s.mu.Unlock()
		}
		return
	case "tools/list":
		tools, err := s.proxy.ListTools(ctx)
		if err != nil {
			rerr = &rpcError{codeInternalError, err.Error()}
		} else {
			res = listResult{Tools: tools}
		}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
			rerr = &rpcError{codeInvalidParams, `tools/call needs params {name, arguments}`}
			break
		}
		out, err := s.proxy.CallTool(ctx, CallParams{Name: p.Name, Arguments: p.Arguments})
		if err != nil {
			// A daemon/IPC failure reaches the model as an error tool result,
			// not a protocol error.
			res = CallResult{IsError: true, Content: []Content{{Type: "text", Text: err.Error()}}}
		} else {
			res = out
		}
	default:
		if strings.HasPrefix(req.Method, "notifications/") {
			return // notifications are never answered, known or not
		}
		rerr = &rpcError{codeMethodNotFound, "unknown method " + req.Method}
	}
	if notify {
		return
	}
	s.write(response{JSONRPC: jsonrpcVersion, ID: req.ID, Result: res, Error: rerr})
}

func (s *server) initialize(params json.RawMessage) initializeResult {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	v := p.ProtocolVersion
	if v == "" {
		v = ProtocolVersion
	}
	return initializeResult{ProtocolVersion: v, ServerInfo: serverInfo{Name: "fazai", Version: ServerVersion}}
}

func (s *server) write(resp response) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_ = s.enc.Encode(resp)
}

func (s *server) writeErr(id json.RawMessage, code int, msg string) {
	s.write(response{JSONRPC: jsonrpcVersion, ID: id, Error: &rpcError{Code: code, Message: msg}})
}
