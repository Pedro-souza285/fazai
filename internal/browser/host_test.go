package browser

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/ipc"
)

type hostTestPipe struct {
	inR  *io.PipeReader
	inW  *io.PipeWriter
	outR *io.PipeReader
	outW *io.PipeWriter
}

func newHostTestPipe() *hostTestPipe {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	return &hostTestPipe{inR: inR, inW: inW, outR: outR, outW: outW}
}

func (p *hostTestPipe) close() {
	_ = p.inR.Close()
	_ = p.inW.Close()
	_ = p.outR.Close()
	_ = p.outW.Close()
}

type hostTestExtension struct {
	t *testing.T
	p *hostTestPipe
}

func (e *hostTestExtension) send(message any) error {
	return writeNativeFrame(e.p.inW, message, maxNativeInbound)
}

func (e *hostTestExtension) sendRaw(body []byte) error {
	return writeFull(e.p.inW, framingTestRawFrame(body))
}

func (e *hostTestExtension) writeRaw(data []byte) error {
	return writeFull(e.p.inW, data)
}

func (e *hostTestExtension) recv() (json.RawMessage, error) {
	return readNativeFrame(e.p.outR, maxNativeOutbound)
}

func (e *hostTestExtension) mustHello() {
	e.t.Helper()
	if err := e.send(map[string]any{"type": "hello", "version": 1}); err != nil {
		e.t.Fatalf("send hello: %v", err)
	}
	raw, err := e.recv()
	if err != nil {
		e.t.Fatalf("read ready: %v", err)
	}
	if string(raw) != `{"type":"ready","version":1}` {
		e.t.Fatalf("ready frame = %s", raw)
	}
}

func (e *hostTestExtension) recvMessage() *Message {
	e.t.Helper()
	raw, err := e.recv()
	if err != nil {
		e.t.Fatalf("read native message: %v", err)
	}
	var msg Message
	if err := json.Unmarshal(raw, &msg); err != nil {
		e.t.Fatalf("decode native message %s: %v", raw, err)
	}
	return &msg
}

func hostTestOrigin() string {
	return "chrome-extension://" + ExtensionID + "/"
}

func hostTestRun(t *testing.T, ctx context.Context, p *hostTestPipe, socket string) <-chan error {
	t.Helper()
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		defer cancel()
		done <- RunHost(runCtx, hostTestOrigin(), p.inR, p.outW, socket)
	}()
	return done
}

func hostTestWait(t *testing.T, done <-chan error, limit time.Duration) error {
	t.Helper()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		t.Fatal("RunHost did not return promptly")
		return nil
	}
}

// hostTestStartBridge serves a real Bridge on a temp IPC socket.
func hostTestStartBridge(t *testing.T, b *Bridge) (string, func()) {
	t.Helper()
	var srv ipc.Server
	b.Register(&srv)
	path := filepath.Join(t.TempDir(), "fazai.sock")
	if err := srv.Listen(path); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("IPC server: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Errorf("IPC server did not stop")
			}
		})
	}
	t.Cleanup(stop)
	go func() { done <- srv.Serve(ctx) }()
	return path, stop
}

type hostTestDaemon struct {
	mu        sync.Mutex
	methods   []string
	polls     chan *Message
	replies   chan ReplyParams
	detaches  chan DetachParams
	attachErr error
	pollWait  time.Duration
}

func (d *hostTestDaemon) record(method string) {
	d.mu.Lock()
	d.methods = append(d.methods, method)
	d.mu.Unlock()
}

func (d *hostTestDaemon) recordedMethods() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.methods...)
}

func hostTestStartFakeDaemon(t *testing.T, attachErr error) (*hostTestDaemon, string) {
	t.Helper()
	d := &hostTestDaemon{
		polls:     make(chan *Message, 8),
		replies:   make(chan ReplyParams, 8),
		detaches:  make(chan DetachParams, 8),
		attachErr: attachErr,
		pollWait:  10 * time.Millisecond,
	}
	var srv ipc.Server
	srv.Handle(ipcAttachMethod, func(_ context.Context, raw json.RawMessage) (any, error) {
		d.record(ipcAttachMethod)
		var params AttachParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		if params.Version != ProtocolVersion {
			return nil, fmt.Errorf("unsupported version %d", params.Version)
		}
		if d.attachErr != nil {
			return nil, d.attachErr
		}
		return AttachResult{Token: "tok-test"}, nil
	})
	srv.Handle(ipcPollMethod, func(_ context.Context, raw json.RawMessage) (any, error) {
		d.record(ipcPollMethod)
		var params PollParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		if params.Token != "tok-test" {
			return nil, errors.New("invalid token")
		}
		select {
		case msg := <-d.polls:
			return PollResult{Message: msg}, nil
		default:
		}
		timer := time.NewTimer(d.pollWait)
		defer timer.Stop()
		select {
		case msg := <-d.polls:
			return PollResult{Message: msg}, nil
		case <-timer.C:
			return PollResult{}, nil
		}
	})
	srv.Handle(ipcReplyMethod, func(_ context.Context, raw json.RawMessage) (any, error) {
		d.record(ipcReplyMethod)
		var params ReplyParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		select {
		case d.replies <- params:
		default:
		}
		return nil, nil
	})
	srv.Handle(ipcDetachMethod, func(_ context.Context, raw json.RawMessage) (any, error) {
		d.record(ipcDetachMethod)
		var params DetachParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		select {
		case d.detaches <- params:
		default:
		}
		return nil, nil
	})
	path := filepath.Join(t.TempDir(), "fazai.sock")
	if err := srv.Listen(path); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("fake daemon: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("fake daemon did not stop")
		}
	})
	go func() { done <- srv.Serve(ctx) }()
	return d, path
}

