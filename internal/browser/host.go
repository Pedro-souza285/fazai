package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/ipc"
)

const (
	hostHandshakeTimeout = 2 * time.Second
	hostDetachTimeout    = 500 * time.Millisecond
	hostPollRPCWait      = 5 * time.Second
	hostReplyRPCWait     = 5 * time.Second
	hostReapWait         = time.Second
	staleReplyErrorText  = "unknown or stale browser command reply"
)

var (
	errHostHelloTimeout = errors.New("timed out waiting for extension hello")
	errHostWriteTimeout = errors.New("browser host: native write deadline exceeded")
)

// RunHost runs the native messaging host for one Chromium native messaging connection.
// It authenticates the exact extension origin, waits for the extension hello, attaches to the
// fazai daemon over IPC and relays only browser call/cancel envelopes and reply results. The
// host never reconnects or replays a command: any cancellation, EOF, invalid frame or daemon
// loss closes the session and detaches best effort.
//
// Blocking in and out streams must implement io.Closer so cancellation can unblock reads and
// writes promptly. Non-closable finite streams (such as bytes.Reader) are left to finish on
// their own because there is no way to interrupt a blocked Read or Write on them.
func RunHost(ctx context.Context, origin string, in io.Reader, out io.Writer, socket string) (retErr error) {
	if origin != hostExtensionOrigin() {
		return fmt.Errorf("browser host: unexpected extension origin %q", origin)
	}
	if in == nil || out == nil {
		return errors.New("browser host: missing native messaging stdio")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	sessionCtx, cancel := context.WithCancel(ctx)

	stdinCloser, stdinClosable := in.(io.Closer)
	stdoutCloser, stdoutClosable := out.(io.Closer)
	var closeStdioOnce sync.Once
	closeStdio := func() {
		closeStdioOnce.Do(func() {
			// Closing stdio on cancellation or shutdown unblocks a read or write that would
			// otherwise keep the host process alive after the session ends.
			if stdinClosable {
				_ = stdinCloser.Close()
			}
			if stdoutClosable {
				_ = stdoutCloser.Close()
			}
		})
	}
	stopStdio := context.AfterFunc(sessionCtx, closeStdio)

	type nativeEvent struct {
		raw json.RawMessage
		err error
	}
	events := make(chan nativeEvent, 1)
	stopRead := make(chan struct{})
	var stopReadOnce sync.Once
	stopReadLoop := func() { stopReadOnce.Do(func() { close(stopRead) }) }
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			raw, err := readNativeFrame(in, maxNativeInbound)
			select {
			case events <- nativeEvent{raw: raw, err: err}:
			case <-stopRead:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	var (
		client           *ipc.Client
		token            string
		attached         bool
		pollStarted      bool
		pollDone         = make(chan struct{})
		stopClientCancel func() bool
	)
	defer func() {
		cancel()
		closeStdio()
		stopReadLoop()
		if client != nil {
			_ = client.Close()
		}
		var reapErr error
		if pollStarted && !hostWaitClosed(pollDone, hostReapWait) {
			reapErr = errors.Join(reapErr, errors.New("browser host: poll loop did not stop"))
		}
		if attached && token != "" {
			// Detach runs on its own bounded connection. The original client may be blocked in a
			// write or encode, and its connection is deliberately closed before any wait.
			hostDetach(socket, token)
		}
		if stdinClosable {
			if !hostWaitClosed(readDone, hostReapWait) {
				reapErr = errors.Join(reapErr, errors.New("browser host: input reader did not stop"))
			}
		} else {
			select {
			case <-readDone:
			default:
			}
		}
		if stopClientCancel != nil {
			stopClientCancel()
		}
		stopStdio()
		if reapErr != nil {
			if retErr == nil {
				retErr = reapErr
			} else {
				retErr = errors.Join(retErr, reapErr)
			}
		}
	}()

	readNext := func(timeout time.Duration) (json.RawMessage, error, error) {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case ev := <-events:
			return ev.raw, ev.err, nil
		case <-sessionCtx.Done():
			return nil, nil, sessionCtx.Err()
		case <-timer.C:
			return nil, nil, errHostHelloTimeout
		}
	}

	helloRaw, helloReadErr, waitErr := readNext(hostHandshakeTimeout)
	if waitErr != nil {
		return fmt.Errorf("browser host: waiting for hello: %w", waitErr)
	}
	if helloReadErr != nil {
		return fmt.Errorf("browser host: read hello: %w", helloReadErr)
	}
	var hello struct {
		Type    string `json:"type"`
		Version int    `json:"version"`
	}
	if err := decodeStrictNative(helloRaw, &hello); err != nil {
		return fmt.Errorf("browser host: invalid hello: %w", err)
	}
	if hello.Type != messageTypeHello || hello.Version != ProtocolVersion {
		return fmt.Errorf("browser host: first native message must be hello version %d", ProtocolVersion)
	}

	dialCtx, dialCancel := context.WithTimeout(sessionCtx, hostHandshakeTimeout)
	dialed, dialErr := ipc.Dial(dialCtx, socket)
	dialCancel()
	if dialErr != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		return fmt.Errorf("browser host: connect to fazai daemon: %w", dialErr)
	}
	client = dialed
	stopClientCancel = context.AfterFunc(sessionCtx, func() { _ = dialed.Close() })

	var attachedResult AttachResult
	if err := hostIPCCallTimeout(sessionCtx, client, hostHandshakeTimeout, ipcAttachMethod, AttachParams{Version: ProtocolVersion}, &attachedResult); err != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		return fmt.Errorf("browser host: attach: %w", err)
	}
	if err := validateTokenShape(attachedResult.Token); err != nil {
		return fmt.Errorf("browser host: attach returned an invalid token: %w", err)
	}
	token = attachedResult.Token
	attached = true

	readyDeadline := time.Now().Add(hostHandshakeTimeout)
	if err := hostWriteFrame(sessionCtx, out, closeStdio, Message{Type: messageTypeReady, Version: ProtocolVersion}, readyDeadline); err != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		return fmt.Errorf("browser host: send ready: %w", err)
	}

	pollErr := make(chan error, 1)
	pollStarted = true
	go func() {
		defer close(pollDone)
		if err := runHostPollLoop(sessionCtx, client, token, out, closeStdio); err != nil {
			select {
			case pollErr <- err:
			default:
			}
		}
	}()

	for {
		select {
		case <-sessionCtx.Done():
			if err := ctx.Err(); err != nil {
				return err
			}
			return context.Canceled
		case err := <-pollErr:
			return err
		case ev := <-events:
			if ev.err != nil {
				// Cancelling closes stdin, so the read error that follows is not the reason.
				if err := ctx.Err(); err != nil {
					return err
				}
				if errors.Is(ev.err, io.EOF) {
					return nil
				}
				return fmt.Errorf("browser host: read native frame: %w", ev.err)
			}
			if err := handleNativeReply(sessionCtx, client, token, ev.raw); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return err
			}
		}
	}
}

