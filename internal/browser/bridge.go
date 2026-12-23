// Package browser brokers commands between the daemon and the browser extension's native host.
package browser

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"
)

const (
	defaultPollWait    = time.Second
	defaultLease       = 4 * time.Second
	defaultCallTimeout = 30 * time.Second
	defaultReplyGrace  = time.Second
	defaultMaxQueued   = 16
	defaultMaxCancels  = 4

	maxCommandArgs  = (1 << 20) - 4096
	maxReplyBytes   = (8 << 20) - 4096
	maxTokenLen     = 128
	maxCommandIDLen = 64
	maxErrorLen     = 1024
)

var (
	errDisconnected  = errors.New("Browser extension is not connected")
	errClosed        = errors.New("browser bridge is closed")
	errUnknownAction = errors.New("Browser action outcome unknown; check the page before retrying")
)

type callState uint8

const (
	callQueued callState = iota
	callDelivered
	callFinished
)

type callResult struct {
	result    json.RawMessage
	err       error
	delivered bool
}

type browserCall struct {
	id       string
	method   string
	args     json.RawMessage
	deadline time.Time
	ctx      context.Context

	state           callState
	delivered       bool
	done            bool
	cancelRequested bool
	cancelDue       time.Time
	result          chan callResult
}

type session struct {
	token    string
	lastSeen time.Time
	notify   chan struct{}

	polling bool
	queue   []*browserCall
	active  *browserCall
	cancels []string
}

// Bridge owns the single authenticated browser extension session for one daemon.
type Bridge struct {
	mu       sync.Mutex
	session  *session
	closed   bool
	nextCall uint64

	pollWait    time.Duration
	lease       time.Duration
	callTimeout time.Duration
	replyGrace  time.Duration
	maxQueued   int
	maxCancels  int
}

// New creates a disconnected bridge.
func New() *Bridge {
	return &Bridge{
		pollWait:    defaultPollWait,
		lease:       defaultLease,
		callTimeout: defaultCallTimeout,
		replyGrace:  defaultReplyGrace,
		maxQueued:   defaultMaxQueued,
		maxCancels:  defaultMaxCancels,
	}
}

// Connection returns the live session capability. It is intentionally opaque and must not be
// included in model-visible command results.
func (b *Bridge) Connection() (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return "", errClosed
	}
	if b.currentSessionLocked(time.Now()) == nil {
		return "", errDisconnected
	}
	return b.session.token, nil
}

// Status is empty while a browser extension session is healthy.
func (b *Bridge) Status() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return errClosed.Error()
	}
	if b.currentSessionLocked(time.Now()) == nil {
		return errDisconnected.Error()
	}
	return ""
}

// Call runs one browser command on the connection that was current when the caller captured it.
// Commands are serialized through the extension: later calls wait in a bounded queue, are removed
// when cancelled before delivery, and are never retried after cancellation or disconnection.
func (b *Bridge) Call(ctx context.Context, connection, method string, args json.RawMessage) (json.RawMessage, error) {
	if _, ok := browserMethods[method]; !ok {
		return nil, errors.New("unknown browser method")
	}
	args, err := normalizeArgs(args)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, errClosed
	}
	callTimeout := b.callTimeout
	b.mu.Unlock()
	callCtx, stop := context.WithTimeout(ctx, callTimeout)
	defer stop()
	deadline, _ := callCtx.Deadline()

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, errClosed
	}
	sess := b.currentSessionLocked(time.Now())
	if sess == nil {
		b.mu.Unlock()
		return nil, errDisconnected
	}
	if !sameToken(sess.token, connection) {
		b.mu.Unlock()
		return nil, errors.New("browser session token is stale or unknown")
	}
	if len(sess.queue) >= b.maxQueued {
		b.mu.Unlock()
		return nil, errors.New("too many browser commands are pending")
	}
	if err := contextErrNow(callCtx, deadline); err != nil {
		b.mu.Unlock()
		return nil, err
	}
	b.nextCall++
	call := &browserCall{
		id:       "call-" + jsonNumber(b.nextCall),
		method:   method,
		args:     args,
		deadline: deadline,
		ctx:      callCtx,
		state:    callQueued,
		result:   make(chan callResult, 1),
	}
	sess.queue = append(sess.queue, call)
	signalLocked(sess)
	b.mu.Unlock()

	select {
	case out := <-call.result:
		if err := contextErrNow(callCtx, deadline); err != nil {
			return nil, actionCancelError(method, out.delivered, err)
		}
		if out.err != nil {
			return nil, out.err
		}
		return out.result, nil
	case <-callCtx.Done():
		delivered := b.cancelCall(sess, call)
		return nil, actionCancelError(method, delivered, callCtx.Err())
	}
}

// Close disconnects the session and fails every queued or delivered command.
func (b *Bridge) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	if b.session != nil {
		b.dropSessionLocked(b.session, errClosed)
	}
	return nil
}

