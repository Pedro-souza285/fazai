package hexapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Partial is a live speech-to-text update from Hex's partials SSE stream.
type Partial struct {
	Stable    string `json:"stable"`
	Tentative string `json:"tentative"`
}

// Level is a live microphone level update from Hex's levels SSE stream. A level Hex leaves out or
// sends as null is negative infinity: silence, not full loudness.
type Level struct {
	RMSDB  float64 `json:"rmsDb"`
	PeakDB float64 `json:"peakDb"`
}

// Result is the final transcript returned by Hex when a dictation finishes.
type Result struct {
	Transcript string `json:"transcript"`
	DurationMS int64  `json:"durationMs"`
}

type dictationState int

const (
	dictActive dictationState = iota
	dictFinishing
	dictFinished
	dictCanceling
	dictCanceled
)

// Dictation represents one active Hex dictation lease.
// It maintains a context-bound heartbeat loop and owns the private dictation ownership token.
type Dictation struct {
	client     *Client
	ep         endpoint
	id         string
	ownerToken string
	sampleRate int

	startCtx     context.Context
	hbCancel     context.CancelFunc
	hbDone       chan struct{}
	hbErrCh      chan error
	streamCtx    context.Context
	streamCancel context.CancelFunc

	mu               sync.Mutex
	state            dictationState
	hbErr            error
	termDone         chan struct{}
	termCancel       context.CancelFunc
	canceledByCaller bool
	finishRes        Result
	finishErr        error
	cancelErr        error
}

func newDictation(c *Client, ep endpoint, id, ownerToken string, sampleRate int, lifeCtx context.Context) *Dictation {
	hbCtx, hbCancel := context.WithCancel(lifeCtx)
	streamCtx, streamCancel := context.WithCancel(lifeCtx)

	d := &Dictation{
		client:       c,
		ep:           ep,
		id:           id,
		ownerToken:   ownerToken,
		sampleRate:   sampleRate,
		startCtx:     lifeCtx,
		hbCancel:     hbCancel,
		hbDone:       make(chan struct{}),
		hbErrCh:      make(chan error, 1),
		streamCtx:    streamCtx,
		streamCancel: streamCancel,
		state:        dictActive,
	}
	go d.heartbeatLoop(hbCtx)
	return d
}

// ID returns the Hex dictation identifier.
func (d *Dictation) ID() string {
	return d.id
}

// SampleRate returns the audio sample rate reported by Hex when starting the dictation.
func (d *Dictation) SampleRate() int {
	return d.sampleRate
}

// HeartbeatErr returns a channel that yields the first heartbeat failure (if any) and closes
// when the heartbeat loop stops.
func (d *Dictation) HeartbeatErr() <-chan error {
	return d.hbErrCh
}

// Err returns the heartbeat failure that terminated the lease, or nil if none occurred.
func (d *Dictation) Err() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.hbErr
}

// Partials consumes Hex's GET /dictations/{id}/partials SSE stream until the stream ends
// cleanly (EOF at an event boundary or explicit end/done/closed/complete event), the
// dictation finishes or cancels, ctx is cancelled, or an error occurs (including truncated
// mid-event EOF wrapped as io.ErrUnexpectedEOF).
func (d *Dictation) Partials(ctx context.Context, fn func(Partial)) error {
	return d.consumeSSE(ctx, "partials", "partials stream", func(data string) error {
		var p Partial
		if err := json.Unmarshal([]byte(data), &p); err != nil {
			return fmt.Errorf("partials stream: decode JSON: %s", sanitizeDetail(err.Error(), d.ep.token, d.ownerToken))
		}
		if fn != nil {
			fn(p)
		}
		return nil
	})
}

// Levels consumes Hex's GET /dictations/{id}/levels SSE stream until the stream ends
// cleanly (EOF at an event boundary or explicit end/done/closed/complete event), the
// dictation finishes or cancels, ctx is cancelled, or an error occurs (including truncated
// mid-event EOF wrapped as io.ErrUnexpectedEOF).
func (d *Dictation) Levels(ctx context.Context, fn func(Level)) error {
	return d.consumeSSE(ctx, "levels", "levels stream", func(data string) error {
		lv := Level{RMSDB: math.Inf(-1), PeakDB: math.Inf(-1)}
		if err := json.Unmarshal([]byte(data), &lv); err != nil {
			return fmt.Errorf("levels stream: decode JSON: %s", sanitizeDetail(err.Error(), d.ep.token, d.ownerToken))
		}
		if fn != nil {
			fn(lv)
		}
		return nil
	})
}