func hostExtensionOrigin() string {
	return "chrome-extension://" + ExtensionID + "/"
}

func hostWaitClosed(ch <-chan struct{}, limit time.Duration) bool {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
}

// hostIPCCall invokes one IPC method and closes the client connection if ctx ends, because an
// ipc.Client write can block on its connection or write mutex without observing ctx.
func hostIPCCall(ctx context.Context, client *ipc.Client, method string, params, out any) error {
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	err := client.Call(ctx, method, params, out)
	stop()
	return err
}

func hostIPCCallTimeout(parent context.Context, client *ipc.Client, timeout time.Duration, method string, params, out any) error {
	ctx, cancel := context.WithTimeout(parent, timeout)
	err := hostIPCCall(ctx, client, method, params, out)
	cancel()
	return err
}

func hostDetach(socket, token string) {
	ctx, cancel := context.WithTimeout(context.Background(), hostDetachTimeout)
	defer cancel()
	client, err := ipc.Dial(ctx, socket)
	if err != nil {
		return
	}
	defer client.Close()
	_ = hostIPCCall(ctx, client, ipcDetachMethod, DetachParams{Token: token}, nil)
}

// hostWriteFrame writes one native frame with an absolute deadline. If the deadline or ctx ends
// first, closeOut closes a closable stream so a blocked write cannot complete a partial frame
// after the session or command deadline. The error is fatal to the session: never retry it.
func hostWriteFrame(ctx context.Context, out io.Writer, closeOut func(), message any, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	closeOutput := func() {
		if closeOut != nil {
			closeOut()
			return
		}
		if closer, ok := out.(io.Closer); ok {
			_ = closer.Close()
		}
	}
	if !time.Now().Before(deadline) {
		closeOutput()
		return errHostWriteTimeout
	}
	writeCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	stop := context.AfterFunc(writeCtx, closeOutput)
	err := writeNativeFrame(out, message, maxNativeOutbound)
	stopped := stop()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if !stopped || writeCtx.Err() != nil {
			return fmt.Errorf("%w: %v", errHostWriteTimeout, err)
		}
		return err
	}
	if !stopped || writeCtx.Err() != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return errHostWriteTimeout
	}
	return nil
}

func hostPollWriteDeadline(pollStarted time.Time, msg *Message) time.Time {
	cutoff := pollStarted.Add(defaultLease)
	if msg.Type == messageTypeCall {
		commandDeadline := time.UnixMilli(msg.DeadlineMS)
		if commandDeadline.Before(cutoff) {
			cutoff = commandDeadline
		}
	}
	return cutoff
}

// decodeStrictNative decodes exactly one JSON value into out, rejecting unknown fields and
// trailing data.
func decodeStrictNative(raw json.RawMessage, out any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("trailing JSON value")
		}
		return err
	}
	return nil
}

func hostValidCommandID(id string) bool {
	return id != "" && len(id) <= maxCommandIDLen && utf8.ValidString(id) && printableSingleLine(id)
}

