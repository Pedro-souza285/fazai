package hexapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFinishTimeoutDefaultsAndOverrides(t *testing.T) {
	headerTimeout := func(t *testing.T, hc *http.Client) time.Duration {
		t.Helper()
		tr, ok := hc.Transport.(*http.Transport)
		if !ok {
			t.Fatalf("expected *http.Transport, got %T", hc.Transport)
		}
		return tr.ResponseHeaderTimeout
	}

	t.Run("defaults: 125s for finish, 5s for everything else", func(t *testing.T) {
		c := New(Options{})
		if c.finishTimeout != 125*time.Second || defaultFinishTimeout != 125*time.Second {
			t.Fatalf("finishTimeout = %v, want 125s", c.finishTimeout)
		}
		if c.requestTimeout != 5*time.Second {
			t.Fatalf("requestTimeout = %v, want 5s", c.requestTimeout)
		}
		if got := headerTimeout(t, c.finishHTTPClient); got != 125*time.Second {
			t.Fatalf("finish header timeout = %v, want 125s", got)
		}
		if got := headerTimeout(t, c.httpClient); got != 5*time.Second {
			t.Fatalf("ordinary header timeout = %v, want 5s", got)
		}
		if c.finishHTTPClient == c.httpClient {
			t.Fatalf("finish must not share the short-timeout client")
		}
	})

	t.Run("explicit FinishTimeout wins", func(t *testing.T) {
		c := New(Options{RequestTimeout: 50 * time.Millisecond, FinishTimeout: 3 * time.Second})
		if c.finishTimeout != 3*time.Second || c.requestTimeout != 50*time.Millisecond {
			t.Fatalf("finish=%v request=%v", c.finishTimeout, c.requestTimeout)
		}
		if got := headerTimeout(t, c.finishHTTPClient); got != 3*time.Second {
			t.Fatalf("finish header timeout = %v, want 3s", got)
		}
		if got := headerTimeout(t, c.httpClient); got != 50*time.Millisecond {
			t.Fatalf("ordinary header timeout = %v, want 50ms", got)
		}
	})

	t.Run("explicit RequestTimeout alone keeps finish on the same bound", func(t *testing.T) {
		c := New(Options{RequestTimeout: 750 * time.Millisecond})
		if c.finishTimeout != 750*time.Millisecond || c.requestTimeout != 750*time.Millisecond {
			t.Fatalf("finish=%v request=%v, want both 750ms", c.finishTimeout, c.requestTimeout)
		}
		if got := headerTimeout(t, c.finishHTTPClient); got != 750*time.Millisecond {
			t.Fatalf("finish header timeout = %v, want 750ms", got)
		}
		if got := headerTimeout(t, c.httpClient); got != 750*time.Millisecond {
			t.Fatalf("ordinary header timeout = %v, want 750ms", got)
		}
	})

	t.Run("caller client is cloned for finish with explicit FinishTimeout, never mutated", func(t *testing.T) {
		tr := &http.Transport{ResponseHeaderTimeout: time.Second}
		hc := &http.Client{Transport: tr}
		c := New(Options{HTTPClient: hc, FinishTimeout: 9 * time.Second})
		if c.httpClient != hc || hc.Transport != http.RoundTripper(tr) || tr.ResponseHeaderTimeout != time.Second {
			t.Fatalf("caller client was replaced or mutated")
		}
		if c.finishHTTPClient == hc || headerTimeout(t, c.finishHTTPClient) != 9*time.Second {
			t.Fatalf("finish client not cloned with a 9s header timeout")
		}
	})

	t.Run("caller client with short header timeout clones with default 125s, never mutated", func(t *testing.T) {
		tr := &http.Transport{ResponseHeaderTimeout: 2 * time.Second}
		hc := &http.Client{Transport: tr}
		c := New(Options{HTTPClient: hc})
		if c.httpClient != hc || hc.Transport != http.RoundTripper(tr) || tr.ResponseHeaderTimeout != 2*time.Second {
			t.Fatalf("caller client was replaced or mutated")
		}
		if c.finishHTTPClient == hc || headerTimeout(t, c.finishHTTPClient) != 125*time.Second {
			t.Fatalf("finish client not cloned with a 125s header timeout")
		}
	})

	t.Run("caller client with nil, zero, or longer header timeout is used as is", func(t *testing.T) {
		nilTransport := &http.Client{}
		if c := New(Options{HTTPClient: nilTransport}); c.finishHTTPClient != nilTransport || nilTransport.Transport != nil {
			t.Fatalf("nil-transport client must be used unchanged")
		}

		var typedNil *http.Transport
		typedNilClient := &http.Client{Transport: typedNil}
		if c := New(Options{HTTPClient: typedNilClient}); c.finishHTTPClient != typedNilClient {
			t.Fatalf("typed-nil transport client must be used unchanged")
		}

		zeroHeader := &http.Transport{ResponseHeaderTimeout: 0}
		zeroClient := &http.Client{Transport: zeroHeader}
		if c := New(Options{HTTPClient: zeroClient}); c.finishHTTPClient != zeroClient || zeroHeader.ResponseHeaderTimeout != 0 {
			t.Fatalf("zero ResponseHeaderTimeout transport must be used unchanged")
		}

		longerHeader := &http.Transport{ResponseHeaderTimeout: 20 * time.Second}
		longerClient := &http.Client{Transport: longerHeader}
		if c := New(Options{HTTPClient: longerClient, FinishTimeout: 9 * time.Second}); c.finishHTTPClient != longerClient || longerHeader.ResponseHeaderTimeout != 20*time.Second {
			t.Fatalf("longer ResponseHeaderTimeout transport must be used unchanged")
		}
	})

	t.Run("custom round tripper is used as is", func(t *testing.T) {
		hc := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("unused") })}
		c := New(Options{HTTPClient: hc})
		if c.finishHTTPClient != hc {
			t.Fatalf("a non-*http.Transport client must be used unchanged")
		}
	})
}

