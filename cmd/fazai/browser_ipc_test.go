package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/browser"
	"github.com/nathabonfim59/fazai/internal/ipc"
)

const (
	// ipcTestMaxFrame bounds a frame read back from the host, as the extension's side would.
	ipcTestMaxFrame = 1 << 20
	ipcTestIOWait   = 5 * time.Second
	ipcTestJoinWait = 5 * time.Second
)

// The host process sees stdin and stdout as OS pipes, never text streams: a frame whose length
// header holds LF, CR or Ctrl-Z bytes must pass through untouched. This drives browserHost with
// the real browser.RunHost over os.Pipe handles against a real Bridge served on a short
// root/run/s.sock, exactly the arguments a Windows browser launch passes, with no browser.
//
// Every wait is bounded. A pipe read or write that overruns closes the peer end, which is what
// unblocks it on Windows, where anonymous pipes take no deadline. The host's own ends are closed
// as soon as it returns. Serve, the host and the call are joined in cleanup, registered before
// they start, so a failing test still stops them and reports their errors.
func TestBrowserHostBinaryFramingDaemonRoundTrip(t *testing.T) {
	sock := testSocket(t)
	bridge := browser.New()
	t.Cleanup(func() { _ = bridge.Close() })
	var srv ipc.Server
	bridge.Register(&srv)
	if err := srv.Listen(sock); err != nil {
		t.Fatalf("listen: %v", err)
	}

	// Host side reads inR and writes outW; the test writes inW and reads outR.
	inR, inW := testPipe(t)
	outR, outW := testPipe(t)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	srvDone := newJoin("IPC server")
	hostDone := newJoin("browser host")
	callDone := newJoin("bridge call")
	t.Cleanup(func() {
		cancel()
		// Closing the test's ends unblocks a host still reading or writing.
		_ = inW.Close()
		_ = outR.Close()
		// The host may end with the cancellation, and a call cut short by an earlier failure
		// fails too: those are reported only when they are not explained already. A join that
		// never ends is always reported.
		if err := hostDone.wait(t); err != nil && (errors.Is(err, errNotJoined) || !errors.Is(err, context.Canceled)) {
			t.Errorf("browser host: %v", err)
		}
		if err := callDone.wait(t); err != nil && (errors.Is(err, errNotJoined) || !t.Failed()) {
			t.Errorf("bridge call: %v", err)
		}
		if err := srvDone.wait(t); err != nil {
			t.Errorf("IPC server: %v", err)
		}
	})

	srvDone.start(func() error { return srv.Serve(ctx) })
	args := []string{"chrome-extension://" + browser.ExtensionID + "/", "--parent-window=0"}
	hostDone.start(func() error {
		err := browserHost(ctx, args, inR, outW, sock, browser.RunHost)
		// The host is done with its ends: closing them ends any read or write the test has
		// pending instead of leaving it to the timeout.
		_ = outW.Close()
		_ = inR.Close()
		return err
	})

	// 0x0D0A bytes: the header holds 0A and 0D in either byte order.
	hello := padFrame(t, `{"type":"hello","version":1}`, 0x0D0A)
	if !bytes.Contains(hello[:4], []byte{'\n'}) || !bytes.Contains(hello[:4], []byte{'\r'}) {
		t.Fatalf("hello header % x lacks LF and CR", hello[:4])
	}
	writeWithin(t, inW, inR, hello)
	if got := readFrame(t, outR, outW); got != `{"type":"ready","version":1}` {
		t.Fatalf("ready frame = %s", got)
	}

	connection := waitConnection(t, bridge)
	var result json.RawMessage
	callDone.start(func() error {
		r, err := bridge.Call(ctx, connection, "tabs", json.RawMessage(`{}`))
		result = r
		return err
	})
	var call struct {
		Type   string `json:"type"`
		ID     string `json:"id"`
		Method string `json:"method"`
	}
	if err := json.Unmarshal([]byte(readFrame(t, outR, outW)), &call); err != nil {
		t.Fatalf("decode call: %v", err)
	}
	if call.Type != "call" || call.Method != "tabs" || call.ID == "" {
		t.Fatalf("call = %+v", call)
	}
	// 0x011A bytes: a Ctrl-Z header byte, which a text-mode stream would read as end of file.
	reply := `{"type":"reply","id":` + mustJSON(t, call.ID) + `,"result":{"text":"a\r\nb"}}`
	writeWithin(t, inW, inR, padFrame(t, reply, 0x011A))
	if err := callDone.wait(t); err != nil {
		t.Fatalf("bridge call: %v", err)
	}
	if string(result) != `{"text":"a\r\nb"}` {
		t.Fatalf("call result = %s", result)
	}

	// End of input at a frame boundary is a clean end of the session.
	if err := inW.Close(); err != nil {
		t.Fatal(err)
	}
	if err := hostDone.wait(t); err != nil {
		t.Fatalf("host after EOF: %v", err)
	}
}