func handleNativeReply(ctx context.Context, client *ipc.Client, token string, raw json.RawMessage) error {
	var wire struct {
		Type   string          `json:"type"`
		ID     string          `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := decodeStrictNative(raw, &wire); err != nil {
		return fmt.Errorf("browser host: invalid native reply: %w", err)
	}
	if wire.Type != messageTypeReply {
		return fmt.Errorf("browser host: unexpected native message type %q", wire.Type)
	}
	if !hostValidCommandID(wire.ID) {
		return errors.New("browser host: invalid reply id")
	}
	hasResult := wire.Result != nil
	hasError := wire.Error != nil
	if hasResult == hasError {
		return errors.New("browser host: reply must contain exactly one of result or error")
	}

	reply := ReplyParams{Token: token, ID: wire.ID}
	if hasError {
		var text string
		if err := json.Unmarshal(wire.Error, &text); err != nil || text == "" ||
			len(text) > maxErrorLen || !utf8.ValidString(text) || !printableSingleLine(text) {
			return errors.New("browser host: invalid reply error text")
		}
		reply.Error = text
	} else {
		if len(wire.Result) > maxReplyBytes {
			return errors.New("browser host: reply result is too large")
		}
		if err := validateJSONObject(wire.Result); err != nil {
			return errors.New("browser host: reply result must be a JSON object")
		}
		reply.Result = wire.Result
	}

	if err := hostIPCCallTimeout(ctx, client, hostReplyRPCWait, ipcReplyMethod, reply, nil); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if isStaleReplyError(err) {
			// Late or duplicate replies are rejected by the bridge without completing any newer
			// call. They are expected after cancellation, so keep the healthy session alive.
			return nil
		}
		return fmt.Errorf("browser host: forward reply: %w", err)
	}
	return nil
}

func runHostPollLoop(ctx context.Context, client *ipc.Client, token string, out io.Writer, closeOutput func()) error {
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		pollStarted := time.Now()
		var polled PollResult
		err := hostIPCCallTimeout(ctx, client, hostPollRPCWait, ipcPollMethod, PollParams{Token: token}, &polled)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("browser host: poll: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return nil
		}
		msg := polled.Message
		if msg == nil {
			continue
		}
		if hostPollResultDelayed(pollStarted, time.Now()) {
			return errors.New("browser host: poll response arrived after the session lease expired")
		}
		if err := validateDaemonMessage(msg); err != nil {
			return err
		}
		if msg.Type == messageTypeCall && !time.Now().Before(time.UnixMilli(msg.DeadlineMS)) {
			// The deadline passed between daemon delivery and forwarding; never send an expired
			// effect to the extension. Fail the call through the normal reply path instead.
			if err := rejectExpiredCall(ctx, client, token, msg.ID); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
			continue
		}
		deadline := hostPollWriteDeadline(pollStarted, msg)
		if err := hostWriteFrame(ctx, out, closeOutput, msg, deadline); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("browser host: write native message: %w", err)
		}
	}
}

func hostPollResultDelayed(pollStarted, now time.Time) bool {
	return !now.Before(pollStarted.Add(defaultLease))
}

func rejectExpiredCall(ctx context.Context, client *ipc.Client, token, id string) error {
	err := hostIPCCallTimeout(ctx, client, hostReplyRPCWait, ipcReplyMethod, ReplyParams{
		Token: token,
		ID:    id,
		Error: "browser command deadline expired before delivery",
	}, nil)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		if isStaleReplyError(err) {
			return nil
		}
		return fmt.Errorf("browser host: reject expired command: %w", err)
	}
	return nil
}

func validateDaemonMessage(msg *Message) error {
	if msg == nil {
		return errors.New("browser host: daemon sent an empty message")
	}
	if !hostValidCommandID(msg.ID) {
		return errors.New("browser host: daemon sent an invalid command id")
	}
	switch msg.Type {
	case messageTypeCall:
		if _, ok := browserMethods[msg.Method]; !ok {
			return fmt.Errorf("browser host: daemon requested unsupported browser method %q", msg.Method)
		}
		if msg.Version != 0 {
			return errors.New("browser host: call message carries an unexpected version")
		}
		if msg.DeadlineMS <= 0 {
			return errors.New("browser host: call message is missing a deadline")
		}
		if len(msg.Args) == 0 || validateJSONObject(msg.Args) != nil {
			return errors.New("browser host: call arguments must be a JSON object")
		}
		return nil
	case messageTypeCancel:
		if msg.Method != "" || len(msg.Args) != 0 || msg.DeadlineMS != 0 || msg.Version != 0 {
			return errors.New("browser host: cancel message carries unexpected fields")
		}
		return nil
	default:
		return fmt.Errorf("browser host: daemon sent unexpected message type %q", msg.Type)
	}
}

func isStaleReplyError(err error) bool {
	return err != nil && err.Error() == staleReplyErrorText
}