// Hex may take up to 120s to finalize, so Finish must outlast the 5s RPC bound; every other
// request, here start, keeps the short bound. Scaled down: 100ms vs a 300ms-late answer.
func TestFinishOutlastsRequestTimeoutWhileOtherRPCsDoNot(t *testing.T) {
	newDelayedServer := func(t *testing.T, startDelay *atomic.Int64) *httptest.Server {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/dictations":
				if delay := time.Duration(startDelay.Load()); delay > 0 {
					select {
					case <-time.After(delay):
					case <-r.Context().Done():
						return
					}
				}
				_, _ = io.WriteString(w, `{"id":7,"ownerToken":"hex_owner","sampleRate":16000}`)
			case strings.HasSuffix(r.URL.Path, "/finish"):
				select {
				case <-time.After(300 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
				_, _ = io.WriteString(w, `{"transcript":"late but fine","durationMs":300}`)
			default:
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		t.Cleanup(srv.Close)
		return srv
	}

	t.Run("default client with tuned RequestTimeout and FinishTimeout", func(t *testing.T) {
		var startDelay atomic.Int64
		srv := newDelayedServer(t, &startDelay)

		c := New(Options{
			DiscoveryPath:     writeServerDiscovery(t, t.TempDir(), srv, "api-token"),
			RequestTimeout:    100 * time.Millisecond,
			FinishTimeout:     5 * time.Second,
			HeartbeatInterval: time.Hour,
			DisableAutoStart:  true,
		})

		d, err := c.Start(context.Background(), "")
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = d.Cancel(context.Background()) }()

		res, err := d.Finish(context.Background())
		if err != nil {
			t.Fatalf("a Finish answered after RequestTimeout must still succeed: %v", err)
		}
		if res.Transcript != "late but fine" || res.DurationMS != 300 {
			t.Fatalf("result = %+v", res)
		}

		startDelay.Store(int64(700 * time.Millisecond))
		began := time.Now()
		d2, err := c.Start(context.Background(), "")
		if d2 != nil {
			defer func() { _ = d2.Cancel(context.Background()) }()
		}
		if err == nil || d2 != nil {
			t.Fatalf("a slow start must still time out at RequestTimeout, got (%v, %v)", d2, err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected a deadline error, got %v", err)
		}
		if elapsed := time.Since(began); elapsed > 550*time.Millisecond {
			t.Fatalf("start waited %v; the ordinary RPC bound must stay short", elapsed)
		}
	})

	t.Run("injected client with short ResponseHeaderTimeout stays unmodified", func(t *testing.T) {
		var startDelay atomic.Int64
		srv := newDelayedServer(t, &startDelay)

		tr := &http.Transport{ResponseHeaderTimeout: 100 * time.Millisecond}
		hc := &http.Client{Transport: tr}
		c := New(Options{
			DiscoveryPath:     writeServerDiscovery(t, t.TempDir(), srv, "api-token"),
			HTTPClient:        hc,
			FinishTimeout:     5 * time.Second,
			HeartbeatInterval: time.Hour,
			DisableAutoStart:  true,
		})

		d, err := c.Start(context.Background(), "")
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = d.Cancel(context.Background()) }()

		res, err := d.Finish(context.Background())
		if err != nil {
			t.Fatalf("a Finish past injected ResponseHeaderTimeout must still succeed: %v", err)
		}
		if res.Transcript != "late but fine" || res.DurationMS != 300 {
			t.Fatalf("result = %+v", res)
		}
		if hc.Transport != http.RoundTripper(tr) || tr.ResponseHeaderTimeout != 100*time.Millisecond {
			t.Fatalf("injected client or transport was mutated: header timeout = %v", tr.ResponseHeaderTimeout)
		}

		startDelay.Store(int64(700 * time.Millisecond))
		began := time.Now()
		d2, err := c.Start(context.Background(), "")
		if d2 != nil {
			defer func() { _ = d2.Cancel(context.Background()) }()
		}
		if err == nil || d2 != nil {
			t.Fatalf("a slow start must still fail at the injected header timeout, got (%v, %v)", d2, err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected a deadline error, got %v", err)
		}
		if elapsed := time.Since(began); elapsed > 550*time.Millisecond {
			t.Fatalf("start waited %v; injected transport header bound must remain 100ms", elapsed)
		}
	})
}

func TestFinishTimeoutBoundsFinish(t *testing.T) {
	var cancels atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/dictations":
			_, _ = io.WriteString(w, `{"id":7,"ownerToken":"hex_owner","sampleRate":16000}`)
		case strings.HasSuffix(r.URL.Path, "/finish"):
			select {
			case <-time.After(700 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, `{"transcript":"too late","durationMs":1}`)
		case strings.HasSuffix(r.URL.Path, "/cancel"):
			cancels.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	c := New(Options{
		DiscoveryPath:     writeServerDiscovery(t, t.TempDir(), srv, "api-token"),
		FinishTimeout:     100 * time.Millisecond,
		HeartbeatInterval: time.Hour,
		DisableAutoStart:  true,
	})
	d, err := c.Start(context.Background(), "")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = d.Cancel(context.Background()) }()

	began := time.Now()
	if _, err := d.Finish(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline error from a Finish past FinishTimeout, got %v", err)
	}
	if elapsed := time.Since(began); elapsed > 550*time.Millisecond {
		t.Fatalf("Finish waited %v past its 100ms bound", elapsed)
	}
	// The timed-out lease is released on its own independent bounded request.
	if cancels.Load() != 1 {
		t.Fatalf("expected one cleanup cancel after a timed-out Finish, got %d", cancels.Load())
	}
}

func TestCanceledFinishSendsPromptIndependentCancel(t *testing.T) {
	t.Run("caller canceling Finish sends independent /cancel promptly and treats gone/cancelled idempotently", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			cancelStatus int
			cancelBody   string
		}{
			{"204 no content", http.StatusNoContent, ""},
			{"409 dictation-not-active", http.StatusConflict, `{"code":"dictation-not-active"}`},
			{"409 cancelled", http.StatusConflict, `{"code":"cancelled"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				finishEntered := make(chan struct{}, 1)
				cancelGotOwner := make(chan string, 1)
				var cancels atomic.Int32

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					switch {
					case r.Method == http.MethodPost && r.URL.Path == "/dictations":
						w.WriteHeader(http.StatusCreated)
						_, _ = io.WriteString(w, `{"id":11,"ownerToken":"hex_owner_11","sampleRate":16000}`)
					case strings.HasSuffix(r.URL.Path, "/finish"):
						select {
						case finishEntered <- struct{}{}:
						default:
						}
						<-r.Context().Done()
					case strings.HasSuffix(r.URL.Path, "/cancel"):
						cancels.Add(1)
						select {
						case cancelGotOwner <- r.Header.Get("X-Hex-Dictation-Token"):
						default:
						}
						w.WriteHeader(tc.cancelStatus)
						_, _ = io.WriteString(w, tc.cancelBody)
					default:
						w.WriteHeader(http.StatusNoContent)
					}
				}))
				defer srv.Close()

				c := New(Options{
					DiscoveryPath:     writeServerDiscovery(t, t.TempDir(), srv, "api-token"),
					FinishTimeout:     30 * time.Second,
					CleanupTimeout:    2 * time.Second,
					HeartbeatInterval: time.Hour,
					DisableAutoStart:  true,
				})
				d, err := c.Start(context.Background(), "")
				if err != nil {
					t.Fatalf("Start: %v", err)
				}
				defer func() { _ = d.Cancel(context.Background()) }()

				finCtx, finCancel := context.WithCancel(context.Background())
				defer finCancel()
				errCh := make(chan error, 1)
				go func() {
					_, err := d.Finish(finCtx)
					errCh <- err
				}()

				select {
				case <-finishEntered:
				case <-time.After(2 * time.Second):
					t.Fatalf("timed out waiting for POST /finish")
				}

				cancelAt := time.Now()
				finCancel()

				select {
				case err := <-errCh:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("expected context.Canceled from canceled Finish, got %v", err)
					}
				case <-time.After(2 * time.Second):
					t.Fatalf("canceled Finish did not abort promptly")
				}
				if elapsed := time.Since(cancelAt); elapsed > 2*time.Second {
					t.Fatalf("canceled Finish took %v; must not wait for FinishTimeout", elapsed)
				}
				if cancels.Load() != 1 {
					t.Fatalf("expected one independent /cancel, got %d", cancels.Load())
				}
				select {
				case owner := <-cancelGotOwner:
					if owner != "hex_owner_11" {
						t.Fatalf("cancel owner token = %q, want hex_owner_11", owner)
					}
				default:
					t.Fatalf("expected /cancel to be received")
				}
				// Best-effort cleanup treats 204, dictation-not-active, and cancelled as idempotent nil.
				if err := d.Cancel(context.Background()); err != nil {
					t.Fatalf("expected idempotent nil cleanup error, got %v", err)
				}
			})
		}
	})

	t.Run("stalled /cancel after canceled Finish is bounded by CleanupTimeout, not FinishTimeout", func(t *testing.T) {
		finishEntered := make(chan struct{}, 1)
		cancelEntered := make(chan struct{}, 1)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/dictations":
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `{"id":12,"ownerToken":"hex_owner_12","sampleRate":16000}`)
			case strings.HasSuffix(r.URL.Path, "/finish"):
				select {
				case finishEntered <- struct{}{}:
				default:
				}
				<-r.Context().Done()
			case strings.HasSuffix(r.URL.Path, "/cancel"):
				select {
				case cancelEntered <- struct{}{}:
				default:
				}
				<-r.Context().Done()
			default:
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		defer srv.Close()

		c := New(Options{
			DiscoveryPath:     writeServerDiscovery(t, t.TempDir(), srv, "api-token"),
			FinishTimeout:     30 * time.Second,
			CleanupTimeout:    100 * time.Millisecond,
			HeartbeatInterval: time.Hour,
			DisableAutoStart:  true,
		})
		d, err := c.Start(context.Background(), "")
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = d.Cancel(context.Background()) }()

		finCtx, finCancel := context.WithCancel(context.Background())
		defer finCancel()
		errCh := make(chan error, 1)
		go func() {
			_, err := d.Finish(finCtx)
			errCh <- err
		}()

		select {
		case <-finishEntered:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for POST /finish")
		}

		cancelAt := time.Now()
		finCancel()

		select {
		case err := <-errCh:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled from Finish, got %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("canceled Finish with stalled /cancel did not return promptly")
		}
		if elapsed := time.Since(cancelAt); elapsed > time.Second {
			t.Fatalf("cleanup waited %v; must be bounded by 100ms CleanupTimeout", elapsed)
		}
		select {
		case <-cancelEntered:
		default:
			t.Fatalf("expected /cancel attempt after canceled Finish")
		}
		if err := d.Cancel(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected stored cleanup deadline error, got %v", err)
		}
	})

	t.Run("concurrent Cancel interrupting Finish surfaces dictation-finishing refusal from Hex", func(t *testing.T) {
		finishEntered := make(chan struct{}, 1)
		var cancels atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/dictations":
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `{"id":13,"ownerToken":"hex_owner_13","sampleRate":16000}`)
			case strings.HasSuffix(r.URL.Path, "/finish"):
				select {
				case finishEntered <- struct{}{}:
				default:
				}
				<-r.Context().Done()
			case strings.HasSuffix(r.URL.Path, "/cancel"):
				cancels.Add(1)
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"code":"dictation-finishing"}`)
			default:
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		defer srv.Close()

		c := New(Options{
			DiscoveryPath:     writeServerDiscovery(t, t.TempDir(), srv, "api-token"),
			FinishTimeout:     30 * time.Second,
			CleanupTimeout:    2 * time.Second,
			HeartbeatInterval: time.Hour,
			DisableAutoStart:  true,
		})
		d, err := c.Start(context.Background(), "")
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = d.Cancel(context.Background()) }()

		finishCtx, finishCancel := context.WithCancel(context.Background())
		defer finishCancel()
		finErrCh := make(chan error, 1)
		go func() {
			_, err := d.Finish(finishCtx)
			finErrCh <- err
		}()

		select {
		case <-finishEntered:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for POST /finish")
		}

		cancelAt := time.Now()
		cancelErr := d.Cancel(context.Background())
		var apiErr *APIError
		if !errors.As(cancelErr, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != "dictation-finishing" {
			t.Fatalf("expected 409 dictation-finishing APIError from Cancel, got %v", cancelErr)
		}
		if IsBusy(cancelErr) || errors.Is(cancelErr, ErrNotFound) || errors.Is(cancelErr, ErrCanceled) {
			t.Fatalf("dictation-finishing must not carry busy/not-found/canceled sentinel: %v", cancelErr)
		}
		if elapsed := time.Since(cancelAt); elapsed > 2*time.Second {
			t.Fatalf("Cancel interrupting Finish waited %v", elapsed)
		}

		select {
		case err := <-finErrCh:
			if !errors.Is(err, ErrCanceled) {
				t.Fatalf("expected ErrCanceled from interrupted Finish, got %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("interrupted Finish did not return promptly")
		}

		// Repeated Cancel preserves the refusal without sending another request.
		if err2 := d.Cancel(context.Background()); err2 == nil || err2.Error() != cancelErr.Error() {
			t.Fatalf("repeated Cancel did not preserve refusal: first=%v second=%v", cancelErr, err2)
		}
		if cancels.Load() != 1 {
			t.Fatalf("expected exactly one /cancel, got %d", cancels.Load())
		}
	})
}

// Hex's real error codes (dictation/service.rs, local_api/dictation.rs) classified exactly.
func TestClassifyHexDictationCodes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		want     error // sentinel the error must match
		wantNone bool  // no sentinel at all
		wantCode string
	}{
		{"start while another dictation records", 409, `{"code":"dictation-busy"}`, ErrBusy, false, "dictation-busy"},
		{"heartbeat, finish or cancel on a dead lease", 409, `{"code":"dictation-not-active"}`, ErrNotFound, false, "dictation-not-active"},
		{"409 dictation-not-found", 409, `{"code":"dictation-not-found"}`, ErrNotFound, false, "dictation-not-found"},
		{"finish that lost to a cancel", 409, `{"code":"cancelled"}`, ErrCanceled, false, "cancelled"},
		{"cancel while Hex is finishing", 409, `{"code":"dictation-finishing"}`, nil, true, "dictation-finishing"},
		{"microphone lost during recording", 409, `{"code":"microphone-lost"}`, nil, true, "microphone-lost"},
		{"unknown lease or missing owner token", 404, `{"code":"dictation-not-found"}`, ErrNotFound, false, "dictation-not-found"},
		{"no capture loop", 404, `{"code":"service-capture-unavailable"}`, nil, true, "service-capture-unavailable"},
		{"capture queue full", 503, `{"code":"service-capture-busy"}`, nil, true, "service-capture-busy"},
		{"finish timeout", 504, `{"code":"dictation-timeout"}`, nil, true, "dictation-timeout"},
		{"unknown 409 is not assumed busy", 409, `{"code":"something-new"}`, nil, true, "something-new"},
		{"bearer rejected beats a busy marker", 401, `{"code":"dictation-busy"}`, ErrUnauthorized, false, "dictation-busy"},
		{"bearer rejected beats cancelled", 401, `{"code":"cancelled"}`, ErrUnauthorized, false, "cancelled"},
		{"forbidden beats busy", 403, `{"code":"dictation-busy"}`, ErrUnauthorized, false, "dictation-busy"},
		{"forbidden beats not-active", 403, `{"code":"dictation-not-active"}`, ErrUnauthorized, false, "dictation-not-active"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := classifyHTTPError("op", tc.status, []byte(tc.body), "api", "owner")
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.StatusCode != tc.status || apiErr.Code != tc.wantCode {
				t.Fatalf("got %#v, want status %d code %q", err, tc.status, tc.wantCode)
			}
			if tc.wantNone {
				for _, s := range []error{ErrBusy, ErrNotFound, ErrCanceled, ErrUnauthorized} {
					if errors.Is(err, s) {
						t.Fatalf("unexpected sentinel %v for %s", s, tc.body)
					}
				}
				return
			}
			for _, s := range []error{ErrBusy, ErrNotFound, ErrCanceled, ErrUnauthorized} {
				if errors.Is(err, s) != (s == tc.want) {
					t.Fatalf("errors.Is(err, %v) = %v for %s", s, !(s == tc.want), tc.body)
				}
			}
		})
	}
}

