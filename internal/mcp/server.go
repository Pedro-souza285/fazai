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

// ProtocolVersion is the newest supported MCP revision.
const ProtocolVersion = "2025-11-25"

// supportedVersions lists the MCP protocol revisions this subset implements,
// newest first. An initialize requesting one is echoed; anything else gets the
// newest supported revision back.
var supportedVersions = []string{ProtocolVersion, "2025-06-18", "2025-03-26", "2024-11-05"}

// ServerVersion is reported in serverInfo; cmd/fazai sets the build version.
var ServerVersion = "dev"

var errTooLong = errors.New("message exceeds the 8 MiB limit")

// Serve speaks MCP JSON-RPC over newline-delimited in/out until EOF or ctx.
// Requests are handled concurrently; replies are serialized on out. Nothing is
// written to out but replies, and nothing is logged. A closable in is closed on
// ctx end so a blocked read wakes up; a closable out is closed at shutdown so a
// blocked reply write wakes and its failure is returned.
func Serve(ctx context.Context, in io.Reader, out io.Writer, proxy Proxy) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	s := &server{
		ctx: ctx, in: bufio.NewReaderSize(in, 64<<10), cancel: cancel,
		enc: json.NewEncoder(out), proxy: proxy, pending: map[string]*pendingCall{},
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
	// approval wait) must not hold Serve open after the client is gone. Closing
	// a closable out wakes a blocked reply write; its failure is then reported.
	defer func() {
		cancel()
		if c, ok := out.(io.Closer); ok {
			_ = c.Close()
		}
		s.wg.Wait()
		if werr := s.writeFailure(); werr != nil && err == nil {
			err = werr
		}
	}()
	for {
		line, rerr := s.readLine()
		if errors.Is(rerr, errTooLong) {
			s.writeErr(nil, codeInvalidRequest, errTooLong.Error())
			continue
		}
		if len(bytes.TrimSpace(line)) > 0 {
			s.dispatch(line)
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) || ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("mcp: read: %w", rerr)
		}
	}
}

type pendingCall struct{ cancel context.CancelFunc }

type server struct {
	ctx    context.Context
	cancel context.CancelFunc
	in     *bufio.Reader
	enc    *json.Encoder
	wmu    sync.Mutex
	werr   error
	proxy  Proxy
	wg     sync.WaitGroup

	mu          sync.Mutex
	pending     map[string]*pendingCall // canonical request id → in-flight call
	seenInit    bool                    // initialize was answered
	initialized bool                    // notifications/initialized arrived after initialize
}

// readLine returns one line, resyncing past an oversize one with errTooLong.
// A partial final line comes back with its read error so it can still be used.
func (s *server) readLine() (line []byte, err error) {
	for {
		var frag []byte
		frag, err = s.in.ReadSlice('\n')
		line = append(line, frag...)
		if err == bufio.ErrBufferFull {
			if len(line) > MaxMessageBytes {
				// The newline is still ahead: consume the rest of this line.
				s.drainLine()
				return nil, errTooLong
			}
			continue
		}
		if len(line) > MaxMessageBytes {
			return nil, errTooLong // complete or truncated line, nothing to drain
		}
		return line, err
	}
}

// drainLine discards input through the next newline (or EOF/error).
func (s *server) drainLine() {
	for {
		if _, err := s.in.ReadSlice('\n'); err != bufio.ErrBufferFull {
			return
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
	if req.JSONRPC != jsonrpcVersion || req.Method == "" {
		s.writeErr(nil, codeInvalidRequest, "not a JSON-RPC 2.0 request")
		return
	}
	if len(req.ID) == 0 {
		// No id means a notification: recognized ones act, anything else
		// (including request-shaped tools/call) has no effect and no reply.
		s.handleNotify(&req)
		return
	}
	key, ok := canonicalID(req.ID)
	if !ok {
		s.writeErr(nil, codeInvalidRequest, "id must be a string or integer")
		return
	}
	if strings.HasPrefix(req.Method, "notifications/") {
		s.writeErr(req.ID, codeInvalidRequest, "notification methods take no id")
		return
	}
	hctx, cancel := context.WithCancel(s.ctx)
	pc := &pendingCall{cancel: cancel}
	s.mu.Lock()
	if s.pending[key] != nil {
		s.mu.Unlock()
		cancel()
		s.writeErr(req.ID, codeInvalidRequest, "duplicate request id")
		return
	}
	s.pending[key] = pc
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		resp := s.respond(hctx, &req)
		// Free the id before replying so a client may reuse it as soon as it
		// receives the response.
		s.mu.Lock()
		if s.pending[key] == pc {
			delete(s.pending, key)
		}
		s.mu.Unlock()
		s.write(resp)
	}()
}

// canonicalID validates an id (string or integer literal only) and returns its
// canonical key: decoded string contents, normalized integer digits. The raw
// bytes still go on the wire.
func canonicalID(id json.RawMessage) (string, bool) {
	id = bytes.TrimSpace(id)
	if len(id) == 0 {
		return "", false
	}
	if id[0] == '"' {
		var v string
		if json.Unmarshal(id, &v) != nil {
			return "", false
		}
		return "s:" + v, true
	}
	var n json.Number
	dec := json.NewDecoder(bytes.NewReader(id))
	dec.UseNumber()
	if err := dec.Decode(&n); err != nil || n == "" {
		return "", false
	}
	lit := n.String()
	if strings.ContainsAny(lit, ".eE") {
		return "", false
	}
	// Normalize: -0 is 0; JSON numbers can't carry other ambiguous spellings.
	neg := strings.HasPrefix(lit, "-")
	digits := strings.TrimLeft(lit, "-0")
	if digits == "" {
		return "n:0", true
	}
	if neg {
		return "n:-" + digits, true
	}
	return "n:" + digits, true
}

// handleNotify runs recognized notifications synchronously so initialized
// ordering is guaranteed before later requests. Unknown methods do nothing.
func (s *server) handleNotify(req *request) {
	switch req.Method {
	case "notifications/initialized":
		s.mu.Lock()
		if s.seenInit {
			s.initialized = true
		}
		s.mu.Unlock()
	case "notifications/cancelled":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			return
		}
		if key, ok := canonicalID(p.RequestID); ok {
			s.mu.Lock()
			if pc := s.pending[key]; pc != nil {
				pc.cancel()
			}
			s.mu.Unlock()
		}
	}
}

