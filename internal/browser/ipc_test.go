package browser

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/ipc"
)

func TestIPCHandlerValidation(t *testing.T) {
	b := newTestBridge(t)
	ctx := context.Background()

	if _, err := b.handleAttach(ctx, json.RawMessage(`{"version":1,"extra":true}`)); err == nil {
		t.Fatal("attach accepted an unknown field")
	}
	if _, err := b.handleAttach(ctx, json.RawMessage(`{"version":2}`)); err == nil || !strings.Contains(err.Error(), "unsupported browser protocol version") {
		t.Fatalf("version error = %v", err)
	}
	if _, err := b.handlePoll(ctx, json.RawMessage(`{}`)); err == nil || err.Error() != "missing browser session token" {
		t.Fatalf("poll missing token error = %v", err)
	}
	if _, err := b.handleStatus(ctx, json.RawMessage(`{"x":1}`)); err == nil {
		t.Fatal("status accepted parameters")
	}

	token := attachTest(t, b)
	badReplies := []struct {
		name  string
		reply string
	}{
		{"unknown field", `{"token":"` + token + `","id":"call-1","result":{},"extra":true}`},
		{"both result and error", `{"token":"` + token + `","id":"call-1","result":{},"error":"no"}`},
		{"neither result nor error", `{"token":"` + token + `","id":"call-1"}`},
		{"scalar result", `{"token":"` + token + `","id":"call-1","result":"text"}`},
		{"newline error", `{"token":"` + token + `","id":"call-1","error":"bad\ninput"}`},
	}
	for _, test := range badReplies {
		t.Run(test.name, func(t *testing.T) {
			if _, err := b.handleReply(ctx, json.RawMessage(test.reply)); err == nil {
				t.Fatal("invalid reply was accepted")
			}
		})
	}
}

func TestIPCWireRoundTrip(t *testing.T) {
	b := newTestBridge(t)
	var srv ipc.Server
	b.Register(&srv)
	path := filepath.Join(t.TempDir(), "fazai.sock")
	if err := srv.Listen(path); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	serveDone := make(chan error, 1)
	go func() { serveDone <- srv.Serve(ctx) }()
	var client *ipc.Client
	t.Cleanup(func() {
		if client != nil {
			_ = client.Close()
		}
		cancel()
		select {
		case err := <-serveDone:
			if err != nil {
				t.Errorf("serve: %v", err)
			}
		case <-time.After(time.Second):
			t.Error("IPC server did not stop")
		}
	})

	var err error
	client, err = ipc.Dial(ctx, path)
	if err != nil {
		t.Fatal(err)
	}

	var attached AttachResult
	if err := client.Call(ctx, ipcAttachMethod, AttachParams{Version: ProtocolVersion}, &attached); err != nil {
		t.Fatalf("attach over IPC: %v", err)
	}
	if attached.Token == "" {
		t.Fatal("attach returned an empty token")
	}
	var status StatusResult
	if err := client.Call(ctx, ipcStatusMethod, nil, &status); err != nil {
		t.Fatalf("status over IPC: %v", err)
	}
	if status.Status != "" {
		t.Fatalf("connected status = %q", status.Status)
	}

	connection, err := b.Connection()
	if err != nil {
		t.Fatalf("bridge connection: %v", err)
	}
	call := startCall(ctx, b, connection, "tabs", nil)
	waitFor(t, "IPC test call to queue", func() bool { return queuedLen(b) == 1 })
	var polled PollResult
	if err := client.Call(ctx, ipcPollMethod, PollParams{Token: attached.Token}, &polled); err != nil {
		t.Fatalf("poll over IPC: %v", err)
	}
	if polled.Message == nil || polled.Message.Type != "call" || polled.Message.Method != "tabs" {
		t.Fatalf("polled message = %#v", polled.Message)
	}
	if err := client.Call(ctx, ipcReplyMethod, ReplyParams{
		Token:  attached.Token,
		ID:     polled.Message.ID,
		Result: json.RawMessage(`{"text":"tabs"}`),
	}, nil); err != nil {
		t.Fatalf("reply over IPC: %v", err)
	}
	out := outcomeWithin(t, call, 200*time.Millisecond)
	if out.err != nil || string(out.result) != `{"text":"tabs"}` {
		t.Fatalf("call outcome = %s, %v", out.result, out.err)
	}

	if err := client.Call(ctx, ipcDetachMethod, DetachParams{Token: attached.Token}, nil); err != nil {
		t.Fatalf("detach over IPC: %v", err)
	}
	if err := client.Call(ctx, ipcStatusMethod, nil, &status); err != nil {
		t.Fatalf("detached status over IPC: %v", err)
	}
	if status.Status != "Browser extension is not connected" {
		t.Fatalf("detached status = %q", status.Status)
	}
}
