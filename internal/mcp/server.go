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
	"time"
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

// writeDrain bounds shutdown waits: pending handlers get this long to finish,
// and queued replies get this long to drain before a closable out is closed.
const writeDrain = 2 * time.Second

// maxPending bounds in-flight requests and queued replies together: a peer
// that stalls the read side while flooding requests cannot exhaust memory.
const maxPending = 32

// Serve speaks MCP JSON-RPC over newline-delimited in/out until EOF or ctx.
// Requests are handled concurrently; replies go through a queued writer
// goroutine so a stalled out can never block the read loop. Nothing is written
// to out but replies, and nothing is logged. A closable in is closed on ctx end
// so a blocked read wakes; a closable out is closed promptly on ctx end, or
// after a bounded drain window at shutdown, so a blocked write wakes and fails.
func Serve(ctx context.Context, in io.Reader, out io.Writer, proxy Proxy) (err error) {
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	s := &server{
		ctx: ctx, in: bufio.NewReaderSize(in, 64<<10), cancel: cancel,
		enc: json.NewEncoder(out), proxy: proxy, pending: map[string]*pendingCall{},
		qsig: make(chan struct{}, 1), wdone: make(chan struct{}),
	}
	go s.writeLoop()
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
	if c, ok := out.(io.Closer); ok {
		done := make(chan struct{})
		defer close(done)
		go func() {
			select {
			case <-parent.Done(): // external cancel wakes blocked writes at once
				_ = c.Close()
			case <-done:
			}
		}()
	}
	defer func() {
		// Cancel in-flight calls first: a blocked call (e.g. an approval wait)
		// must not hold Serve open after the client is gone.
		cancel()
		waited := make(chan struct{})
		go func() {
			s.wg.Wait()
			close(waited)
		}()
		select {
		case <-waited:
		case <-time.After(writeDrain):
			// A handler ignored cancellation; abandon it. Its late replies are
			// dropped by closeQ, never panicking on a closed queue.
		}
		s.closeQ()
		select {
		case <-s.wdone:
		case <-time.After(writeDrain):
			if c, ok := out.(io.Closer); ok {
				_ = c.Close() // wake the blocked write
				<-s.wdone
			}
		}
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
	enc    *json.Encoder // owned by writeLoop
	proxy  Proxy
	wg     sync.WaitGroup

	wmu     sync.Mutex // guards q, qclosed, werr
	q       []response // reply queue, FIFO
	qclosed bool
	werr    error
	qsig    chan struct{} // cap 1: queue-not-empty signal for writeLoop
	wdone   chan struct{}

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
	if s.ctx.Err() != nil {
		return // session ending: start no new work, write no more replies
	}
	hctx, cancel := context.WithCancel(s.ctx)
	pc := &pendingCall{cancel: cancel}
	s.mu.Lock()
	if len(s.pending) >= maxPending {
		s.mu.Unlock()
		cancel()
		s.writeErr(req.ID, codeServerBusy, "too many requests in flight")
		return
	}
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
		s.enqueue(resp)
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

// enqueue appends a reply to the writer queue; it never blocks. Replies are
// dropped once the queue is closed or a write failure ended the session, and a
// full queue is itself a write failure that cancels the session — the peer is
// not reading.
func (s *server) enqueue(resp response) {
	s.wmu.Lock()
	if s.qclosed || s.werr != nil {
		s.wmu.Unlock()
		return
	}
	if len(s.q) >= maxPending {
		s.werr = errors.New("mcp: reply queue full")
		s.wmu.Unlock()
		s.cancel()
		return
	}
	s.q = append(s.q, resp)
	s.wmu.Unlock()
	select {
	case s.qsig <- struct{}{}:
	default:
	}
}

// closeQ stops accepting replies and wakes the writer for the final drain.
func (s *server) closeQ() {
	s.wmu.Lock()
	s.qclosed = true
	s.wmu.Unlock()
	select {
	case s.qsig <- struct{}{}:
	default:
	}
}

// writeLoop is the only writer to out; it drains the reply queue in order and
// gives up on the first write failure.
func (s *server) writeLoop() {
	defer close(s.wdone)
	for {
		s.wmu.Lock()
		batch := s.q
		s.q = nil
		closed := s.qclosed
		s.wmu.Unlock()
		for _, r := range batch {
			if err := s.enc.Encode(r); err != nil {
				s.fail(err)
				return
			}
		}
		if closed {
			return
		}
		<-s.qsig
	}
}

func (s *server) fail(err error) {
	s.wmu.Lock()
	if s.werr == nil {
		s.werr = fmt.Errorf("mcp: write: %w", err)
	}
	s.wmu.Unlock()
	s.cancel() // wakes the read loop via the closable input
}

func (s *server) writeFailure() error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.werr
}

func (s *server) writeErr(id json.RawMessage, code int, msg string) {
	s.enqueue(response{JSONRPC: jsonrpcVersion, ID: id, Error: &rpcError{Code: code, Message: msg}})
}