func (d *Dictation) consumeSSE(ctx context.Context, suffix, op string, onData func(string) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.streamCtx.Err() != nil {
		return d.streamStoppedError(ctx)
	}

	reqCtx, reqCancel := context.WithCancel(ctx)
	defer reqCancel()
	stopLink := context.AfterFunc(d.streamCtx, reqCancel)
	defer stopLink()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, dictationURL(d.ep, d.id, suffix), nil)
	if err != nil {
		return fmt.Errorf("%s: build request: %s", op, sanitizeDetail(err.Error(), d.ep.token, d.ownerToken))
	}
	req.Header.Set("Authorization", "Bearer "+d.ep.token)
	req.Header.Set("X-Hex-Dictation-Token", d.ownerToken)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")

	resp, err := d.client.httpClient.Do(req)
	if err != nil {
		if reqCtx.Err() != nil {
			return d.streamStoppedError(ctx)
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return fmt.Errorf("%s: response headers timed out: %w", op, context.DeadlineExceeded)
		}
		if isDialError(err) {
			return fmt.Errorf("%s: %w", op, ErrNotRunning)
		}
		return fmt.Errorf("%s: %s", op, sanitizeDetail(err.Error(), d.ep.token, d.ownerToken))
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		return classifyHTTPError(op, resp.StatusCode, body, d.ep.token, d.ownerToken)
	}

	reader := newSSEReader(resp.Body)
	for {
		ev, err := reader.Next()
		if err != nil {
			if reqCtx.Err() != nil {
				return d.streamStoppedError(ctx)
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			if errors.Is(err, io.ErrUnexpectedEOF) {
				return fmt.Errorf("%s: stream ended unexpectedly: %w", op, io.ErrUnexpectedEOF)
			}
			return fmt.Errorf("%s: read SSE: %s", op, sanitizeDetail(err.Error(), d.ep.token, d.ownerToken))
		}

		evType := strings.ToLower(strings.TrimSpace(ev.Type))
		switch evType {
		case "end", "done", "closed", "complete":
			return nil
		case "error":
			code, msg := parseErrorBody([]byte(ev.Data))
			detail := msg
			if detail == "" {
				detail = code
			}
			if detail == "" {
				detail = ev.Data
			}
			detail = sanitizeDetail(detail, d.ep.token, d.ownerToken)
			if detail == "" {
				return fmt.Errorf("%s: Hex reported a stream error", op)
			}
			return fmt.Errorf("%s: Hex reported an error: %s", op, detail)
		default:
			if strings.TrimSpace(ev.Data) == "" {
				continue
			}
			if err := onData(ev.Data); err != nil {
				return err
			}
		}
	}
}

func (d *Dictation) streamStoppedError(callerCtx context.Context) error {
	if err := callerCtx.Err(); err != nil {
		return err
	}
	if err := d.Err(); err != nil {
		return err
	}
	if d.isTerminatingOrDone() {
		return nil
	}
	if err := d.startCtx.Err(); err != nil {
		return err
	}
	return nil
}

func (d *Dictation) isTerminatingOrDone() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state != dictActive
}

func (d *Dictation) heartbeatLoop(ctx context.Context) {
	defer close(d.hbDone)
	defer close(d.hbErrCh)

	ticker := time.NewTicker(d.client.heartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			err := d.client.doJSON(
				ctx,
				"dictation heartbeat",
				http.MethodPost,
				dictationURL(d.ep, d.id, "heartbeat"),
				d.ep.token,
				d.ownerToken,
				nil,
				nil,
			)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				d.mu.Lock()
				d.hbErr = err
				d.mu.Unlock()
				select {
				case d.hbErrCh <- err:
				default:
				}
				// Stop active SSE streams so callers do not hang on a dead lease.
				d.streamCancel()
				return
			}
		}
	}
}

// stopBackground cancels streams and the heartbeat loop, and waits until the heartbeat
// goroutine has exited so no heartbeat can fire during or after finish/cancel.
func (d *Dictation) stopBackground() {
	d.hbCancel()
	d.streamCancel()
	<-d.hbDone
}

