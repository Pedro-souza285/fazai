package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/core"
)

// traceEnv names a folder that, when set, receives one JSON-lines file per daemon run with a
// timing record of controller events: states, transcript and reply sizes, steps with their start
// and end, approvals and turn usage. It is for measuring real sessions. Even without words a
// trace tells when the user spoke and which tools ran, so it is opt-in, the folder must be
// private to the user (Unix: owned by them, no group or other access; Windows: a protected DACL
// granting only them) and each file is created exclusively, private from creation. It never
// holds screenshots, audio, what was said or typed, tool arguments, approval text, error bodies
// or settings.
const traceEnv = "FAZAI_TRACE_DIR"

const (
	// traceQueue bounds the records waiting for the disk. The bus never blocks its publisher but
	// queues without limit for a slow subscriber, so the trace drains its subscription at once
	// and drops (and counts) records past this bound instead of growing.
	traceQueue = 1024
	// traceShutdown bounds how long the daemon waits for the last records on exit.
	traceShutdown = 2 * time.Second
	// traceNameTries bounds the suffixes tried when other runs took the same second's name.
	traceNameTries = 100
)

// startTrace starts the trace when traceEnv is set. stop, never nil, is called on exit: it
// flushes, syncs and closes the file within traceShutdown and reports any write error seen during
// the run. A failure to start is returned for the daemon to log; the daemon runs on without a
// trace, so a bad setting never keeps fazai from starting.
func startTrace(ctl core.Controller, getenv func(string) string) (stop func() error, err error) {
	noop := func() error { return nil }
	raw := getenv(traceEnv)
	if raw == "" {
		return noop, nil
	}
	f, err := createTrace(raw, time.Now())
	if err != nil {
		return noop, fmt.Errorf("trace not started: %w", err)
	}
	slog.Info("trace", "file", f.Name())
	ch, unsub := ctl.Subscribe()
	return newTracer(f, ch, unsub, traceShutdown).stop, nil
}

// traceDaemon is the daemon's hook: it starts the trace and returns the function the daemon
// defers. Both failures are logged, never returned, so a trace never decides whether fazai runs.
func traceDaemon(ctl core.Controller, getenv func(string) string) (stop func()) {
	stopTrace, err := startTrace(ctl, getenv)
	if err != nil {
		slog.Error("trace", "err", err)
	}
	return func() {
		if err := stopTrace(); err != nil {
			slog.Error("trace", "err", err)
		}
	}
}

// createTrace makes a new file for this run, never reusing one: runs started in the same second
// get a numeric suffix.
func createTrace(raw string, now time.Time) (*os.File, error) {
	dir, err := traceDir(raw)
	if err != nil {
		return nil, err
	}
	base := "fazai-trace-" + now.Format("20060102-150405")
	for i := range traceNameTries {
		name := base + ".jsonl"
		if i > 0 {
			name = base + "-" + strconv.Itoa(i+1) + ".jsonl"
		}
		f, err := createTraceFile(dir, name)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return f, err
	}
	return nil, fmt.Errorf("trace folder %s already has %d traces for %s", dir, traceNameTries, base)
}

// tracer moves records from a subscription to a file on two goroutines, so a slow disk never
// holds back the bus: the reader keeps up with the subscription and the writer drains a bounded
// queue.
type tracer struct {
	f     io.WriteCloser
	sync  func() error // f's Sync when it has one
	unsub func()

	mu      sync.Mutex
	queue   []traceRecord
	dropped int  // read from the bus but not queued since the writer last looked
	failed  bool // the writer gave up: nothing more is queued
	wake    chan struct{}

	quit       chan struct{} // closed by stop
	readerDone chan struct{}
	done       chan struct{} // closed once the file is closed; err is final then
	err        error

	timeout  time.Duration
	stopOnce sync.Once
	stopErr  error
}

func newTracer(f io.WriteCloser, ch <-chan core.Event, unsub func(), timeout time.Duration) *tracer {
	t := &tracer{
		f:          f,
		sync:       func() error { return nil },
		unsub:      unsub,
		wake:       make(chan struct{}, 1),
		quit:       make(chan struct{}),
		readerDone: make(chan struct{}),
		done:       make(chan struct{}),
		timeout:    timeout,
	}
	if s, ok := f.(interface{ Sync() error }); ok {
		t.sync = s.Sync
	}
	go t.read(ch)
	go t.write()
	return t
}

// read ends when the subscription closes or stop asks; on stop it first takes what the
// subscription already holds, bounded so a busy publisher cannot hold shutdown.
func (t *tracer) read(ch <-chan core.Event) {
	defer close(t.readerDone)
	for {
		select {
		case <-t.quit:
			for range 2 * traceQueue {
				select {
				case ev, ok := <-ch:
					if !ok {
						return
					}
					t.add(ev)
				default:
					return
				}
			}
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			t.add(ev)
		}
	}
}