// Drives the lease routes with Hex's real 409s and 404s end to end.
func TestLeaseRoutesWithRealConflictCodes(t *testing.T) {
	type routes struct {
		finishStatus, cancelStatus, hbStatus int
		finishBody, cancelBody, hbBody       string
		hbInterval                           time.Duration
	}
	start := func(t *testing.T, r routes) (*Dictation, *atomic.Int32) {
		t.Helper()
		var cancels atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			_, _ = io.Copy(io.Discard, req.Body)
			switch {
			case req.Method == http.MethodPost && req.URL.Path == "/dictations":
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `{"id":9,"ownerToken":"hex_owner","sampleRate":16000}`)
			case strings.HasSuffix(req.URL.Path, "/finish"):
				w.WriteHeader(r.finishStatus)
				_, _ = io.WriteString(w, r.finishBody)
			case strings.HasSuffix(req.URL.Path, "/cancel"):
				cancels.Add(1)
				status := r.cancelStatus
				if status == 0 {
					status = http.StatusNoContent
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, r.cancelBody)
			case strings.HasSuffix(req.URL.Path, "/heartbeat") && r.hbStatus != 0:
				w.WriteHeader(r.hbStatus)
				_, _ = io.WriteString(w, r.hbBody)
			default:
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		t.Cleanup(srv.Close)
		hbInterval := r.hbInterval
		if hbInterval == 0 {
			hbInterval = time.Hour
		}
		c := New(Options{
			DiscoveryPath:     writeServerDiscovery(t, t.TempDir(), srv, "api-token"),
			HeartbeatInterval: hbInterval,
			DisableAutoStart:  true,
		})
		d, err := c.Start(context.Background(), "")
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = d.Cancel(context.Background()) })
		return d, &cancels
	}

	t.Run("cancel on a lease Hex no longer has is idempotent", func(t *testing.T) {
		d, _ := start(t, routes{cancelStatus: 409, cancelBody: `{"code":"dictation-not-active"}`})
		if err := d.Cancel(context.Background()); err != nil {
			t.Fatalf("Cancel on dictation-not-active must succeed, got %v", err)
		}
	})

	t.Run("cancel on a lease Hex reports cancelled is idempotent", func(t *testing.T) {
		d, _ := start(t, routes{cancelStatus: 409, cancelBody: `{"code":"cancelled"}`})
		if err := d.Cancel(context.Background()); err != nil {
			t.Fatalf("Cancel on cancelled must succeed, got %v", err)
		}
	})

	t.Run("cancel on 404 dictation-not-found is idempotent", func(t *testing.T) {
		d, _ := start(t, routes{cancelStatus: 404, cancelBody: `{"code":"dictation-not-found"}`})
		if err := d.Cancel(context.Background()); err != nil {
			t.Fatalf("Cancel on dictation-not-found must succeed, got %v", err)
		}
	})

	t.Run("cancel while Hex is finishing surfaces the refusal and is not busy", func(t *testing.T) {
		d, _ := start(t, routes{cancelStatus: 409, cancelBody: `{"code":"dictation-finishing"}`})
		err := d.Cancel(context.Background())
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != "dictation-finishing" {
			t.Fatalf("expected the dictation-finishing refusal, got %v", err)
		}
		if IsBusy(err) || errors.Is(err, ErrNotFound) {
			t.Fatalf("dictation-finishing must not read as busy or gone: %v", err)
		}
	})

	t.Run("cancel when service capture is unavailable surfaces the error", func(t *testing.T) {
		d, _ := start(t, routes{cancelStatus: 404, cancelBody: `{"code":"service-capture-unavailable"}`})
		err := d.Cancel(context.Background())
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != 404 || apiErr.Code != "service-capture-unavailable" {
			t.Fatalf("expected 404 service-capture-unavailable APIError, got %v", err)
		}
		if errors.Is(err, ErrNotFound) || IsBusy(err) {
			t.Fatalf("service-capture-unavailable must not read as ErrNotFound or ErrBusy: %v", err)
		}
	})

	t.Run("finish that lost to a cancel reports canceled and sends no cleanup cancel", func(t *testing.T) {
		d, cancels := start(t, routes{finishStatus: 409, finishBody: `{"code":"cancelled"}`})
		if _, err := d.Finish(context.Background()); !errors.Is(err, ErrCanceled) || IsBusy(err) {
			t.Fatalf("expected ErrCanceled, got %v", err)
		}
		if cancels.Load() != 0 {
			t.Fatalf("a lease Hex reports cancelled needs no cleanup cancel, got %d", cancels.Load())
		}
	})

	t.Run("finish on a dead lease is not found and sends no cleanup cancel", func(t *testing.T) {
		d, cancels := start(t, routes{finishStatus: 409, finishBody: `{"code":"dictation-not-active"}`})
		if _, err := d.Finish(context.Background()); !errors.Is(err, ErrNotFound) || IsBusy(err) {
			t.Fatalf("expected ErrNotFound, got %v", err)
		}
		if cancels.Load() != 0 {
			t.Fatalf("expected no cleanup cancel, got %d", cancels.Load())
		}
	})

	t.Run("finish timeout from Hex keeps its code and releases the lease", func(t *testing.T) {
		d, cancels := start(t, routes{finishStatus: 504, finishBody: `{"code":"dictation-timeout"}`, cancelStatus: 204})
		_, err := d.Finish(context.Background())
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != "dictation-timeout" {
			t.Fatalf("expected dictation-timeout, got %v", err)
		}
		if cancels.Load() != 1 {
			t.Fatalf("expected one cleanup cancel, got %d", cancels.Load())
		}
	})

	t.Run("heartbeat on a dead lease reports not found, not busy", func(t *testing.T) {
		d, _ := start(t, routes{
			hbStatus:     409,
			hbBody:       `{"code":"dictation-not-active"}`,
			hbInterval:   15 * time.Millisecond,
			cancelStatus: 409,
			cancelBody:   `{"code":"dictation-not-active"}`,
		})

		select {
		case err, ok := <-d.HeartbeatErr():
			if !ok || !errors.Is(err, ErrNotFound) || IsBusy(err) {
				t.Fatalf("expected ErrNotFound (not busy) from heartbeat 409 dictation-not-active, got ok=%v err=%v", ok, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for heartbeat failure")
		}
		if !errors.Is(d.Err(), ErrNotFound) || IsBusy(d.Err()) {
			t.Fatalf("d.Err() = %v, want ErrNotFound and not busy", d.Err())
		}
	})
}