// testPipe returns an OS pipe whose ends are closed when the test ends, registered before the
// caller can use them.
func testPipe(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	t.Cleanup(func() {
		_ = r.Close()
		_ = w.Close()
	})
	return r, w
}

// join runs one goroutine and lets the test wait for its result, once, within ipcTestJoinWait.
type join struct {
	name string
	done chan error
	got  bool
	err  error
}

func newJoin(name string) *join { return &join{name: name} }

func (j *join) start(fn func() error) {
	j.done = make(chan error, 1)
	go func() { j.done <- fn() }()
}

func (j *join) wait(t *testing.T) error {
	t.Helper()
	if j.done == nil || j.got {
		return j.err
	}
	select {
	case j.err = <-j.done:
		j.got = true
	case <-time.After(ipcTestJoinWait):
		// Its result may still arrive and race with anything the caller reads next, so the
		// caller gets an error and must not go on.
		return fmt.Errorf("%s %w within %v", j.name, errNotJoined, ipcTestJoinWait)
	}
	return j.err
}

var errNotJoined = errors.New("did not stop")

// within runs fn, and if it has not returned by ipcTestIOWait closes peer, the other end of the
// pipe fn is blocked on, and fails the test.
func within(t *testing.T, what string, peer io.Closer, fn func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-time.After(ipcTestIOWait):
	}
	_ = peer.Close()
	select {
	case <-done:
	case <-time.After(ipcTestJoinWait):
		t.Errorf("%s stayed blocked after its peer was closed", what)
	}
	t.Fatalf("%s did not finish within %v", what, ipcTestIOWait)
	return nil
}

func writeWithin(t *testing.T, w io.Writer, peer io.Closer, frame []byte) {
	t.Helper()
	if err := within(t, "pipe write", peer, func() error {
		_, err := w.Write(frame)
		return err
	}); err != nil {
		t.Fatalf("write frame: %v", err)
	}
}

// padFrame frames body padded with JSON whitespace to exactly size bytes, in the native byte
// order the host and browsers use.
func padFrame(t *testing.T, body string, size int) []byte {
	t.Helper()
	if size <= 0 || size > ipcTestMaxFrame || len(body) > size {
		t.Fatalf("frame size %d cannot hold a body of %d bytes", size, len(body))
	}
	frame := make([]byte, 4, 4+size)
	binary.NativeEndian.PutUint32(frame, uint32(size))
	frame = append(frame, body...)
	return append(frame, bytes.Repeat([]byte(" "), size-len(body))...)
}

// readFrame reads one frame of at most ipcTestMaxFrame bytes within ipcTestIOWait.
func readFrame(t *testing.T, r io.Reader, peer io.Closer) string {
	t.Helper()
	var body []byte
	err := within(t, "pipe read", peer, func() error {
		var header [4]byte
		if _, err := io.ReadFull(r, header[:]); err != nil {
			return fmt.Errorf("header: %w", err)
		}
		n := binary.NativeEndian.Uint32(header[:])
		if n == 0 || uint64(n) > ipcTestMaxFrame {
			return fmt.Errorf("frame length %d is outside 1..%d", n, ipcTestMaxFrame)
		}
		body = make([]byte, int(n))
		if _, err := io.ReadFull(r, body); err != nil {
			return fmt.Errorf("body: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	return string(body)
}

// A refused origin or flag stops before the host reads stdin, writes stdout or dials: the socket
// here has no daemon, and the streams fail the test if touched.
func TestBrowserHostRefusesBeforeAnyIO(t *testing.T) {
	origin := "chrome-extension://" + browser.ExtensionID + "/"
	for _, args := range [][]string{
		{"chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/"},
		{strings.ToUpper(origin)},
		{strings.TrimSuffix(origin, "/")},
	} {
		in, out := &touchCheck{t: t}, &touchCheck{t: t}
		err := browserHost(context.Background(), args, in, out, testSocket(t), browser.RunHost)
		if err == nil || !strings.Contains(err.Error(), "origin") {
			t.Errorf("browserHost(%q) = %v, want an origin error", args, err)
		}
	}
}

type touchCheck struct{ t *testing.T }

func (c *touchCheck) Read([]byte) (int, error) {
	c.t.Error("stdin was read")
	return 0, io.EOF
}

func (c *touchCheck) Write(p []byte) (int, error) {
	c.t.Error("stdout was written")
	return 0, errors.New("stdout written")
}

func waitConnection(t *testing.T, b *browser.Bridge) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := b.Connection()
		if err == nil {
			return c
		}
		if time.Now().After(deadline) {
			t.Fatalf("no browser connection: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