func (t *tracer) add(ev core.Event) {
	rec, keep := traceOf(ev)
	if !keep {
		return
	}
	t.mu.Lock()
	if t.failed || len(t.queue) >= traceQueue {
		t.dropped++
	} else {
		t.queue = append(t.queue, rec)
	}
	t.mu.Unlock()
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// write ends after the reader: its last pass takes everything the reader queued. After a write
// error it stops writing but keeps counting what it could not write, for the error stop returns.
func (t *tracer) write() {
	defer close(t.done)
	w := bufio.NewWriter(t.f)
	var werr error
	lost := 0
	for last := false; !last; {
		select {
		case <-t.wake:
		case <-t.readerDone:
			last = true
		}
		t.mu.Lock()
		q, dropped := t.queue, t.dropped
		t.queue, t.dropped = nil, 0
		t.mu.Unlock()
		switch {
		case werr != nil:
			lost += len(q) + dropped
		case len(q) > 0 || dropped > 0:
			if err := t.writeBatch(w, q, dropped); err != nil {
				werr = err
				lost += len(q) + dropped
				t.mu.Lock()
				t.failed = true
				t.mu.Unlock()
				slog.Error("trace", "err", err)
			}
		}
	}
	if werr != nil {
		werr = fmt.Errorf("%w (%d records not written)", werr, lost)
	} else if err := t.sync(); err != nil {
		werr = fmt.Errorf("sync trace: %w", err)
	}
	if err := t.f.Close(); err != nil {
		werr = errors.Join(werr, fmt.Errorf("close trace: %w", err))
	}
	t.err = werr
}

// writeBatch writes one line per record and flushes, so a killed daemon loses at most what was
// still queued. A record that cannot be encoded counts as dropped rather than ending the trace.
func (t *tracer) writeBatch(w *bufio.Writer, recs []traceRecord, dropped int) error {
	var lines []byte
	for _, r := range recs {
		b, err := json.Marshal(r)
		if err != nil {
			dropped++
			continue
		}
		lines = append(append(lines, b...), '\n')
	}
	// Records are dropped once the queue is full, so they came after the ones queued: the marker
	// follows them.
	if dropped > 0 {
		b, err := json.Marshal(traceRecord{Kind: traceDropped, At: time.Now(), Dropped: dropped})
		if err != nil {
			return fmt.Errorf("encode trace: %w", err)
		}
		lines = append(append(lines, b...), '\n')
	}
	if _, err := w.Write(lines); err != nil {
		return fmt.Errorf("write trace: %w", err)
	}
	if err := w.Flush(); err != nil {
		return fmt.Errorf("write trace: %w", err)
	}
	return nil
}

// stop takes what the subscription holds, unsubscribes, and waits at most t.timeout for the file
// to be written and closed. A writer stuck in the file system is left behind (the daemon is
// exiting) and reported. Calls after the first return the same result.
func (t *tracer) stop() error {
	t.stopOnce.Do(func() {
		close(t.quit)
		<-t.readerDone // bounded: read only takes what is already buffered
		t.unsub()
		timer := time.NewTimer(t.timeout)
		defer timer.Stop()
		select {
		case <-t.done:
			t.stopErr = t.err
		case <-timer.C:
			t.stopErr = fmt.Errorf("trace: the last records were not written within %s", t.timeout)
		}
	})
	return t.stopErr
}

// traceDropped marks records lost because the disk fell traceQueue records behind.
const traceDropped = "trace_dropped"

// traceRecord is the whole of what a trace line may hold. traceOf fills it from an allowlist;
// nothing from core.Event is marshaled directly, so a new Event field never leaks. Every string
// is a fixed name, a known enum value, or a fazai identifier that passed traceToken.
type traceRecord struct {
	Kind         string    `json:"kind"`
	At           time.Time `json:"at"`
	Conversation string    `json:"conversation,omitempty"`
	Turn         int       `json:"turn,omitempty"`

	State     string         `json:"state,omitempty"`
	TextRunes int            `json:"text_runes,omitempty"` // size of a transcript or reply, never its words
	Step      *traceStep     `json:"step,omitempty"`
	Approval  *traceApproval `json:"approval,omitempty"`
	Usage     *traceUsage    `json:"usage,omitempty"`
	Health    *traceHealth   `json:"health,omitempty"`
	Models    *traceModels   `json:"models,omitempty"`
	Dropped   int            `json:"dropped,omitempty"`
}

// traceStep leaves out Title (it quotes screen text and typed text), Detail (the exact command or
// text), Error (tool output) and Target.
type traceStep struct {
	ID         string    `json:"id,omitempty"`
	Tool       string    `json:"tool,omitempty"`
	Status     string    `json:"status,omitempty"`
	Failed     bool      `json:"failed,omitempty"`
	Start      time.Time `json:"start,omitzero"`
	End        time.Time `json:"end,omitzero"`
	DurationMS int64     `json:"duration_ms,omitempty"`
}

// traceApproval leaves out Title, Detail and Risk: they spell out the command or message.
type traceApproval struct {
	ID      string    `json:"id,omitempty"`
	StepID  string    `json:"step_id,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	Allowed *bool     `json:"allowed,omitempty"`
	Expired bool      `json:"expired,omitempty"`
}

type traceUsage struct {
	DurationMS int64   `json:"duration_ms"`
	Steps      int     `json:"steps"`
	CostUSD    float64 `json:"cost_usd,omitempty"`
	Cancelled  bool    `json:"cancelled,omitempty"`
}

// traceHealth keeps only which checks pass: the messages can name paths and accounts.
type traceHealth struct {
	Agent    bool `json:"agent_ok"`
	Hex      bool `json:"hex_ok"`
	Takeover bool `json:"takeover_ok"`
	Input    bool `json:"input_ok"`
	Capture  bool `json:"capture_ok"`
	A11y     bool `json:"a11y_ok"`
	Browser  bool `json:"browser_ok"`
}

type traceModels struct {
	Agent  string `json:"agent,omitempty"`
	Count  int    `json:"count"`
	Failed bool   `json:"failed,omitempty"`
}

// traceOf maps an event to its record. Only the kinds listed are kept: microphone levels,
// partial transcripts and reply deltas are noise for timing (the final message follows), and a
// kind added later stays out until it is reviewed here.
func traceOf(ev core.Event) (traceRecord, bool) {
	r := traceRecord{At: ev.At, Conversation: traceToken(ev.Conversation), Turn: ev.Turn}
	switch ev.Kind {
	case core.EvState:
		// Event.Text is an optional reason in plain words, possibly an error body: left out.
		r.State = traceEnum(string(ev.State), string(core.StateIdle), string(core.StateListening),
			string(core.StateTranscribing), string(core.StateThinking), string(core.StateActing),
			string(core.StateWaiting), string(core.StatePaused), string(core.StateDone), string(core.StateError))
	case core.EvUserMessage, core.EvAssistantMessage:
		r.TextRunes = utf8.RuneCountInString(ev.Text)
	case core.EvStepStarted, core.EvStepFinished:
		if s := ev.Step; s != nil {
			r.Step = &traceStep{
				ID:     traceToken(s.ID),
				Tool:   traceToken(s.Tool),
				Status: traceEnum(string(s.Status), string(core.StepRunning), string(core.StepOK), string(core.StepFailed), string(core.StepDenied)),
				Failed: s.Error != "",
				Start:  s.Start,
				End:    s.End,
			}
			if !s.Start.IsZero() && !s.End.IsZero() {
				r.Step.DurationMS = s.End.Sub(s.Start).Milliseconds()
			}
		}
	case core.EvApprovalRequested, core.EvApprovalResolved:
		if a := ev.Approval; a != nil {
			r.Approval = &traceApproval{ID: traceToken(a.ID), StepID: traceToken(a.StepID), Expires: a.Expires, Expired: a.Outcome == core.ApprovalExpired}
			if a.Outcome != core.ApprovalPending {
				allowed := a.Outcome == core.ApprovalAllowed
				r.Approval.Allowed = &allowed
			}
		}
	case core.EvTurnDone:
		if u := ev.Usage; u != nil {
			// Usage.Model is whatever the agent CLI reported, an arbitrary string: left out.
			r.Usage = &traceUsage{DurationMS: u.Duration.Milliseconds(), Steps: u.Steps, CostUSD: u.CostUSD, Cancelled: u.Cancelled}
		}
	case core.EvHealth:
		if h := ev.Health; h != nil {
			r.Health = &traceHealth{Agent: h.Claude == "", Hex: h.Hex == "", Takeover: h.Takeover == "",
				Input: h.Input == "", Capture: h.Capture == "", A11y: h.A11y == "", Browser: h.Browser == ""}
		}
	case core.EvModels:
		if m := ev.Models; m != nil {
			r.Models = &traceModels{Agent: traceAgent(m.Agent), Count: len(m.Models), Failed: m.Err != ""}
		}
	case core.EvNotice, core.EvError, core.EvConversationReset, core.EvSettings:
		// Notice and error text is an error body and settings are read elsewhere: kind and time
		// only.
	default:
		return traceRecord{}, false
	}
	r.Kind = string(ev.Kind)
	return r, true
}

func traceAgent(k core.AgentKind) string {
	return traceEnum(string(k), string(core.AgentClaude), string(core.AgentCodex), string(core.AgentOpenCode))
}

// traceEnum keeps v when it is one of the known values; anything else (empty stays empty) is
// recorded as "other".
func traceEnum(v string, known ...string) string {
	if v == "" {
		return ""
	}
	for _, k := range known {
		if v == k {
			return v
		}
	}
	return "other"
}

// traceTokenMax bounds an identifier kept in a trace.
const traceTokenMax = 128

// traceToken keeps the identifiers fazai generates (conversation, step and approval ids, tool
// names) only when they look like identifiers: short, ASCII letters, digits and . _ - + [ ].
// Anything else, which might be text, a path, a URL or an address, is recorded as "redacted".
func traceToken(s string) string {
	if s == "" {
		return ""
	}
	if len(s) > traceTokenMax {
		return "redacted"
	}
	for i := range len(s) {
		c := s[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		switch c {
		case '.', '_', '-', '+', '[', ']':
			ok = true
		}
		if !ok {
			return "redacted"
		}
	}
	return s
}
