package agent

import (
	"context"
	"errors"
)

// Session is one warm Claude Code process serving sequential turns of a conversation.
type Session struct{}

// New starts a process without waiting for initialization or sending a paid model request.
func New(ctx context.Context, opts Options) (*Session, error) {
	return nil, errors.New("agent: not implemented")
}

// Turn sends one user message and streams typed events to fn on the calling goroutine until the
// terminal result. Cancelling ctx interrupts Claude; that is not an error (Result.Cancelled).
func (s *Session) Turn(ctx context.Context, text string, fn func(Event)) (Result, error) {
	return Result{}, ErrClosed
}

// Done is closed when the process is gone (closed, killed or exited). A spent Session must be
// replaced by a new one built with the conversation's text-only Continuity.
func (s *Session) Done() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

// Spent reports whether Done is closed.
func (s *Session) Spent() bool { return true }

// Close stops the process (graceful, then kill) and removes its private working directory.
func (s *Session) Close() error { return nil }