func (s *server) respond(ctx context.Context, req *request) response {
	var res any
	var rerr *rpcError
	switch req.Method {
	case "initialize":
		res, rerr = s.initialize(req.Params)
	case "ping":
		res = struct{}{}
	case "tools/list", "tools/call":
		if !s.isInitialized() {
			rerr = &rpcError{codeNotInitialized, "client is not initialized"}
			break
		}
		if req.Method == "tools/list" {
			tools, err := s.proxy.ListTools(ctx)
			if err != nil {
				rerr = &rpcError{codeInternalError, err.Error()}
			} else {
				if tools == nil {
					tools = []Tool{}
				}
				res = listResult{Tools: tools}
			}
			break
		}
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
			rerr = &rpcError{codeInvalidParams, `tools/call needs params {name, arguments}`}
			break
		}
		if t := bytes.TrimSpace(p.Arguments); len(t) > 0 && t[0] != '{' {
			rerr = &rpcError{codeInvalidParams, "tools/call arguments must be an object"}
			break
		}
		out, err := s.proxy.CallTool(ctx, CallParams{Name: p.Name, Arguments: p.Arguments})
		if err != nil {
			// A daemon/IPC failure reaches the model as an error tool result,
			// not a protocol error.
			res = CallResult{IsError: true, Content: []Content{{Type: "text", Text: err.Error()}}}
		} else {
			if out.Content == nil {
				out.Content = []Content{}
			}
			res = out
		}
	default:
		rerr = &rpcError{codeMethodNotFound, "unknown method " + req.Method}
	}
	if rerr != nil {
		res = nil // a response carries result XOR error, never both
	}
	return response{JSONRPC: jsonrpcVersion, ID: req.ID, Result: res, Error: rerr}
}

func (s *server) isInitialized() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.initialized
}

func (s *server) initialize(params json.RawMessage) (initializeResult, *rpcError) {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.ProtocolVersion == "" {
		return initializeResult{}, &rpcError{codeInvalidParams, "initialize needs params.protocolVersion"}
	}
	s.mu.Lock()
	if s.seenInit {
		s.mu.Unlock()
		return initializeResult{}, &rpcError{codeInvalidRequest, "already initialized"}
	}
	s.seenInit = true
	s.mu.Unlock()
	v := p.ProtocolVersion
	for _, sv := range supportedVersions {
		if v == sv {
			return initializeResult{ProtocolVersion: v, ServerInfo: serverInfo{Name: "fazai", Version: ServerVersion}}, nil
		}
	}
	return initializeResult{ProtocolVersion: ProtocolVersion, ServerInfo: serverInfo{Name: "fazai", Version: ServerVersion}}, nil
}

func (s *server) write(resp response) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if s.werr != nil {
		return
	}
	if err := s.enc.Encode(resp); err != nil {
		s.werr = fmt.Errorf("mcp: write: %w", err)
		s.cancel() // wakes the read loop via the closable input
	}
}

func (s *server) writeFailure() error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.werr
}

func (s *server) writeErr(id json.RawMessage, code int, msg string) {
	s.write(response{JSONRPC: jsonrpcVersion, ID: id, Error: &rpcError{Code: code, Message: msg}})
}