func hostTestWaitChannel[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case value := <-ch:
		return value
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

func TestHostRejectsInvalidOriginAndArguments(t *testing.T) {
	origin := hostTestOrigin()
	if origin != "chrome-extension://ffjknmdagadmjdipnkiijkgplmoianch/" {
		t.Fatalf("origin = %q", origin)
	}
	badOrigins := []string{
		"",
		"chrome-extension://" + ExtensionID,
		"chrome-extension://" + ExtensionID + "/extra",
		"chrome-extension://" + strings.ToUpper(ExtensionID) + "/",
		"chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/",
		"https://" + ExtensionID + "/",
		" mozilla-extension://" + ExtensionID + "/",
	}
	for _, bad := range badOrigins {
		p := newHostTestPipe()
		err := RunHost(context.Background(), bad, p.inR, p.outW, "/nonexistent.sock")
		p.close()
		if err == nil || !strings.Contains(err.Error(), "unexpected extension origin") {
			t.Fatalf("origin %q error = %v", bad, err)
		}
	}
	if err := RunHost(context.Background(), origin, nil, io.Discard, ""); err == nil {
		t.Fatal("nil input accepted")
	}
	if err := RunHost(context.Background(), origin, bytes.NewReader(nil), nil, ""); err == nil {
		t.Fatal("nil output accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := RunHost(ctx, origin, bytes.NewReader(nil), io.Discard, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled error = %v", err)
	}
}

func TestHostHelloValidation(t *testing.T) {
	goodFrame := framingTestRawFrame([]byte(`{"type":"hello","version":1}`))
	oversizeHeader := make([]byte, 4)
	binary.NativeEndian.PutUint32(oversizeHeader, uint32(maxNativeInbound+1))
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"empty stream", nil, "read hello"},
		{"truncated header", []byte{1, 2}, "read hello"},
		{"truncated body", goodFrame[:len(goodFrame)-1], "read hello"},
		{"zero length", []byte{0, 0, 0, 0}, "read hello"},
		{"oversize header", oversizeHeader, "exceeds limit"},
		{"invalid JSON", framingTestRawFrame([]byte(`{"type":`)), "native frame JSON"},
		{"scalar body", framingTestRawFrame([]byte(`123`)), "native frame JSON"},
		{"trailing object", framingTestRawFrame([]byte(`{"type":"hello","version":1}{"x":1}`)), "native frame JSON"},
		{"invalid UTF-8", framingTestRawFrame([]byte{'{', '"', 'a', '"', ':', '"', 0xff, '"', '}'}), "UTF-8"},
		{"wrong type", framingTestRawFrame([]byte(`{"type":"ready","version":1}`)), "hello version"},
		{"missing version", framingTestRawFrame([]byte(`{"type":"hello"}`)), "hello version"},
		{"wrong version", framingTestRawFrame([]byte(`{"type":"hello","version":2}`)), "hello version"},
		{"version string", framingTestRawFrame([]byte(`{"type":"hello","version":"1"}`)), "invalid hello"},
		{"unknown field", framingTestRawFrame([]byte(`{"type":"hello","version":1,"id":"x"}`)), "invalid hello"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := RunHost(context.Background(), hostTestOrigin(), io.NopCloser(bytes.NewReader(tc.data)), &out, filepath.Join(t.TempDir(), "none.sock"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
			if out.Len() != 0 {
				t.Fatalf("wrote %d bytes before handshake failure", out.Len())
			}
		})
	}

	var out bytes.Buffer
	err := RunHost(context.Background(), hostTestOrigin(), io.NopCloser(bytes.NewReader(goodFrame)), &out, filepath.Join(t.TempDir(), "none.sock"))
	if err == nil || !strings.Contains(err.Error(), "connect to fazai daemon") {
		t.Fatalf("dial failure error = %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("wrote %d bytes despite dial failure", out.Len())
	}
}

func TestHostFakeExtensionRoundTrip(t *testing.T) {
	b := newTestBridge(t)
	socket, _ := hostTestStartBridge(t, b)
	p := newHostTestPipe()
	t.Cleanup(p.close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hostDone := hostTestRun(t, ctx, p, socket)
	ext := &hostTestExtension{t: t, p: p}
	ext.mustHello()

	connection, err := b.Connection()
	if err != nil {
		t.Fatalf("connection after ready: %v", err)
	}
	callCtx, callCancel := context.WithTimeout(ctx, 2*time.Second)
	defer callCancel()

	first := startCall(callCtx, b, connection, "tabs", json.RawMessage(`{}`))
	call := ext.recvMessage()
	if call.Type != messageTypeCall || call.Method != "tabs" || call.ID == "" {
		t.Fatalf("forwarded call = %#v", call)
	}
	if string(call.Args) != `{}` {
		t.Fatalf("forwarded args = %s", call.Args)
	}
	if call.DeadlineMS <= time.Now().UnixMilli() || call.DeadlineMS > time.Now().Add(35*time.Second).UnixMilli() {
		t.Fatalf("forwarded deadline_ms = %d", call.DeadlineMS)
	}
	if err := ext.send(map[string]any{"type": "reply", "id": call.ID, "result": map[string]any{"text": "tabs"}}); err != nil {
		t.Fatalf("send result reply: %v", err)
	}
	outcome := outcomeWithin(t, first, 2*time.Second)
	if outcome.err != nil || string(outcome.result) != `{"text":"tabs"}` {
		t.Fatalf("first outcome = %s, %v", outcome.result, outcome.err)
	}

	second := startCall(callCtx, b, connection, "snapshot", nil)
	call2 := ext.recvMessage()
	if call2.Type != messageTypeCall || call2.Method != "snapshot" || call2.ID == "" || call2.ID == call.ID {
		t.Fatalf("second forwarded call = %#v", call2)
	}
	if err := ext.send(map[string]any{"type": "reply", "id": call2.ID, "error": "Page is not available"}); err != nil {
		t.Fatalf("send error reply: %v", err)
	}
	outcome2 := outcomeWithin(t, second, 2*time.Second)
	if outcome2.err == nil || outcome2.err.Error() != "Page is not available" {
		t.Fatalf("second outcome = %s, %v", outcome2.result, outcome2.err)
	}

	if err := p.inW.Close(); err != nil {
		t.Fatalf("close extension input: %v", err)
	}
	if err := hostTestWait(t, hostDone, 2*time.Second); err != nil {
		t.Fatalf("RunHost after EOF = %v, want nil", err)
	}
	if status := b.Status(); status == "" {
		t.Fatal("session remained connected after host EOF")
	}
	if _, rerr := readNativeFrame(p.outR, maxNativeOutbound); rerr == nil {
		t.Fatal("host output remained open after EOF")
	}
	if werr := writeNativeFrame(p.inW, map[string]any{"type": "reply", "id": "x", "result": map[string]any{}}, maxNativeOutbound); werr == nil {
		t.Fatal("host input remained open after EOF")
	}
}

func TestHostCancelAndStaleReplyKeepSession(t *testing.T) {
	b := newTestBridge(t)
	socket, _ := hostTestStartBridge(t, b)
	p := newHostTestPipe()
	t.Cleanup(p.close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hostDone := hostTestRun(t, ctx, p, socket)
	ext := &hostTestExtension{t: t, p: p}
	ext.mustHello()
	connection, err := b.Connection()
	if err != nil {
		t.Fatal(err)
	}

	callCtx, callCancel := context.WithCancel(context.Background())
	clicked := startCall(callCtx, b, connection, "click", json.RawMessage(`{"snapshot_id":"s","ref":"@e1"}`))
	call := ext.recvMessage()
	if call.Type != messageTypeCall || call.Method != "click" || call.ID == "" {
		t.Fatalf("click call = %#v", call)
	}
	if string(call.Args) != `{"snapshot_id":"s","ref":"@e1"}` {
		t.Fatalf("click args = %s", call.Args)
	}
	callCancel()
	canceled := outcomeWithin(t, clicked, 2*time.Second)
	if !errors.Is(canceled.err, context.Canceled) {
		t.Fatalf("canceled call error = %v", canceled.err)
	}
	cancelMsg := ext.recvMessage()
	if cancelMsg.Type != messageTypeCancel || cancelMsg.ID != call.ID || cancelMsg.Method != "" || cancelMsg.DeadlineMS != 0 {
		t.Fatalf("cancel envelope = %#v", cancelMsg)
	}
	if err := ext.send(map[string]any{"type": "reply", "id": call.ID, "result": map[string]any{"text": "late"}}); err != nil {
		t.Fatalf("send late reply: %v", err)
	}

	// A reply for an unknown command is a stale reply: the host ignores the bridge rejection
	// and both the session and a later call remain healthy.
	if err := ext.send(map[string]any{"type": "reply", "id": "call-99999", "result": map[string]any{"text": "stale"}}); err != nil {
		t.Fatalf("send stale reply: %v", err)
	}
	liveCtx, liveCancel := context.WithTimeout(ctx, 2*time.Second)
	defer liveCancel()
	fresh := startCall(liveCtx, b, connection, "tabs", nil)
	call2 := ext.recvMessage()
	if call2.Type != messageTypeCall || call2.Method != "tabs" || call2.ID == "" {
		t.Fatalf("fresh call = %#v", call2)
	}
	if err := ext.send(map[string]any{"type": "reply", "id": "call-99999", "result": map[string]any{"text": "stale"}}); err != nil {
		t.Fatalf("send stale reply during active call: %v", err)
	}
	if err := ext.send(map[string]any{"type": "reply", "id": call2.ID, "result": map[string]any{"text": "fresh"}}); err != nil {
		t.Fatalf("send fresh reply: %v", err)
	}
	outcome := outcomeWithin(t, fresh, 2*time.Second)
	if outcome.err != nil || string(outcome.result) != `{"text":"fresh"}` {
		t.Fatalf("fresh outcome = %s, %v", outcome.result, outcome.err)
	}

	if err := p.inW.Close(); err != nil {
		t.Fatalf("close extension input: %v", err)
	}
	if err := hostTestWait(t, hostDone, 2*time.Second); err != nil {
		t.Fatalf("RunHost after EOF = %v, want nil", err)
	}
}

func TestHostKeepsLeaseAliveWithBoundedPolls(t *testing.T) {
	b := New()
	b.pollWait = 10 * time.Millisecond
	b.lease = 100 * time.Millisecond
	t.Cleanup(func() { _ = b.Close() })
	socket, _ := hostTestStartBridge(t, b)
	p := newHostTestPipe()
	t.Cleanup(p.close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hostDone := hostTestRun(t, ctx, p, socket)
	ext := &hostTestExtension{t: t, p: p}
	ext.mustHello()

	time.Sleep(300 * time.Millisecond)
	connection, err := b.Connection()
	if err != nil {
		t.Fatalf("connection expired while host polled: %v", err)
	}
	callCtx, callCancel := context.WithTimeout(ctx, 2*time.Second)
	defer callCancel()
	call := startCall(callCtx, b, connection, "tabs", nil)
	msg := ext.recvMessage()
	if msg.Type != messageTypeCall || msg.Method != "tabs" {
		t.Fatalf("lease call = %#v", msg)
	}
	if err := ext.send(map[string]any{"type": "reply", "id": msg.ID, "result": map[string]any{"text": "ok"}}); err != nil {
		t.Fatalf("lease reply: %v", err)
	}
	outcome := outcomeWithin(t, call, 2*time.Second)
	if outcome.err != nil || string(outcome.result) != `{"text":"ok"}` {
		t.Fatalf("lease outcome = %s, %v", outcome.result, outcome.err)
	}
	if err := p.inW.Close(); err != nil {
		t.Fatal(err)
	}
	if err := hostTestWait(t, hostDone, 2*time.Second); err != nil {
		t.Fatalf("RunHost after EOF = %v", err)
	}
}

func hostTestRunInvalidReply(t *testing.T, body []byte) error {
	t.Helper()
	b := newTestBridge(t)
	socket, _ := hostTestStartBridge(t, b)
	p := newHostTestPipe()
	t.Cleanup(p.close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hostDone := hostTestRun(t, ctx, p, socket)
	ext := &hostTestExtension{t: t, p: p}
	ext.mustHello()
	if err := ext.sendRaw(body); err != nil {
		t.Fatalf("send invalid reply: %v", err)
	}
	err := hostTestWait(t, hostDone, 2*time.Second)
	if err == nil {
		t.Fatal("invalid reply was accepted")
	}
	if status := b.Status(); status == "" {
		t.Fatal("session remained connected after invalid reply")
	}
	if _, rerr := readNativeFrame(p.outR, maxNativeOutbound); rerr == nil {
		t.Fatal("host wrote a frame after protocol violation")
	}
	return err
}

func TestHostRejectsInvalidReplyFrames(t *testing.T) {
	tooLongID := strings.Repeat("a", maxCommandIDLen+1)
	tooLongError := strings.Repeat("e", maxErrorLen+1)
	cases := []struct {
		name string
		body string
		want string
	}{
		{"both result and error", `{"type":"reply","id":"call-1","result":{},"error":"no"}`, "exactly one"},
		{"neither result nor error", `{"type":"reply","id":"call-1"}`, "exactly one"},
		{"error null", `{"type":"reply","id":"call-1","error":null}`, "invalid reply error text"},
		{"error empty", `{"type":"reply","id":"call-1","error":""}`, "invalid reply error text"},
		{"error multiline", `{"type":"reply","id":"call-1","error":"bad\nline"}`, "invalid reply error text"},
		{"error too long", `{"type":"reply","id":"call-1","error":"` + tooLongError + `"}`, "invalid reply error text"},
		{"result null", `{"type":"reply","id":"call-1","result":null}`, "JSON object"},
		{"result scalar", `{"type":"reply","id":"call-1","result":"ok"}`, "JSON object"},
		{"result array", `{"type":"reply","id":"call-1","result":[]}`, "JSON object"},
		{"empty id", `{"type":"reply","id":"","result":{}}`, "invalid reply id"},
		{"id too long", `{"type":"reply","id":"` + tooLongID + `","result":{}}`, "invalid reply id"},
		{"id newline", `{"type":"reply","id":"call\n1","result":{}}`, "invalid reply id"},
		{"id control", `{"type":"reply","id":"call\u007f1","result":{}}`, "invalid reply id"},
		{"unknown field", `{"type":"reply","id":"call-1","result":{},"extra":1}`, "invalid native reply"},
		{"wrong type call", `{"type":"call","id":"call-1","method":"run_command","args":{}}`, "invalid native reply"},
		{"wrong type ready", `{"type":"ready","version":1}`, "invalid native reply"},
		{"wrong type cancel", `{"type":"cancel","id":"call-1"}`, "unexpected native message type"},
		{"malformed JSON", `{"type":"reply",`, "native frame JSON"},
		{"array body", `[{"type":"reply"}]`, "native frame JSON"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := hostTestRunInvalidReply(t, []byte(tc.body))
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestHostFramingErrorsAfterReady(t *testing.T) {
	oversizeHeader := make([]byte, 4)
	binary.NativeEndian.PutUint32(oversizeHeader, uint32(maxNativeInbound+1))
	truncatedBody := make([]byte, 4+5)
	binary.NativeEndian.PutUint32(truncatedBody[:4], 100)
	cases := []struct {
		name        string
		data        []byte
		closeInput  bool
		want        string
		allowClosed bool
	}{
		{"partial header", []byte{1, 2, 3}, true, "native frame header", false},
		{"truncated body", truncatedBody, true, "native frame body", false},
		{"oversize header", oversizeHeader, false, "exceeds limit", false},
		{"zero length", []byte{0, 0, 0, 0}, false, "empty", false},
		{"invalid UTF-8", framingTestRawFrame([]byte{'{', '"', 'a', '"', ':', '"', 0xff, '"', '}'}), false, "UTF-8", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := newTestBridge(t)
			socket, _ := hostTestStartBridge(t, b)
			p := newHostTestPipe()
			t.Cleanup(p.close)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			hostDone := hostTestRun(t, ctx, p, socket)
			ext := &hostTestExtension{t: t, p: p}
			ext.mustHello()
			if err := ext.writeRaw(tc.data); err != nil {
				t.Fatalf("write bad frame: %v", err)
			}
			if tc.closeInput {
				_ = p.inW.Close()
			}
			err := hostTestWait(t, hostDone, 2*time.Second)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
			if status := b.Status(); status == "" {
				t.Fatal("session remained connected after framing error")
			}
			if _, rerr := readNativeFrame(p.outR, maxNativeOutbound); rerr == nil {
				t.Fatal("host wrote a frame after framing error")
			}
		})
	}
}

func TestHostRejectsExpiredDeadlineBeforeForwarding(t *testing.T) {
	d, socket := hostTestStartFakeDaemon(t, nil)
	p := newHostTestPipe()
	t.Cleanup(p.close)
	ctx, cancel := context.WithCancel(context.Background())
	hostDone := hostTestRun(t, ctx, p, socket)
	ext := &hostTestExtension{t: t, p: p}
	ext.mustHello()

	d.polls <- &Message{
		Type:       messageTypeCall,
		ID:         "call-7",
		Method:     "tabs",
		Args:       json.RawMessage(`{}`),
		DeadlineMS: time.Now().Add(-time.Second).UnixMilli(),
	}
	rejected := hostTestWaitChannel(t, d.replies, "expired command rejection")
	if rejected.Token != "tok-test" || rejected.ID != "call-7" {
		t.Fatalf("rejection params = %#v", rejected)
	}
	if len(rejected.Result) != 0 || !strings.Contains(rejected.Error, "deadline expired") {
		t.Fatalf("rejection result=%s error=%q", rejected.Result, rejected.Error)
	}

	// Sending a valid cancel next proves the expired call was never forwarded and that the
	// session continues polling.
	d.polls <- &Message{Type: messageTypeCancel, ID: "call-9"}
	msg := ext.recvMessage()
	if msg.Type != messageTypeCancel || msg.ID != "call-9" || msg.Method != "" || msg.DeadlineMS != 0 {
		t.Fatalf("message after expired call = %#v", msg)
	}

	cancel()
	if err := hostTestWait(t, hostDone, 2*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("RunHost error = %v, want context.Canceled", err)
	}
	detached := hostTestWaitChannel(t, d.detaches, "detach")
	if detached.Token != "tok-test" {
		t.Fatalf("detach params = %#v", detached)
	}
	for _, method := range d.recordedMethods() {
		switch method {
		case ipcAttachMethod, ipcPollMethod, ipcReplyMethod, ipcDetachMethod:
		default:
			t.Fatalf("host invoked unexpected IPC method %q", method)
		}
	}
}

func TestHostRejectsInvalidDaemonMessages(t *testing.T) {
	future := func() int64 { return time.Now().Add(5 * time.Second).UnixMilli() }
	cases := []struct {
		name string
		msg  *Message
		want string
	}{
		{
			"unsupported method",
			&Message{Type: messageTypeCall, ID: "call-1", Method: "run_command", Args: json.RawMessage(`{}`), DeadlineMS: future()},
			"unsupported browser method",
		},
		{
			"unknown type",
			&Message{Type: messageTypeReady, ID: "call-1", Version: ProtocolVersion},
			"unexpected message type",
		},
		{
			"empty id",
			&Message{Type: messageTypeCall, Method: "tabs", Args: json.RawMessage(`{}`), DeadlineMS: future()},
			"invalid command id",
		},
		{
			"id too long",
			&Message{Type: messageTypeCall, ID: strings.Repeat("a", maxCommandIDLen+1), Method: "tabs", Args: json.RawMessage(`{}`), DeadlineMS: future()},
			"invalid command id",
		},
		{
			"id newline",
			&Message{Type: messageTypeCall, ID: "call\n1", Method: "tabs", Args: json.RawMessage(`{}`), DeadlineMS: future()},
			"invalid command id",
		},
		{
			"id control",
			&Message{Type: messageTypeCall, ID: "call\x7f1", Method: "tabs", Args: json.RawMessage(`{}`), DeadlineMS: future()},
			"invalid command id",
		},
		{
			"missing deadline",
			&Message{Type: messageTypeCall, ID: "call-1", Method: "tabs", Args: json.RawMessage(`{}`)},
			"missing a deadline",
		},
		{
			"call version field",
			&Message{Type: messageTypeCall, ID: "call-1", Method: "tabs", Args: json.RawMessage(`{}`), DeadlineMS: future(), Version: 1},
			"unexpected version",
		},
		{
			"non-object args",
			&Message{Type: messageTypeCall, ID: "call-1", Method: "tabs", Args: json.RawMessage(`[]`), DeadlineMS: future()},
			"arguments must be a JSON object",
		},
		{
			"missing args",
			&Message{Type: messageTypeCall, ID: "call-1", Method: "tabs", DeadlineMS: future()},
			"arguments must be a JSON object",
		},
		{
			"cancel extra method",
			&Message{Type: messageTypeCancel, ID: "call-1", Method: "tabs"},
			"cancel message carries unexpected fields",
		},
		{
			"cancel extra args",
			&Message{Type: messageTypeCancel, ID: "call-1", Args: json.RawMessage(`{}`)},
			"cancel message carries unexpected fields",
		},
		{
			"cancel extra deadline",
			&Message{Type: messageTypeCancel, ID: "call-1", DeadlineMS: future()},
			"cancel message carries unexpected fields",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, socket := hostTestStartFakeDaemon(t, nil)
			p := newHostTestPipe()
			t.Cleanup(p.close)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			hostDone := hostTestRun(t, ctx, p, socket)
			ext := &hostTestExtension{t: t, p: p}
			ext.mustHello()
			d.polls <- tc.msg
			err := hostTestWait(t, hostDone, 2*time.Second)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
			if _, rerr := readNativeFrame(p.outR, maxNativeOutbound); rerr == nil {
				t.Fatal("host forwarded an invalid daemon message")
			}
			detached := hostTestWaitChannel(t, d.detaches, "detach")
			if detached.Token != "tok-test" {
				t.Fatalf("detach params = %#v", detached)
			}
		})
	}
}

func TestHostAttachFailureClosesSession(t *testing.T) {
	b := newTestBridge(t)
	existing := attachTest(t, b)
	socket, _ := hostTestStartBridge(t, b)
	p := newHostTestPipe()
	t.Cleanup(p.close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hostDone := hostTestRun(t, ctx, p, socket)
	ext := &hostTestExtension{t: t, p: p}
	if err := ext.send(map[string]any{"type": "hello", "version": 1}); err != nil {
		t.Fatalf("send hello: %v", err)
	}
	err := hostTestWait(t, hostDone, 2*time.Second)
	if err == nil || !strings.Contains(err.Error(), "another browser profile is already connected") {
		t.Fatalf("attach failure error = %v", err)
	}
	if _, rerr := readNativeFrame(p.outR, maxNativeOutbound); rerr == nil {
		t.Fatal("host sent ready after failed attach")
	}
	if token, err := b.Connection(); err != nil || token != existing {
		t.Fatalf("existing session token=%q err=%v", token, err)
	}
}

func TestHostDaemonLossAndStaleSession(t *testing.T) {
	t.Run("daemon loss", func(t *testing.T) {
		b := newTestBridge(t)
		socket, stop := hostTestStartBridge(t, b)
		p := newHostTestPipe()
		t.Cleanup(p.close)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		hostDone := hostTestRun(t, ctx, p, socket)
		ext := &hostTestExtension{t: t, p: p}
		ext.mustHello()
		stop()
		err := hostTestWait(t, hostDone, 2*time.Second)
		if err == nil {
			t.Fatal("host survived daemon loss")
		}
		if !strings.Contains(err.Error(), "poll") && !strings.Contains(err.Error(), "connection closed") {
			t.Fatalf("daemon loss error = %v", err)
		}
		if _, rerr := readNativeFrame(p.outR, maxNativeOutbound); rerr == nil {
			t.Fatal("host output remained open after daemon loss")
		}
		if werr := writeNativeFrame(p.inW, map[string]any{"type": "reply", "id": "x", "result": map[string]any{}}, maxNativeOutbound); werr == nil {
			t.Fatal("host input remained open after daemon loss")
		}
	})
	t.Run("stale session", func(t *testing.T) {
		b := newTestBridge(t)
		socket, _ := hostTestStartBridge(t, b)
		p := newHostTestPipe()
		t.Cleanup(p.close)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		hostDone := hostTestRun(t, ctx, p, socket)
		ext := &hostTestExtension{t: t, p: p}
		ext.mustHello()
		token, err := b.Connection()
		if err != nil {
			t.Fatal(err)
		}
		if err := b.detach(token); err != nil {
			t.Fatalf("detach: %v", err)
		}
		err = hostTestWait(t, hostDone, 2*time.Second)
		if err == nil || !strings.Contains(err.Error(), "not connected") {
			t.Fatalf("stale session error = %v", err)
		}
		if _, rerr := readNativeFrame(p.outR, maxNativeOutbound); rerr == nil {
			t.Fatal("host output remained open after stale session")
		}
	})
	t.Run("bridge closed", func(t *testing.T) {
		b := newTestBridge(t)
		socket, _ := hostTestStartBridge(t, b)
		p := newHostTestPipe()
		t.Cleanup(p.close)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		hostDone := hostTestRun(t, ctx, p, socket)
		ext := &hostTestExtension{t: t, p: p}
		ext.mustHello()
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
		err := hostTestWait(t, hostDone, 2*time.Second)
		if err == nil || !strings.Contains(err.Error(), "closed") {
			t.Fatalf("bridge closed error = %v", err)
		}
	})
}

type hostTestBlockingReader struct {
	started   chan struct{}
	closed    chan struct{}
	startOnce sync.Once
	closeOnce sync.Once
}

func newHostTestBlockingReader() *hostTestBlockingReader {
	return &hostTestBlockingReader{started: make(chan struct{}), closed: make(chan struct{})}
}

func (r *hostTestBlockingReader) Read([]byte) (int, error) {
	r.startOnce.Do(func() { close(r.started) })
	<-r.closed
	return 0, io.EOF
}

func (r *hostTestBlockingReader) Close() error {
	r.closeOnce.Do(func() { close(r.closed) })
	return nil
}

type hostTestBlockingWriter struct {
	started   chan struct{}
	closed    chan struct{}
	startOnce sync.Once
	closeOnce sync.Once
}

func newHostTestBlockingWriter() *hostTestBlockingWriter {
	return &hostTestBlockingWriter{started: make(chan struct{}), closed: make(chan struct{})}
}

func (w *hostTestBlockingWriter) Write([]byte) (int, error) {
	w.startOnce.Do(func() { close(w.started) })
	<-w.closed
	return 0, errors.New("write after close")
}

func (w *hostTestBlockingWriter) Close() error {
	w.closeOnce.Do(func() { close(w.closed) })
	return nil
}

type hostTestCloseWriter struct {
	closed    chan struct{}
	closeOnce sync.Once
}

func newHostTestCloseWriter() *hostTestCloseWriter {
	return &hostTestCloseWriter{closed: make(chan struct{})}
}

func (w *hostTestCloseWriter) Write(p []byte) (int, error) { return len(p), nil }

func (w *hostTestCloseWriter) Close() error {
	w.closeOnce.Do(func() { close(w.closed) })
	return nil
}

func TestHostCancellationClosesBlockingStdio(t *testing.T) {
	t.Run("blocking read", func(t *testing.T) {
		reader := newHostTestBlockingReader()
		writer := newHostTestCloseWriter()
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		done := make(chan error, 1)
		go func() {
			done <- RunHost(ctx, hostTestOrigin(), reader, writer, "/nonexistent.sock")
		}()
		hostTestWaitChannel(t, reader.started, "host read to start")
		cancel()
		err := hostTestWait(t, done, time.Second)
		if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "did not stop") {
			t.Fatalf("RunHost error = %v, want clean context.Canceled", err)
		}
		select {
		case <-reader.closed:
		default:
			t.Fatal("blocking reader was not closed")
		}
		select {
		case <-writer.closed:
		default:
			t.Fatal("writer was not closed")
		}
	})
	t.Run("blocking write", func(t *testing.T) {
		d, socket := hostTestStartFakeDaemon(t, nil)
		goodHello := framingTestRawFrame([]byte(`{"type":"hello","version":1}`))
		writer := newHostTestBlockingWriter()
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		done := make(chan error, 1)
		go func() {
			done <- RunHost(ctx, hostTestOrigin(), io.NopCloser(bytes.NewReader(goodHello)), writer, socket)
		}()
		hostTestWaitChannel(t, writer.started, "ready write to start")
		cancel()
		err := hostTestWait(t, done, time.Second)
		if err == nil || err.Error() != context.Canceled.Error() {
			t.Fatalf("RunHost error = %v, want clean context.Canceled", err)
		}
		select {
		case <-writer.closed:
		default:
			t.Fatal("blocking writer was not closed")
		}
		detached := hostTestWaitChannel(t, d.detaches, "detach")
		if detached.Token != "tok-test" {
			t.Fatalf("detach params = %#v", detached)
		}
	})
}

type hostTestFailWriter struct{ err error }

func (w hostTestFailWriter) Write([]byte) (int, error) { return 0, w.err }

func TestHostReadyWriteFailureDetaches(t *testing.T) {
	d, socket := hostTestStartFakeDaemon(t, nil)
	goodHello := framingTestRawFrame([]byte(`{"type":"hello","version":1}`))
	sentinel := errors.New("stdout broken")
	err := RunHost(context.Background(), hostTestOrigin(), io.NopCloser(bytes.NewReader(goodHello)), hostTestFailWriter{err: sentinel}, socket)
	if !errors.Is(err, sentinel) || !strings.Contains(err.Error(), "send ready") {
		t.Fatalf("RunHost error = %v, want wrapped send ready error", err)
	}
	detached := hostTestWaitChannel(t, d.detaches, "detach")
	if detached.Token != "tok-test" {
		t.Fatalf("detach params = %#v", detached)
	}
}

type hostTestBackpressureWriter struct {
	out       *io.PipeWriter
	blocked   chan struct{}
	closed    chan struct{}
	blockOnce sync.Once
	closeOnce sync.Once
	mu        sync.Mutex
	writes    int
}

func newHostTestBackpressureWriter(out *io.PipeWriter) *hostTestBackpressureWriter {
	return &hostTestBackpressureWriter{
		out:     out,
		blocked: make(chan struct{}),
		closed:  make(chan struct{}),
	}
}

func (w *hostTestBackpressureWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.writes++
	block := w.writes > 1
	w.mu.Unlock()
	if block {
		w.blockOnce.Do(func() { close(w.blocked) })
		<-w.closed
		return 0, errors.New("write after close")
	}
	return w.out.Write(p)
}

func (w *hostTestBackpressureWriter) Close() error {
	w.closeOnce.Do(func() {
		close(w.closed)
		_ = w.out.Close()
	})
	return nil
}

func TestHostCancelWhilePollOutputBackpressured(t *testing.T) {
	d, socket := hostTestStartFakeDaemon(t, nil)
	p := newHostTestPipe()
	t.Cleanup(p.close)
	out := newHostTestBackpressureWriter(p.outW)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		done <- RunHost(ctx, hostTestOrigin(), p.inR, out, socket)
	}()
	ext := &hostTestExtension{t: t, p: p}
	ext.mustHello()

	d.polls <- &Message{
		Type:       messageTypeCall,
		ID:         "call-1",
		Method:     "tabs",
		Args:       json.RawMessage(`{}`),
		DeadlineMS: time.Now().Add(5 * time.Second).UnixMilli(),
	}
	hostTestWaitChannel(t, out.blocked, "poll output write to block")
	cancel()
	err := hostTestWait(t, done, time.Second)
	if err == nil || err.Error() != context.Canceled.Error() {
		t.Fatalf("RunHost error = %v, want clean context.Canceled", err)
	}
	select {
	case <-out.closed:
	default:
		t.Fatal("backpressured writer was not closed")
	}
	detached := hostTestWaitChannel(t, d.detaches, "detach")
	if detached.Token != "tok-test" {
		t.Fatalf("detach params = %#v", detached)
	}
}

func TestHostNonClosableFiniteStreams(t *testing.T) {
	goodHello := framingTestRawFrame([]byte(`{"type":"hello","version":1}`))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	t.Cleanup(cancel)
	done := make(chan error, 1)
	var out bytes.Buffer
	go func() {
		done <- RunHost(ctx, hostTestOrigin(), bytes.NewReader(goodHello), &out, filepath.Join(t.TempDir(), "none.sock"))
	}()
	err := hostTestWait(t, done, time.Second)
	if err == nil || !strings.Contains(err.Error(), "connect to fazai daemon") {
		t.Fatalf("non-closable stream error = %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("wrote %d bytes despite dial failure", out.Len())
	}

	badHello := framingTestRawFrame([]byte(`{"type":"hello","version":2}`))
	if err := RunHost(context.Background(), hostTestOrigin(), bytes.NewReader(badHello), &out, filepath.Join(t.TempDir(), "none.sock")); err == nil {
		t.Fatal("invalid hello accepted on non-closable stream")
	}
}

func TestHostCleanEOFDetachesThroughFreshConnection(t *testing.T) {
	d, socket := hostTestStartFakeDaemon(t, nil)
	p := newHostTestPipe()
	t.Cleanup(p.close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hostDone := hostTestRun(t, ctx, p, socket)
	ext := &hostTestExtension{t: t, p: p}
	ext.mustHello()
	if err := p.inW.Close(); err != nil {
		t.Fatal(err)
	}
	if err := hostTestWait(t, hostDone, 2*time.Second); err != nil {
		t.Fatalf("RunHost after EOF = %v, want nil", err)
	}
	detached := hostTestWaitChannel(t, d.detaches, "detach")
	if detached.Token != "tok-test" {
		t.Fatalf("detach params = %#v", detached)
	}
	methods := d.recordedMethods()
	sawDetach := false
	for _, method := range methods {
		if method == ipcDetachMethod {
			sawDetach = true
		}
		switch method {
		case ipcAttachMethod, ipcPollMethod, ipcReplyMethod, ipcDetachMethod:
		default:
			t.Fatalf("host invoked unexpected IPC method %q", method)
		}
	}
	if !sawDetach {
		t.Fatalf("detach not recorded in methods %v", methods)
	}
}

func TestHostCommandIDAndStaleReplyHelpers(t *testing.T) {
	if !hostValidCommandID(strings.Repeat("a", maxCommandIDLen)) {
		t.Fatal("id at max length rejected")
	}
	for _, bad := range []string{"", strings.Repeat("a", maxCommandIDLen+1), "call\n1", "call\x001", "call\x7f1", "\xff"} {
		if hostValidCommandID(bad) {
			t.Fatalf("invalid id %q accepted", bad)
		}
	}
	if !isStaleReplyError(errors.New(staleReplyErrorText)) {
		t.Fatal("exact stale reply error not recognized")
	}
	for _, notStale := range []error{
		nil,
		errors.New("unknown or stale browser command reply extra"),
		errors.New("browser session token is stale or unknown"),
	} {
		if isStaleReplyError(notStale) {
			t.Fatalf("non-matching error %v treated as stale", notStale)
		}
	}
}

func TestHostPollResultDelayCheck(t *testing.T) {
	start := time.Unix(100, 0)
	if hostPollResultDelayed(start, start.Add(defaultLease-time.Millisecond)) {
		t.Fatal("poll within lease treated as delayed")
	}
	if !hostPollResultDelayed(start, start.Add(defaultLease)) {
		t.Fatal("poll exactly at lease not treated as delayed")
	}
	if !hostPollResultDelayed(start, start.Add(defaultLease+time.Millisecond)) {
		t.Fatal("poll beyond lease not treated as delayed")
	}
}

func TestHostWriteHelperTimesOutBlockedPipe(t *testing.T) {
	pr, pw := io.Pipe()
	t.Cleanup(func() {
		_ = pr.Close()
		_ = pw.Close()
	})
	closed := make(chan struct{}, 1)
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		done <- hostWriteFrame(context.Background(), pw, func() {
			closed <- struct{}{}
			_ = pw.Close()
		}, Message{Type: messageTypeReady, Version: ProtocolVersion}, start.Add(25*time.Millisecond))
	}()
	err := hostTestWait(t, done, time.Second)
	if !errors.Is(err, errHostWriteTimeout) {
		t.Fatalf("hostWriteFrame error = %v, want errHostWriteTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("bounded write took %v", elapsed)
	}
	select {
	case <-closed:
	default:
		t.Fatal("closeOut was not called on write timeout")
	}
	if _, err := pw.Write([]byte("x")); err == nil {
		t.Fatal("pipe writer remained open after write timeout")
	}
}

func TestHostWriteHelperTimesOutPartialFrame(t *testing.T) {
	pr, pw := io.Pipe()
	partial := make(chan []byte, 1)
	readerDone := make(chan struct{})
	stopRead := make(chan struct{})
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			close(stopRead)
			_ = pr.Close()
			_ = pw.Close()
			select {
			case <-readerDone:
			case <-time.After(time.Second):
			}
		})
	}
	t.Cleanup(stop)
	go func() {
		defer close(readerDone)
		buf := make([]byte, 6)
		n, err := io.ReadFull(pr, buf)
		if err != nil {
			return
		}
		partial <- buf[:n]
		<-stopRead
	}()

	start := time.Now()
	done := make(chan error, 1)
	go func() {
		done <- hostWriteFrame(context.Background(), pw, func() { _ = pw.Close() },
			Message{Type: messageTypeReady, Version: ProtocolVersion}, start.Add(40*time.Millisecond))
	}()
	first := hostTestWaitChannel(t, partial, "partial native frame bytes")
	if len(first) != 6 {
		t.Fatalf("partial read length = %d, want 6", len(first))
	}
	err := hostTestWait(t, done, time.Second)
	if !errors.Is(err, errHostWriteTimeout) {
		t.Fatalf("hostWriteFrame error = %v, want errHostWriteTimeout", err)
	}
	full := framingTestRawFrame([]byte(`{"type":"ready","version":1}`))
	if len(first) >= len(full) {
		t.Fatalf("partial read %d bytes is not a partial frame of %d bytes", len(first), len(full))
	}
	stop()
}

func TestHostWriteHelperDeadlineAlreadyPassed(t *testing.T) {
	pr, pw := io.Pipe()
	t.Cleanup(func() {
		_ = pr.Close()
		_ = pw.Close()
	})
	closeCalled := false
	err := hostWriteFrame(context.Background(), pw, func() {
		closeCalled = true
		_ = pw.Close()
	}, Message{Type: messageTypeReady, Version: ProtocolVersion}, time.Now().Add(-time.Millisecond))
	if !errors.Is(err, errHostWriteTimeout) {
		t.Fatalf("hostWriteFrame error = %v, want errHostWriteTimeout", err)
	}
	if !closeCalled {
		t.Fatal("closeOut was not called for an expired deadline")
	}
}

func TestHostWriteHelperSuccess(t *testing.T) {
	var out bytes.Buffer
	closeCalled := false
	err := hostWriteFrame(context.Background(), &out, func() { closeCalled = true },
		Message{Type: messageTypeReady, Version: ProtocolVersion}, time.Now().Add(time.Second))
	if err != nil {
		t.Fatalf("hostWriteFrame: %v", err)
	}
	if closeCalled {
		t.Fatal("closeOut was called on a successful write")
	}
	raw, err := readNativeFrame(&out, maxNativeOutbound)
	if err != nil {
		t.Fatalf("read written frame: %v", err)
	}
	if string(raw) != `{"type":"ready","version":1}` {
		t.Fatalf("written frame = %s", raw)
	}
}

func TestHostWriteHelperPollCutoff(t *testing.T) {
	start := time.Unix(1000, 0)
	leaseCutoff := start.Add(defaultLease)
	callAfterLease := &Message{Type: messageTypeCall, ID: "call-1", DeadlineMS: start.Add(defaultLease + time.Second).UnixMilli()}
	if got := hostPollWriteDeadline(start, callAfterLease); !got.Equal(leaseCutoff) {
		t.Fatalf("call after lease cutoff = %v, want %v", got, leaseCutoff)
	}
	commandDeadline := start.Add(2 * time.Second)
	callBeforeLease := &Message{Type: messageTypeCall, ID: "call-2", DeadlineMS: commandDeadline.UnixMilli()}
	if got := hostPollWriteDeadline(start, callBeforeLease); !got.Equal(commandDeadline) {
		t.Fatalf("call before lease cutoff = %v, want %v", got, commandDeadline)
	}
	cancel := &Message{Type: messageTypeCancel, ID: "call-3"}
	if got := hostPollWriteDeadline(start, cancel); !got.Equal(leaseCutoff) {
		t.Fatalf("cancel cutoff = %v, want %v", got, leaseCutoff)
	}
}

func TestHostIPCCallTimeoutClosesBlockedConnection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stall.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan net.Conn, 1)
	acceptDone := make(chan struct{})
	t.Cleanup(func() {
		_ = listener.Close()
		select {
		case <-acceptDone:
		case <-time.After(time.Second):
		}
		select {
		case conn := <-accepted:
			_ = conn.Close()
		default:
		}
	})
	go func() {
		defer close(acceptDone)
		conn, err := listener.Accept()
		if err == nil {
			accepted <- conn
		}
	}()
	client, err := ipc.Dial(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	serverConn := hostTestWaitChannel(t, accepted, "stalled server accept")
	t.Cleanup(func() { _ = serverConn.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = hostIPCCall(ctx, client, ipcReplyMethod, map[string]any{
		"token":  "tok-test",
		"id":     "call-1",
		"result": strings.Repeat("x", 4<<20),
	}, nil)
	if err == nil {
		t.Fatal("blocked IPC call succeeded")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("blocked IPC call took %v to return after timeout", elapsed)
	}
}