func normalizeArgs(args json.RawMessage) (json.RawMessage, error) {
	if len(args) == 0 {
		return json.RawMessage(`{}`), nil
	}
	if len(args) > maxCommandArgs {
		return nil, errors.New("browser command arguments are too large")
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(args, &object); err != nil || object == nil {
		return nil, errors.New("browser command arguments must be a JSON object")
	}
	return append(json.RawMessage(nil), args...), nil
}

func contextErrNow(ctx context.Context, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func actionCancelError(method string, delivered bool, cause error) error {
	if !delivered {
		return cause
	}
	if !browserMethods[method] {
		return cause
	}
	return fmt.Errorf("%w: %w", errUnknownAction, cause)
}

// Mutates reports whether a browser method changes something in the page or the browser.
func Mutates(method string) bool { return browserMethods[method] }

func jsonNumber(n uint64) string { return strconv.FormatUint(n, 10) }

func sameToken(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func newToken() string { return rand.Text() + rand.Text() }

func signalLocked(sess *session) {
	close(sess.notify)
	sess.notify = make(chan struct{})
}

func completeCallLocked(call *browserCall, out callResult) {
	if call.done {
		return
	}
	call.done = true
	call.state = callFinished
	out.delivered = call.delivered
	call.result <- out
}

func (b *Bridge) currentSessionLocked(now time.Time) *session {
	if b.session != nil && b.sessionExpiredLocked(b.session, now) {
		b.dropSessionLocked(b.session, errDisconnected)
	}
	return b.session
}

func (b *Bridge) sessionExpiredLocked(sess *session, now time.Time) bool {
	if !now.Before(sess.lastSeen.Add(b.lease)) {
		return true
	}
	if sess.active == nil {
		return false
	}
	settleDue := sess.active.deadline.Add(b.replyGrace)
	if !sess.active.cancelDue.IsZero() && sess.active.cancelDue.Before(settleDue) {
		settleDue = sess.active.cancelDue
	}
	return !now.Before(settleDue)
}

func (b *Bridge) dropSessionLocked(sess *session, err error) {
	if b.session != sess {
		return
	}
	b.session = nil
	for _, call := range sess.queue {
		completeCallLocked(call, callResult{err: err})
	}
	sess.queue = nil
	if call := sess.active; call != nil {
		// The extension may have carried out a delivered action before the connection went:
		// "not connected" alone would invite the model to do it again another way.
		if errors.Is(err, errDisconnected) {
			err = actionCancelError(call.method, call.delivered, err)
		}
		completeCallLocked(call, callResult{err: err})
		sess.active = nil
	}
	sess.cancels = nil
	signalLocked(sess)
}

func (b *Bridge) attach() (string, error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return "", errClosed
	}
	now := time.Now()
	b.currentSessionLocked(now)
	if b.session != nil {
		b.mu.Unlock()
		return "", errors.New("another browser profile is already connected")
	}
	sess := &session{
		token:    newToken(),
		lastSeen: now,
		notify:   make(chan struct{}),
	}
	b.session = sess
	b.mu.Unlock()

	go b.monitor(sess)
	return sess.token, nil
}

func (b *Bridge) poll(token string) (*Message, error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, errClosed
	}
	now := time.Now()
	deadline := now.Add(b.pollWait)
	sess := b.currentSessionLocked(now)
	if sess == nil {
		b.mu.Unlock()
		return nil, errDisconnected
	}
	if !sameToken(sess.token, token) {
		b.mu.Unlock()
		return nil, errors.New("browser session token is stale or unknown")
	}
	if sess.polling {
		b.mu.Unlock()
		return nil, errors.New("browser host already has a poll in flight")
	}
	sess.polling = true
	sess.lastSeen = now
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		sess.polling = false
		if b.session == sess {
			sess.lastSeen = time.Now()
		}
		b.mu.Unlock()
	}()

	for {
		b.mu.Lock()
		if b.closed {
			b.mu.Unlock()
			return nil, errClosed
		}
		if b.session != sess {
			b.mu.Unlock()
			return nil, errDisconnected
		}
		now = time.Now()
		if b.sessionExpiredLocked(sess, now) {
			b.dropSessionLocked(sess, errDisconnected)
			b.mu.Unlock()
			return nil, errDisconnected
		}
		if msg := b.nextMessageLocked(sess); msg != nil {
			sess.lastSeen = now
			b.mu.Unlock()
			return msg, nil
		}
		if !now.Before(deadline) {
			b.mu.Unlock()
			return nil, nil
		}
		notify := sess.notify
		b.mu.Unlock()

		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-notify:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (b *Bridge) nextMessageLocked(sess *session) *Message {
	if len(sess.cancels) > 0 {
		id := sess.cancels[0]
		copy(sess.cancels, sess.cancels[1:])
		sess.cancels[len(sess.cancels)-1] = ""
		sess.cancels = sess.cancels[:len(sess.cancels)-1]
		return &Message{Type: messageTypeCancel, ID: id}
	}
	if sess.active != nil {
		return nil
	}
	for len(sess.queue) > 0 {
		call := sess.queue[0]
		copy(sess.queue, sess.queue[1:])
		sess.queue[len(sess.queue)-1] = nil
		sess.queue = sess.queue[:len(sess.queue)-1]
		if call.state != callQueued || call.done {
			continue
		}
		if err := contextErrNow(call.ctx, call.deadline); err != nil {
			// Cancellation can be queued behind this mutex while poll holds it. A command that
			// reached that state before delivery must never reach the extension.
			completeCallLocked(call, callResult{err: err})
			continue
		}
		call.state = callDelivered
		call.delivered = true
		sess.active = call
		// Delivery starts a terminal-reply deadline that the session monitor must observe even
		// when no later bridge operation happens to wake it.
		signalLocked(sess)
		return &Message{
			Type:       messageTypeCall,
			ID:         call.id,
			Method:     call.method,
			Args:       call.args,
			DeadlineMS: call.deadline.UnixMilli(),
		}
	}
	return nil
}

func (b *Bridge) reply(reply ReplyParams) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return errClosed
	}
	now := time.Now()
	sess := b.currentSessionLocked(now)
	if sess == nil {
		return errDisconnected
	}
	if !sameToken(sess.token, reply.Token) {
		return errors.New("browser session token is stale or unknown")
	}
	sess.lastSeen = now
	if sess.active == nil || sess.active.id != reply.ID {
		return errors.New("unknown or stale browser command reply")
	}

	call := sess.active
	out := callResult{}
	if reply.Error != "" {
		out.err = errors.New(reply.Error)
	} else {
		out.result = append(json.RawMessage(nil), reply.Result...)
	}
	completeCallLocked(call, out)
	sess.active = nil
	sess.cancels = removeString(sess.cancels, reply.ID)
	signalLocked(sess)
	return nil
}