// Finish stops heartbeats and streams, finalizes the dictation on Hex, and returns the
// final transcript and duration. Repeated calls are idempotent and return the same outcome.
func (d *Dictation) Finish(ctx context.Context) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	d.mu.Lock()
	switch d.state {
	case dictFinished:
		res, err := d.finishRes, d.finishErr
		d.mu.Unlock()
		return res, err
	case dictCanceled:
		d.mu.Unlock()
		return Result{}, ErrCanceled
	case dictFinishing:
		done := d.termDone
		d.mu.Unlock()
		select {
		case <-done:
			d.mu.Lock()
			res, err := d.finishRes, d.finishErr
			d.mu.Unlock()
			return res, err
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
	case dictCanceling:
		done := d.termDone
		d.mu.Unlock()
		select {
		case <-done:
			return Result{}, ErrCanceled
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
	}

	reqCtx, reqCancel := context.WithCancel(ctx)
	done := make(chan struct{})
	d.state = dictFinishing
	d.termDone = done
	d.termCancel = reqCancel
	d.mu.Unlock()

	defer reqCancel()

	// Guarantee heartbeat has stopped before sending POST /finish.
	d.stopBackground()

	var raw struct {
		Transcript *string `json:"transcript"`
		DurationMS *int64  `json:"durationMs"`
	}
	err := d.client.doJSONWith(
		reqCtx,
		d.client.finishTimeout,
		d.client.finishHTTPClient,
		"finish dictation",
		http.MethodPost,
		dictationURL(d.ep, d.id, "finish"),
		d.ep.token,
		d.ownerToken,
		nil,
		&raw,
	)

	var res Result
	if err == nil {
		if raw.Transcript == nil || raw.DurationMS == nil || *raw.DurationMS < 0 {
			err = errors.New("finish dictation: Hex returned incomplete finish response")
		} else {
			res = Result{
				Transcript: *raw.Transcript,
				DurationMS: *raw.DurationMS,
			}
		}
	}

	var cleanupErr error
	if err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrNotRunning) && !errors.Is(err, ErrCanceled) {
		// Release the dictation lease on Hex if finish failed (e.g. cancelled/timed out/5xx).
		// A lease Hex already reports gone or cancelled has nothing left to release.
		cleanupErr = d.client.sendBestEffortCancel(d.ep, d.id, d.ownerToken)
	}

	d.mu.Lock()
	if d.canceledByCaller {
		// Cancel won before Finish committed locally: discard any transcript and report ErrCanceled.
		res = Result{}
		err = ErrCanceled
		d.finishRes = Result{}
		d.finishErr = ErrCanceled
		d.cancelErr = cleanupErr
		d.state = dictCanceled
	} else {
		d.finishRes = res
		d.finishErr = err
		d.cancelErr = cleanupErr
		d.state = dictFinished
	}
	d.termCancel = nil
	close(done)
	d.mu.Unlock()

	return res, err
}

// Cancel stops heartbeats and streams and discards the dictation on Hex using ctx as an
// independent bounded request context (falling back to CleanupTimeout if ctx already ended).
// Repeated calls never send duplicate terminal requests and preserve any prior cancel error.
func (d *Dictation) Cancel(ctx context.Context) error {
	d.mu.Lock()
	switch d.state {
	case dictFinished, dictCanceled:
		err := d.cancelErr
		d.mu.Unlock()
		return err
	case dictCanceling:
		done := d.termDone
		d.mu.Unlock()
		if ctx == nil {
			<-done
			d.mu.Lock()
			err := d.cancelErr
			d.mu.Unlock()
			return err
		}
		select {
		case <-done:
			d.mu.Lock()
			err := d.cancelErr
			d.mu.Unlock()
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	case dictFinishing:
		// Interrupt an in-flight Finish so it aborts (or discards an uncommitted result)
		// and settles cleanup before returning.
		d.canceledByCaller = true
		if d.termCancel != nil {
			d.termCancel()
		}
		done := d.termDone
		d.mu.Unlock()
		if ctx == nil {
			<-done
			d.mu.Lock()
			err := d.cancelErr
			d.mu.Unlock()
			return err
		}
		select {
		case <-done:
			d.mu.Lock()
			err := d.cancelErr
			d.mu.Unlock()
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	done := make(chan struct{})
	d.state = dictCanceling
	d.termDone = done
	d.mu.Unlock()

	// Guarantee heartbeat has stopped before sending POST /cancel.
	d.stopBackground()

	reqCtx := ctx
	var cancelCleanup context.CancelFunc
	if reqCtx == nil || reqCtx.Err() != nil {
		// Caller's context already ended; still attempt bounded cleanup on Hex.
		reqCtx, cancelCleanup = context.WithTimeout(context.Background(), d.client.cleanupTimeout)
		defer cancelCleanup()
	}

	err := d.client.doJSON(
		reqCtx,
		"cancel dictation",
		http.MethodPost,
		dictationURL(d.ep, d.id, "cancel"),
		d.ep.token,
		d.ownerToken,
		nil,
		nil,
	)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrCanceled) {
		// Already finished, canceled, or expired on Hex (dictation-not-active). A cancel Hex
		// refuses because it is still finishing (dictation-finishing) is surfaced, not forced.
		err = nil
	}

	d.mu.Lock()
	d.cancelErr = err
	d.state = dictCanceled
	close(done)
	d.mu.Unlock()

	return err
}