func (b *Bridge) detach(token string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return errClosed
	}
	sess := b.currentSessionLocked(time.Now())
	if sess == nil {
		return errDisconnected
	}
	if !sameToken(sess.token, token) {
		return errors.New("browser session token is stale or unknown")
	}
	b.dropSessionLocked(sess, errDisconnected)
	return nil
}

func removeString(values []string, want string) []string {
	for i, value := range values {
		if value == want {
			copy(values[i:], values[i+1:])
			values[len(values)-1] = ""
			return values[:len(values)-1]
		}
	}
	return values
}

func (b *Bridge) cancelCall(sess *session, call *browserCall) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	delivered := call.delivered
	if call.done {
		return delivered
	}
	if call.state == callQueued {
		removeQueuedLocked(sess, call)
		call.state = callFinished
		call.done = true
		signalLocked(sess)
		return delivered
	}
	if call.state != callDelivered {
		return delivered
	}
	call.done = true
	if !call.cancelRequested {
		call.cancelRequested = true
		call.cancelDue = time.Now().Add(b.replyGrace)
		if len(sess.cancels) >= b.maxCancels {
			// A bridge that cannot transmit cancellation can no longer prove effects are serialized.
			b.dropSessionLocked(sess, errDisconnected)
			return delivered
		}
		sess.cancels = append(sess.cancels, call.id)
	}
	signalLocked(sess)
	return delivered
}

func removeQueuedLocked(sess *session, call *browserCall) {
	for i, queued := range sess.queue {
		if queued == call {
			copy(sess.queue[i:], sess.queue[i+1:])
			sess.queue[len(sess.queue)-1] = nil
			sess.queue = sess.queue[:len(sess.queue)-1]
			return
		}
	}
}

func (b *Bridge) monitor(sess *session) {
	for {
		b.mu.Lock()
		if b.closed || b.session != sess {
			b.mu.Unlock()
			return
		}
		now := time.Now()
		if b.sessionExpiredLocked(sess, now) {
			b.dropSessionLocked(sess, errDisconnected)
			b.mu.Unlock()
			return
		}
		wake := sess.lastSeen.Add(b.lease)
		if sess.active != nil {
			settleDue := sess.active.deadline.Add(b.replyGrace)
			if !sess.active.cancelDue.IsZero() && sess.active.cancelDue.Before(settleDue) {
				settleDue = sess.active.cancelDue
			}
			if settleDue.Before(wake) {
				wake = settleDue
			}
		}
		notify := sess.notify
		b.mu.Unlock()

		delay := time.Until(wake)
		if delay <= 0 {
			continue
		}
		timer := time.NewTimer(delay)
		select {
		case <-notify:
			timer.Stop()
		case <-timer.C:
		}
	}
}
