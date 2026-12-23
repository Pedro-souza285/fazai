package hexapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

func serverPort(t *testing.T, srv *httptest.Server) int {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse server url: %v", err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("parse server port: %v", err)
	}
	return port
}

func writeServerDiscovery(t *testing.T, dir string, srv *httptest.Server, token string) string {
	t.Helper()
	payload := fmt.Sprintf(`{"port":%d,"token":%q,"apiVersion":1}`, serverPort(t, srv), token)
	return writeDiscoveryFile(t, dir, payload)
}

func unusedLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestStartRequestContractAndHeaders(t *testing.T) {
	const apiToken = "api-bearer-token-xyz"
	const ownerToken = "dict-owner-token-abc"

	var (
		mu              sync.Mutex
		gotMethod       string
		gotPath         string
		gotAuth         string
		gotContentType  string
		gotContentLen   int64
		gotRawCLHeader  string
		gotTransferEnc  []string
		gotBody         []byte
		cancelHeaderGot string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dictations":
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			gotMethod = r.Method
			gotPath = r.URL.Path
			gotAuth = r.Header.Get("Authorization")
			gotContentType = r.Header.Get("Content-Type")
			gotContentLen = r.ContentLength
			gotRawCLHeader = r.Header.Get("Content-Length")
			gotTransferEnc = append([]string(nil), r.TransferEncoding...)
			gotBody = body
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"dict-1","ownerToken":"` + ownerToken + `","sampleRate":16000}`))
		case "/dictations/dict-1/cancel":
			mu.Lock()
			cancelHeaderGot = r.Header.Get("X-Hex-Dictation-Token")
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	path := writeServerDiscovery(t, t.TempDir(), srv, apiToken)
	c := New(Options{
		DiscoveryPath:     path,
		HeartbeatInterval: time.Hour,
		DisableAutoStart:  true,
	})

	// Pass a non-empty language hint to verify unverified fields are not sent.
	d, err := c.Start(context.Background(), "pt-BR")
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() { _ = d.Cancel(context.Background()) }()

	if d.ID() != "dict-1" || d.SampleRate() != 16000 {
		t.Fatalf("unexpected dictation metadata: id=%q sampleRate=%d", d.ID(), d.SampleRate())
	}

	mu.Lock()
	method, reqPath, auth := gotMethod, gotPath, gotAuth
	ct, cl, rawCL := gotContentType, gotContentLen, gotRawCLHeader
	te := append([]string(nil), gotTransferEnc...)
	body := append([]byte(nil), gotBody...)
	mu.Unlock()

	if method != http.MethodPost || reqPath != "/dictations" {
		t.Fatalf("unexpected request: %s %s", method, reqPath)
	}
	if auth != "Bearer "+apiToken {
		t.Fatalf("unexpected Authorization header: %q", auth)
	}
	if ct != "application/json" {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if len(te) != 0 {
		t.Fatalf("expected non-chunked Content-Length body, got Transfer-Encoding %v", te)
	}
	if cl != int64(len(body)) || rawCL != strconv.Itoa(len(body)) {
		t.Fatalf("unexpected Content-Length: parsed=%d header=%q bodyLen=%d", cl, rawCL, len(body))
	}

	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode start request body: %v", err)
	}
	if len(decoded) != 2 || decoded["source"] != "fazai" || decoded["partials"] != true {
		t.Fatalf("unexpected start payload: %v", decoded)
	}

	if err := d.Cancel(context.Background()); err != nil {
		t.Fatalf("Cancel failed: %v", err)
	}
	mu.Lock()
	gotCancelHeader := cancelHeaderGot
	mu.Unlock()
	if gotCancelHeader != ownerToken {
		t.Fatalf("cancel missing owner token header: got %q", gotCancelHeader)
	}
}

func TestStartAndFinishResponseValidation(t *testing.T) {
	t.Run("start rejects empty 200 body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
		c := New(Options{DiscoveryPath: path, DisableAutoStart: true})
		if _, err := c.Start(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "empty response") {
			t.Fatalf("expected empty response error, got %v", err)
		}
	})

	t.Run("start rejects missing, invalid, or wrong-type sampleRate and cancels acquired lease", func(t *testing.T) {
		for _, payload := range []string{
			`{"id":"bad-sr-1","ownerToken":"own-bad-sr"}`,
			`{"id":"bad-sr-1","ownerToken":"own-bad-sr","sampleRate":0}`,
			`{"id":"bad-sr-1","ownerToken":"own-bad-sr","sampleRate":-16000}`,
			`{"id":"bad-sr-1","ownerToken":"own-bad-sr","sampleRate":"16000"}`,
			`{"id":"bad-sr-1","ownerToken":"own-bad-sr","sampleRate":null}`,
			`{"id":"bad-sr-1","ownerToken":"own-bad-sr","sampleRate":{"hz":16000}}`,
		} {
			cancelReceived := make(chan string, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/dictations":
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(payload))
				case "/dictations/bad-sr-1/cancel":
					cancelReceived <- r.Header.Get("X-Hex-Dictation-Token")
					w.WriteHeader(http.StatusNoContent)
				}
			}))

			path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
			c := New(Options{DiscoveryPath: path, DisableAutoStart: true})
			d, err := c.Start(context.Background(), "")
			srv.Close()

			if err == nil || d != nil {
				t.Fatalf("payload %s: expected error and nil dictation, got (%v, %v)", payload, d, err)
			}
			select {
			case gotTok := <-cancelReceived:
				if gotTok != "own-bad-sr" {
					t.Fatalf("cancel used wrong owner token: %q", gotTok)
				}
			default:
				t.Fatalf("payload %s: expected best-effort cancel to release acquired lease", payload)
			}
		}
	})

	t.Run("finish rejects empty body and missing fields, accepts empty transcript", func(t *testing.T) {
		cases := []struct {
			name       string
			finishBody string
			wantErr    bool
			wantRes    Result
		}{
			{"empty body rejected", "", true, Result{}},
			{"empty object rejected", `{}`, true, Result{}},
			{"missing durationMs rejected", `{"transcript":"hello"}`, true, Result{}},
			{"missing transcript rejected", `{"durationMs":100}`, true, Result{}},
			{"negative durationMs rejected", `{"transcript":"","durationMs":-1}`, true, Result{}},
			{"valid empty transcript accepted", `{"transcript":"","durationMs":0}`, false, Result{Transcript: "", DurationMS: 0}},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/dictations":
						_, _ = w.Write([]byte(`{"id":"fin-val","ownerToken":"own-val","sampleRate":16000}`))
					case "/dictations/fin-val/finish":
						w.WriteHeader(http.StatusOK)
						_, _ = io.WriteString(w, tc.finishBody)
					case "/dictations/fin-val/cancel":
						w.WriteHeader(http.StatusNoContent)
					}
				}))
				defer srv.Close()

				path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
				c := New(Options{DiscoveryPath: path, HeartbeatInterval: time.Hour, DisableAutoStart: true})
				d, err := c.Start(context.Background(), "")
				if err != nil {
					t.Fatalf("Start: %v", err)
				}
				res, err := d.Finish(context.Background())
				if tc.wantErr {
					if err == nil {
						t.Fatalf("expected Finish error for %q, got res=%+v", tc.finishBody, res)
					}
					return
				}
				if err != nil {
					t.Fatalf("unexpected Finish error: %v", err)
				}
				if res != tc.wantRes {
					t.Fatalf("got %+v, want %+v", res, tc.wantRes)
				}
			})
		}
	})
}

func TestStartErrorClassification(t *testing.T) {
	const apiToken = "token-secret-42"

	cases := []struct {
		name         string
		status       int
		body         string
		wantSentinel error
		wantStatus   int
	}{
		{
			name:         "409 dictation-busy json",
			status:       http.StatusConflict,
			body:         `{"error":"dictation-busy","message":"User hotkey active"}`,
			wantSentinel: ErrBusy,
			wantStatus:   http.StatusConflict,
		},
		{
			name:         "nested busy error code",
			status:       http.StatusLocked,
			body:         `{"error":{"code":"dictation-busy","message":"Already recording"}}`,
			wantSentinel: ErrBusy,
			wantStatus:   http.StatusLocked,
		},
		{
			name:         "unauthorized",
			status:       http.StatusUnauthorized,
			body:         `{"error":"invalid-token"}`,
			wantSentinel: ErrUnauthorized,
			wantStatus:   http.StatusUnauthorized,
		},
		{
			name:         "server 500",
			status:       http.StatusInternalServerError,
			body:         `{"error":"internal","message":"audio engine unavailable"}`,
			wantSentinel: nil,
			wantStatus:   http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			path := writeServerDiscovery(t, t.TempDir(), srv, apiToken)
			c := New(Options{DiscoveryPath: path, DisableAutoStart: true})

			_, err := c.Start(context.Background(), "")
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("expected *APIError, got %T (%v)", err, err)
			}
			if apiErr.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d, want %d", apiErr.StatusCode, tc.wantStatus)
			}
			if tc.wantSentinel != nil && !errors.Is(err, tc.wantSentinel) {
				t.Fatalf("expected sentinel %v, got %v", tc.wantSentinel, err)
			}
			if tc.wantSentinel == ErrBusy && !IsBusy(err) {
				t.Fatalf("IsBusy returned false for %v", err)
			}
			if tc.wantSentinel == nil && (IsBusy(err) || IsNotRunning(err)) {
				t.Fatalf("500 misclassified as busy/not-running: %v", err)
			}
		})
	}

	t.Run("stale discovery port classifies as not running", func(t *testing.T) {
		port := unusedLoopbackPort(t)
		path := writeDiscoveryFile(t, t.TempDir(), fmt.Sprintf(`{"port":%d,"token":"tok","apiVersion":1}`, port))
		c := New(Options{DiscoveryPath: path, DisableAutoStart: true})

		_, err := c.Start(context.Background(), "")
		if !errors.Is(err, ErrNotRunning) || !IsNotRunning(err) {
			t.Fatalf("expected ErrNotRunning for dead port, got %v", err)
		}
	})
}

func TestNoTokenLeakageInErrorsAndRedirects(t *testing.T) {
	const apiToken = "secret-api-token-do-not-leak"
	const ownerToken = "secret-owner-token-do-not-leak"

	t.Run("redacts tokens echoed by server error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/dictations":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"d1","ownerToken":"` + ownerToken + `","sampleRate":16000}`))
			case "/dictations/d1/finish":
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = fmt.Fprintf(w, `{"message":"failed for %s and %s"}`, apiToken, ownerToken)
			case "/dictations/d1/cancel":
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		defer srv.Close()

		path := writeServerDiscovery(t, t.TempDir(), srv, apiToken)
		c := New(Options{DiscoveryPath: path, HeartbeatInterval: time.Hour, DisableAutoStart: true})

		d, err := c.Start(context.Background(), "")
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		_, err = d.Finish(context.Background())
		if err == nil {
			t.Fatalf("expected Finish error")
		}
		if strings.Contains(err.Error(), apiToken) || strings.Contains(err.Error(), ownerToken) {
			t.Fatalf("error leaked secret token: %v", err)
		}
	})

	t.Run("refuses redirects so tokens are not forwarded", func(t *testing.T) {
		var redirected atomic.Bool
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			redirected.Store(true)
			w.WriteHeader(http.StatusOK)
		}))
		defer target.Close()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusFound)
		}))
		defer srv.Close()

		path := writeServerDiscovery(t, t.TempDir(), srv, apiToken)
		c := New(Options{DiscoveryPath: path, DisableAutoStart: true})

		_, err := c.Start(context.Background(), "")
		if err == nil {
			t.Fatalf("expected redirect refusal error")
		}
		if redirected.Load() {
			t.Fatalf("client followed HTTP redirect and could have leaked bearer token")
		}
	})

	t.Run("bounded response size", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Repeat([]byte("a"), maxResponseBytes+1024))
		}))
		defer srv.Close()

		path := writeServerDiscovery(t, t.TempDir(), srv, apiToken)
		c := New(Options{DiscoveryPath: path, DisableAutoStart: true})

		_, err := c.Start(context.Background(), "")
		if err == nil || !strings.Contains(err.Error(), "exceeded") {
			t.Fatalf("expected bounded response error, got %v", err)
		}
	})
}

func TestAutoStartBoundedAndFreshDiscovery(t *testing.T) {
	const apiToken = "autostart-token"

	t.Run("starts Hex once, discovers fresh port, keeps caller lifetime", func(t *testing.T) {
		var hbCount atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/dictations":
				_, _ = w.Write([]byte(`{"id":"auto-1","ownerToken":"own-1","sampleRate":16000}`))
			case "/dictations/auto-1/heartbeat":
				hbCount.Add(1)
				w.WriteHeader(http.StatusNoContent)
			case "/dictations/auto-1/cancel":
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		defer srv.Close()

		dir := t.TempDir()
		discoveryPath := filepath.Join(dir, "local-api.json")
		port := serverPort(t, srv)

		var (
			startCalls atomic.Int32
			writerDone = make(chan struct{})
		)
		c := New(Options{
			DiscoveryPath:     discoveryPath,
			StartTimeout:      120 * time.Millisecond,
			StartPollInterval: 10 * time.Millisecond,
			HeartbeatInterval: 20 * time.Millisecond,
			StartHex: func(ctx context.Context) error {
				startCalls.Add(1)
				go func() {
					defer close(writerDone)
					time.Sleep(25 * time.Millisecond)
					tmp := discoveryPath + ".tmp"
					payload := fmt.Sprintf(`{"port":%d,"token":%q,"apiVersion":1}`, port, apiToken)
					if err := os.WriteFile(tmp, []byte(payload), 0o600); err == nil {
						_ = os.Rename(tmp, discoveryPath)
					}
				}()
				return nil
			},
		})
		defer func() { <-writerDone }()

		d, err := c.Start(context.Background(), "")
		if err != nil {
			t.Fatalf("Start with auto-start failed: %v", err)
		}
		defer func() { _ = d.Cancel(context.Background()) }()

		if startCalls.Load() != 1 {
			t.Fatalf("expected StartHex called once, got %d", startCalls.Load())
		}

		// Wait past StartTimeout to confirm dictation heartbeat stays bound to caller ctx, not startCtx.
		time.Sleep(150 * time.Millisecond)
		if hbCount.Load() < 2 {
			t.Fatalf("expected heartbeats to continue past StartTimeout, got %d", hbCount.Load())
		}
		if err := d.Cancel(context.Background()); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
	})

	t.Run("replaces stale discovery after StartHex", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/dictations":
				_, _ = w.Write([]byte(`{"id":"stale-recovered","ownerToken":"own-rec","sampleRate":16000}`))
			case "/dictations/stale-recovered/cancel":
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		defer srv.Close()

		dir := t.TempDir()
		deadPort := unusedLoopbackPort(t)
		discoveryPath := writeDiscoveryFile(t, dir, fmt.Sprintf(`{"port":%d,"token":"old","apiVersion":1}`, deadPort))
		livePort := serverPort(t, srv)

		var startCalls atomic.Int32
		c := New(Options{
			DiscoveryPath:     discoveryPath,
			StartTimeout:      200 * time.Millisecond,
			StartPollInterval: 10 * time.Millisecond,
			HeartbeatInterval: time.Hour,
			StartHex: func(ctx context.Context) error {
				startCalls.Add(1)
				tmp := discoveryPath + ".tmp"
				payload := fmt.Sprintf(`{"port":%d,"token":%q,"apiVersion":1}`, livePort, apiToken)
				if err := os.WriteFile(tmp, []byte(payload), 0o600); err != nil {
					return err
				}
				return os.Rename(tmp, discoveryPath)
			},
		})

		d, err := c.Start(context.Background(), "")
		if err != nil {
			t.Fatalf("Start recovery from stale discovery failed: %v", err)
		}
		defer func() { _ = d.Cancel(context.Background()) }()
		if startCalls.Load() != 1 || d.ID() != "stale-recovered" {
			t.Fatalf("unexpected recovery result: calls=%d id=%q", startCalls.Load(), d.ID())
		}
	})

	t.Run("never auto-starts for busy, unauthorized, or malformed discovery", func(t *testing.T) {
		var startCalls atomic.Int32
		neverStart := func(ctx context.Context) error {
			startCalls.Add(1)
			return nil
		}

		// Malformed discovery.
		badPath := writeDiscoveryFile(t, t.TempDir(), `{"port":0}`)
		c := New(Options{DiscoveryPath: badPath, StartHex: neverStart})
		if _, err := c.Start(context.Background(), ""); !errors.Is(err, ErrInvalidDiscovery) {
			t.Fatalf("expected ErrInvalidDiscovery, got %v", err)
		}

		// Busy and unauthorized HTTP responses.
		for _, tc := range []struct {
			status int
			body   string
			want   error
		}{
			{http.StatusConflict, `{"error":"dictation-busy"}`, ErrBusy},
			{http.StatusUnauthorized, `{"error":"unauthorized"}`, ErrUnauthorized},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			path := writeServerDiscovery(t, t.TempDir(), srv, apiToken)
			c := New(Options{DiscoveryPath: path, StartHex: neverStart})
			_, err := c.Start(context.Background(), "")
			srv.Close()
			if !errors.Is(err, tc.want) {
				t.Fatalf("status %d: expected %v, got %v", tc.status, tc.want, err)
			}
		}

		if startCalls.Load() != 0 {
			t.Fatalf("expected StartHex never called for malformed/busy/unauthorized, got %d", startCalls.Load())
		}
	})

	t.Run("bounds polling when Hex never comes up", func(t *testing.T) {
		var startCalls atomic.Int32
		c := New(Options{
			DiscoveryPath:     filepath.Join(t.TempDir(), "missing.json"),
			StartTimeout:      60 * time.Millisecond,
			StartPollInterval: 10 * time.Millisecond,
			StartHex: func(ctx context.Context) error {
				startCalls.Add(1)
				return nil
			},
		})

		_, err := c.Start(context.Background(), "")
		if !errors.Is(err, ErrNotRunning) {
			t.Fatalf("expected ErrNotRunning on timeout, got %v", err)
		}
		if startCalls.Load() != 1 {
			t.Fatalf("expected single StartHex call, got %d", startCalls.Load())
		}
	})

	t.Run("stops polling immediately on busy response", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"dictation-busy"}`))
		}))
		defer srv.Close()

		dir := t.TempDir()
		discoveryPath := filepath.Join(dir, "local-api.json")
		port := serverPort(t, srv)

		c := New(Options{
			DiscoveryPath:     discoveryPath,
			StartTimeout:      2 * time.Second,
			StartPollInterval: 10 * time.Millisecond,
			StartHex: func(ctx context.Context) error {
				payload := fmt.Sprintf(`{"port":%d,"token":%q,"apiVersion":1}`, port, apiToken)
				return os.WriteFile(discoveryPath, []byte(payload), 0o600)
			},
		})

		start := time.Now()
		_, err := c.Start(context.Background(), "")
		if !errors.Is(err, ErrBusy) {
			t.Fatalf("expected ErrBusy, got %v", err)
		}
		if time.Since(start) > 500*time.Millisecond {
			t.Fatalf("polled unnecessarily on ErrBusy: took %v", time.Since(start))
		}
	})

	t.Run("cancels during StartHex", func(t *testing.T) {
		started := make(chan struct{})
		c := New(Options{
			DiscoveryPath:     filepath.Join(t.TempDir(), "missing.json"),
			StartTimeout:      2 * time.Second,
			StartPollInterval: 10 * time.Millisecond,
			StartHex: func(ctx context.Context) error {
				close(started)
				<-ctx.Done()
				return ctx.Err()
			},
		})

		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			_, err := c.Start(ctx, "")
			errCh <- err
		}()
		<-started
		cancel()

		err := <-errCh
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})
}

func TestFullLifecyclePartialsLevelsHeartbeatFinish(t *testing.T) {
	const apiToken = "lifecycle-api-token"
	const ownerToken = "lifecycle-owner-token"

	var (
		mu             sync.Mutex
		finished       bool
		hbBeforeFinish int
		hbAfterFinish  int
		headerErrors   []string
	)
	recordHeaderErr := func(msg string) {
		mu.Lock()
		headerErrors = append(headerErrors, msg)
		mu.Unlock()
	}

	hbReached := make(chan struct{}, 4)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+apiToken {
			recordHeaderErr(fmt.Sprintf("%s %s bad auth", r.Method, r.URL.Path))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		switch r.URL.Path {
		case "/dictations":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"live-1","ownerToken":"` + ownerToken + `","sampleRate":16000}`))

		case "/dictations/live-1/partials":
			if r.Header.Get("X-Hex-Dictation-Token") != ownerToken {
				recordHeaderErr("partials missing owner token")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			chunks := []string{
				": keepalive\n\n",
				"data: {\"stable\":\"hello\",",
				"\"tentative\":\"wor\"}\r\n\r\n",
				"data: {\"stable\":\"hello world\",\"tentative\":\"\"}\n\n",
				"event: end\n\n",
			}
			for _, ch := range chunks {
				_, _ = io.WriteString(w, ch)
				flusher.Flush()
			}

		case "/dictations/live-1/levels":
			if r.Header.Get("X-Hex-Dictation-Token") != ownerToken {
				recordHeaderErr("levels missing owner token")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			_, _ = io.WriteString(w, "data: {\"rmsDb\":-24.5,\"peakDb\":-12.0}\n\n")
			flusher.Flush()
			_, _ = io.WriteString(w, "data: {\"rmsDb\":-18.25,\"peakDb\":-6.5}\n\ndata: {\"rmsDb\":null}\n\n")
			flusher.Flush()
			<-r.Context().Done()

		case "/dictations/live-1/heartbeat":
			if r.Header.Get("X-Hex-Dictation-Token") != ownerToken {
				recordHeaderErr("heartbeat missing owner token")
			}
			if r.ContentLength != 0 || r.Header.Get("Content-Length") != "0" {
				recordHeaderErr(fmt.Sprintf("heartbeat Content-Length=%d header=%q", r.ContentLength, r.Header.Get("Content-Length")))
			}
			mu.Lock()
			if finished {
				hbAfterFinish++
			} else {
				hbBeforeFinish++
			}
			mu.Unlock()
			select {
			case hbReached <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusNoContent)

		case "/dictations/live-1/finish":
			if r.Header.Get("X-Hex-Dictation-Token") != ownerToken {
				recordHeaderErr("finish missing owner token")
			}
			if r.ContentLength != 0 || r.Header.Get("Content-Length") != "0" {
				recordHeaderErr(fmt.Sprintf("finish Content-Length=%d header=%q", r.ContentLength, r.Header.Get("Content-Length")))
			}
			mu.Lock()
			finished = true
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"transcript":"hello world","durationMs":1420}`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	path := writeServerDiscovery(t, t.TempDir(), srv, apiToken)
	c := New(Options{
		DiscoveryPath:     path,
		HeartbeatInterval: 15 * time.Millisecond,
		DisableAutoStart:  true,
	})

	d, err := c.Start(context.Background(), "")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	var (
		partials []Partial
		levels   []Level
		lvMu     sync.Mutex
		lvReady  = make(chan struct{}, 2)
	)

	partialsErrCh := make(chan error, 1)
	go func() {
		partialsErrCh <- d.Partials(context.Background(), func(p Partial) {
			partials = append(partials, p)
		})
	}()

	levelsErrCh := make(chan error, 1)
	go func() {
		levelsErrCh <- d.Levels(context.Background(), func(lv Level) {
			lvMu.Lock()
			levels = append(levels, lv)
			lvMu.Unlock()
			select {
			case lvReady <- struct{}{}:
			default:
			}
		})
	}()

	for i := 0; i < 2; i++ {
		select {
		case <-hbReached:
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for heartbeat %d", i+1)
		}
	}
	for i := 0; i < 2; i++ {
		select {
		case <-lvReady:
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for level %d", i+1)
		}
	}

	if err := <-partialsErrCh; err != nil {
		t.Fatalf("Partials error: %v", err)
	}

	res, err := d.Finish(context.Background())
	if err != nil {
		t.Fatalf("Finish error: %v", err)
	}
	if res.Transcript != "hello world" || res.DurationMS != 1420 {
		t.Fatalf("unexpected finish result: %+v", res)
	}

	if err := <-levelsErrCh; err != nil {
		t.Fatalf("Levels expected clean stop on Finish, got: %v", err)
	}

	if hbErr, ok := <-d.HeartbeatErr(); ok || hbErr != nil {
		t.Fatalf("expected closed HeartbeatErr channel without error, got ok=%v err=%v", ok, hbErr)
	}

	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	errsCopy := append([]string(nil), headerErrors...)
	before := hbBeforeFinish
	after := hbAfterFinish
	mu.Unlock()
	if len(errsCopy) > 0 {
		t.Fatalf("header validation failures: %v", errsCopy)
	}
	if before < 2 {
		t.Fatalf("expected >=2 heartbeats before finish, got %d", before)
	}
	if after != 0 {
		t.Fatalf("expected 0 heartbeats after finish, got %d", after)
	}
	if len(partials) != 2 || partials[0].Stable != "hello" || partials[0].Tentative != "wor" || partials[1].Stable != "hello world" {
		t.Fatalf("unexpected partials: %+v", partials)
	}
	lvMu.Lock()
	levelsCopy := append([]Level(nil), levels...)
	lvMu.Unlock()
	if len(levelsCopy) != 3 || !math.IsInf(levelsCopy[2].RMSDB, -1) || levelsCopy[0].RMSDB != -24.5 || levelsCopy[0].PeakDB != -12.0 || levelsCopy[1].RMSDB != -18.25 || levelsCopy[1].PeakDB != -6.5 {
		t.Fatalf("unexpected levels: %+v", levelsCopy)
	}
}

func TestSSEResponseHeaderTimeoutAndUnexpectedEOF(t *testing.T) {
	t.Run("response header wait is bounded while open stream body survives past timeout", func(t *testing.T) {
		releaseSlow := make(chan struct{})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/dictations":
				_, _ = w.Write([]byte(`{"id":"hdr-1","ownerToken":"own-hdr","sampleRate":16000}`))
			case "/dictations/hdr-1/partials":
				// Stall before writing any response headers.
				select {
				case <-releaseSlow:
				case <-r.Context().Done():
				}
			case "/dictations/hdr-1/levels":
				// Send headers immediately, then wait longer than RequestTimeout before sending an event.
				w.Header().Set("Content-Type", "text/event-stream")
				flusher := w.(http.Flusher)
				w.WriteHeader(http.StatusOK)
				flusher.Flush()
				time.Sleep(100 * time.Millisecond)
				_, _ = io.WriteString(w, "data: {\"rmsDb\":-10.0,\"peakDb\":-3.0}\n\n")
				flusher.Flush()
			case "/dictations/hdr-1/cancel":
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		defer srv.Close()
		defer close(releaseSlow)

		path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
		c := New(Options{
			DiscoveryPath:     path,
			RequestTimeout:    50 * time.Millisecond,
			HeartbeatInterval: time.Hour,
			DisableAutoStart:  true,
		})

		d, err := c.Start(context.Background(), "")
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = d.Cancel(context.Background()) }()

		// Stalled headers fail at ResponseHeaderTimeout.
		err = d.Partials(context.Background(), func(Partial) {})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded for stalled SSE headers, got %v", err)
		}

		// Prompt headers stay open past RequestTimeout (50ms) and receive the 100ms event.
		var got []Level
		if err := d.Levels(context.Background(), func(lv Level) { got = append(got, lv) }); err != nil {
			t.Fatalf("Levels failed on long-lived stream: %v", err)
		}
		if len(got) != 1 || got[0].RMSDB != -10.0 {
			t.Fatalf("unexpected levels: %+v", got)
		}
	})

	t.Run("truncated SSE stream surfaces io.ErrUnexpectedEOF", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/dictations":
				_, _ = w.Write([]byte(`{"id":"eof-1","ownerToken":"own-eof","sampleRate":16000}`))
			case "/dictations/eof-1/partials":
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"stable\":\"cut-off\"}\n") // missing terminating blank line
			case "/dictations/eof-1/cancel":
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		defer srv.Close()

		path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
		c := New(Options{DiscoveryPath: path, HeartbeatInterval: time.Hour, DisableAutoStart: true})
		d, err := c.Start(context.Background(), "")
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = d.Cancel(context.Background()) }()

		err = d.Partials(context.Background(), func(Partial) {})
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("expected io.ErrUnexpectedEOF for truncated SSE stream, got %v", err)
		}
	})

	t.Run("SSE error event redacts tokens, malformed JSON fails, non-2xx classifies", func(t *testing.T) {
		const apiToken = "sse-secret-api"
		const ownerToken = "sse-secret-owner"

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/dictations":
				_, _ = w.Write([]byte(`{"id":"sse-1","ownerToken":"` + ownerToken + `","sampleRate":16000}`))
			case "/dictations/sse-1/partials":
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "event: error\ndata: {\"message\":\"mic lost for %s/%s\"}\n\n", apiToken, ownerToken)
			case "/dictations/sse-1/levels":
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {not-valid-json}\n\n")
			case "/dictations/sse-1/cancel":
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		defer srv.Close()

		path := writeServerDiscovery(t, t.TempDir(), srv, apiToken)
		c := New(Options{DiscoveryPath: path, HeartbeatInterval: time.Hour, DisableAutoStart: true})

		d, err := c.Start(context.Background(), "")
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = d.Cancel(context.Background()) }()

		err = d.Partials(context.Background(), func(Partial) {})
		if err == nil {
			t.Fatalf("expected SSE error event to fail Partials")
		}
		if strings.Contains(err.Error(), apiToken) || strings.Contains(err.Error(), ownerToken) {
			t.Fatalf("SSE error leaked token: %v", err)
		}

		err = d.Levels(context.Background(), func(Level) {})
		if err == nil || !strings.Contains(err.Error(), "decode JSON") {
			t.Fatalf("expected JSON decode error on Levels, got %v", err)
		}
	})
}

func TestCancelLifecycleAndIdempotency(t *testing.T) {
	var (
		cancelCount atomic.Int32
		finishCount atomic.Int32
		hbAfterStop atomic.Int32
		stopped     atomic.Bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dictations":
			_, _ = w.Write([]byte(`{"id":"idemp-1","ownerToken":"own-idemp","sampleRate":16000}`))
		case "/dictations/idemp-1/heartbeat":
			if stopped.Load() {
				hbAfterStop.Add(1)
			}
			w.WriteHeader(http.StatusNoContent)
		case "/dictations/idemp-1/cancel":
			stopped.Store(true)
			cancelCount.Add(1)
			if r.ContentLength != 0 || r.Header.Get("Content-Length") != "0" {
				w.WriteHeader(http.StatusLengthRequired)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "/dictations/idemp-1/finish":
			finishCount.Add(1)
			_, _ = w.Write([]byte(`{"transcript":"ok","durationMs":100}`))
		}
	}))
	defer srv.Close()

	t.Run("idempotent cancel blocks subsequent finish and extra cancels", func(t *testing.T) {
		cancelCount.Store(0)
		finishCount.Store(0)
		hbAfterStop.Store(0)
		stopped.Store(false)

		path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
		c := New(Options{DiscoveryPath: path, HeartbeatInterval: 15 * time.Millisecond, DisableAutoStart: true})

		d, err := c.Start(context.Background(), "")
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		if err := d.Cancel(context.Background()); err != nil {
			t.Fatalf("first Cancel: %v", err)
		}
		if err := d.Cancel(context.Background()); err != nil {
			t.Fatalf("second Cancel: %v", err)
		}
		if _, err := d.Finish(context.Background()); !errors.Is(err, ErrCanceled) {
			t.Fatalf("Finish after Cancel: got %v, want ErrCanceled", err)
		}
		time.Sleep(45 * time.Millisecond)

		if cancelCount.Load() != 1 {
			t.Fatalf("expected 1 cancel request, got %d", cancelCount.Load())
		}
		if finishCount.Load() != 0 {
			t.Fatalf("expected 0 finish requests, got %d", finishCount.Load())
		}
		if hbAfterStop.Load() != 0 {
			t.Fatalf("expected 0 heartbeats after cancel, got %d", hbAfterStop.Load())
		}
	})

	t.Run("idempotent finish caches result and makes cancel a no-op", func(t *testing.T) {
		cancelCount.Store(0)
		finishCount.Store(0)

		path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
		c := New(Options{DiscoveryPath: path, HeartbeatInterval: time.Hour, DisableAutoStart: true})

		d, err := c.Start(context.Background(), "")
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		res1, err := d.Finish(context.Background())
		if err != nil || res1.Transcript != "ok" {
			t.Fatalf("first Finish: res=%+v err=%v", res1, err)
		}
		res2, err := d.Finish(context.Background())
		if err != nil || res2 != res1 {
			t.Fatalf("second Finish: res=%+v err=%v", res2, err)
		}
		if err := d.Cancel(context.Background()); err != nil {
			t.Fatalf("Cancel after Finish: %v", err)
		}
		if finishCount.Load() != 1 || cancelCount.Load() != 0 {
			t.Fatalf("unexpected counts: finish=%d cancel=%d", finishCount.Load(), cancelCount.Load())
		}
	})
}

func TestCancelPreservesFailureWithoutDuplicateRequests(t *testing.T) {
	var cancelCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dictations":
			_, _ = w.Write([]byte(`{"id":"cancel-fail","ownerToken":"own-cf","sampleRate":16000}`))
		case "/dictations/cancel-fail/cancel":
			cancelCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"cancel-failed"}`))
		}
	}))
	defer srv.Close()

	path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
	c := New(Options{DiscoveryPath: path, HeartbeatInterval: time.Hour, DisableAutoStart: true})

	d, err := c.Start(context.Background(), "")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	err1 := d.Cancel(context.Background())
	if err1 == nil {
		t.Fatalf("expected non-nil error on failed Cancel")
	}
	var apiErr *APIError
	if !errors.As(err1, &apiErr) || apiErr.StatusCode != http.StatusInternalServerError {
		t.Fatalf("expected HTTP 500 APIError, got %v", err1)
	}

	// Second Cancel must preserve the prior failure rather than returning nil, and must not send a duplicate request.
	err2 := d.Cancel(context.Background())
	if err2 == nil || err2.Error() != err1.Error() {
		t.Fatalf("repeated Cancel did not preserve failure: first=%v second=%v", err1, err2)
	}
	if cancelCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 POST /cancel, got %d", cancelCalls.Load())
	}
}

type cancelOnCloseBody struct {
	io.ReadCloser
	onClose func()
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	if b.onClose != nil {
		b.onClose()
	}
	return err
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCancelWhileStartInFlightCleansUp(t *testing.T) {
	cancelReceived := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dictations":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"race-start-1","ownerToken":"own-race","sampleRate":16000}`))
		case "/dictations/race-start-1/cancel":
			select {
			case cancelReceived <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	base := srv.Client().Transport
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			resp, err := base.RoundTrip(r)
			if err == nil && r.URL.Path == "/dictations" {
				resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, onClose: cancel}
			}
			return resp, err
		}),
	}

	path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
	c := New(Options{
		DiscoveryPath:    path,
		HTTPClient:       httpClient,
		DisableAutoStart: true,
	})

	d, err := c.Start(ctx, "")
	if !errors.Is(err, context.Canceled) || d != nil {
		t.Fatalf("expected (nil, context.Canceled), got (%v, %v)", d, err)
	}

	select {
	case <-cancelReceived:
	case <-time.After(time.Second):
		t.Fatalf("expected best-effort POST /cancel after start cancellation")
	}
}

func TestCancelWinsUncommittedFinishRace(t *testing.T) {
	var finishCalls, cancelCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dictations":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"commit-race","ownerToken":"own-commit","sampleRate":16000}`))
		case "/dictations/commit-race/finish":
			finishCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"transcript":"must be discarded","durationMs":420}`))
		case "/dictations/commit-race/cancel":
			cancelCalls.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	var (
		dictMu      sync.Mutex
		dict        *Dictation
		cancelErrCh = make(chan error, 1)
	)

	base := srv.Client().Transport
	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			resp, err := base.RoundTrip(r)
			if err == nil && r.URL.Path == "/dictations/commit-race/finish" {
				// Trigger Cancel after POST /finish succeeded and its body was decoded,
				// but before Finish acquires d.mu to commit the result locally.
				reqCtx := r.Context()
				resp.Body = &cancelOnCloseBody{
					ReadCloser: resp.Body,
					onClose: func() {
						dictMu.Lock()
						d := dict
						dictMu.Unlock()
						go func() {
							cancelErrCh <- d.Cancel(context.Background())
						}()
						// Wait until Cancel has set canceledByCaller and cancelled termCancel.
						<-reqCtx.Done()
					},
				}
			}
			return resp, err
		}),
	}

	path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
	c := New(Options{
		DiscoveryPath:     path,
		HTTPClient:        httpClient,
		HeartbeatInterval: time.Hour,
		DisableAutoStart:  true,
	})

	d, err := c.Start(context.Background(), "")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	dictMu.Lock()
	dict = d
	dictMu.Unlock()

	res, err := d.Finish(context.Background())
	if !errors.Is(err, ErrCanceled) {
		t.Fatalf("expected ErrCanceled when Cancel won before commit, got res=%+v err=%v", res, err)
	}
	if res.Transcript != "" || res.DurationMS != 0 {
		t.Fatalf("expected discarded empty Result, got %+v", res)
	}

	if cErr := <-cancelErrCh; cErr != nil {
		t.Fatalf("Cancel returned unexpected error: %v", cErr)
	}

	// Subsequent calls observe consistent canceled state with no duplicate terminal requests.
	if res2, err2 := d.Finish(context.Background()); !errors.Is(err2, ErrCanceled) || res2 != (Result{}) {
		t.Fatalf("subsequent Finish mismatch: res=%+v err=%v", res2, err2)
	}
	if err2 := d.Cancel(context.Background()); err2 != nil {
		t.Fatalf("subsequent Cancel mismatch: %v", err2)
	}
	if finishCalls.Load() != 1 || cancelCalls.Load() != 0 {
		t.Fatalf("unexpected terminal request counts: finish=%d cancel=%d", finishCalls.Load(), cancelCalls.Load())
	}
}

func TestCancelWhileFinishInFlightAndFinishCancellation(t *testing.T) {
	t.Run("finish ctx canceled triggers best-effort cancel", func(t *testing.T) {
		finishEntered := make(chan struct{}, 1)
		cancelReceived := make(chan struct{}, 1)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/dictations":
				_, _ = w.Write([]byte(`{"id":"fin-1","ownerToken":"own-fin","sampleRate":16000}`))
			case "/dictations/fin-1/finish":
				select {
				case finishEntered <- struct{}{}:
				default:
				}
				<-r.Context().Done()
			case "/dictations/fin-1/cancel":
				select {
				case cancelReceived <- struct{}{}:
				default:
				}
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		defer srv.Close()

		path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
		c := New(Options{DiscoveryPath: path, HeartbeatInterval: time.Hour, DisableAutoStart: true})

		d, err := c.Start(context.Background(), "")
		if err != nil {
			t.Fatalf("Start: %v", err)
		}

		finCtx, finCancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			_, err := d.Finish(finCtx)
			errCh <- err
		}()

		<-finishEntered
		finCancel()

		if err := <-errCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled from Finish, got %v", err)
		}
		select {
		case <-cancelReceived:
		case <-time.After(time.Second):
			t.Fatalf("expected best-effort cancel after Finish cancellation")
		}
	})

	t.Run("concurrent Cancel interrupts in-flight Finish", func(t *testing.T) {
		finishEntered := make(chan struct{}, 1)
		cancelReceived := make(chan struct{}, 1)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/dictations":
				_, _ = w.Write([]byte(`{"id":"fin-2","ownerToken":"own-fin2","sampleRate":16000}`))
			case "/dictations/fin-2/finish":
				select {
				case finishEntered <- struct{}{}:
				default:
				}
				<-r.Context().Done()
			case "/dictations/fin-2/cancel":
				select {
				case cancelReceived <- struct{}{}:
				default:
				}
				w.WriteHeader(http.StatusNoContent)
			}
		}))
		defer srv.Close()

		path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
		c := New(Options{DiscoveryPath: path, HeartbeatInterval: time.Hour, DisableAutoStart: true})

		d, err := c.Start(context.Background(), "")
		if err != nil {
			t.Fatalf("Start: %v", err)
		}

		finErrCh := make(chan error, 1)
		go func() {
			_, err := d.Finish(context.Background())
			finErrCh <- err
		}()

		<-finishEntered
		if err := d.Cancel(context.Background()); err != nil {
			t.Fatalf("Cancel during Finish failed: %v", err)
		}
		if err := <-finErrCh; !errors.Is(err, ErrCanceled) {
			t.Fatalf("expected ErrCanceled from interrupted Finish, got %v", err)
		}
		select {
		case <-cancelReceived:
		case <-time.After(time.Second):
			t.Fatalf("expected best-effort cancel when Cancel interrupted Finish")
		}
	})
}

func TestCancelWhileSSEReadsInFlight(t *testing.T) {
	streamConnected := make(chan struct{}, 2)
	streamClosed := make(chan struct{}, 2)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dictations":
			_, _ = w.Write([]byte(`{"id":"sse-cancel","ownerToken":"own-sse","sampleRate":16000}`))
		case "/dictations/sse-cancel/partials", "/dictations/sse-cancel/levels":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			_, _ = io.WriteString(w, ": ready\n\n")
			flusher.Flush()
			streamConnected <- struct{}{}
			<-r.Context().Done()
			streamClosed <- struct{}{}
		case "/dictations/sse-cancel/cancel":
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
	c := New(Options{DiscoveryPath: path, HeartbeatInterval: time.Hour, DisableAutoStart: true})

	d, err := c.Start(context.Background(), "")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = d.Cancel(context.Background()) }()

	pCtx, pCancel := context.WithCancel(context.Background())
	pErrCh := make(chan error, 1)
	go func() {
		pErrCh <- d.Partials(pCtx, func(Partial) {})
	}()

	lErrCh := make(chan error, 1)
	go func() {
		lErrCh <- d.Levels(context.Background(), func(Level) {})
	}()

	for i := 0; i < 2; i++ {
		select {
		case <-streamConnected:
		case <-time.After(time.Second):
			t.Fatalf("stream %d did not connect", i+1)
		}
	}

	pCancel()
	if err := <-pErrCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from Partials, got %v", err)
	}

	if err := d.Cancel(context.Background()); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if err := <-lErrCh; err != nil {
		t.Fatalf("expected clean exit from Levels on Cancel, got %v", err)
	}

	for i := 0; i < 2; i++ {
		select {
		case <-streamClosed:
		case <-time.After(time.Second):
			t.Fatalf("server stream %d did not close", i+1)
		}
	}
}

func TestCancelWithAlreadyCanceledContextStillCleansUp(t *testing.T) {
	cancelReceived := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dictations":
			_, _ = w.Write([]byte(`{"id":"ctx-ended","ownerToken":"own-ended","sampleRate":16000}`))
		case "/dictations/ctx-ended/cancel":
			cancelReceived <- struct{}{}
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
	c := New(Options{DiscoveryPath: path, HeartbeatInterval: time.Hour, DisableAutoStart: true})

	d, err := c.Start(context.Background(), "")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	endedCtx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := d.Cancel(endedCtx); err != nil {
		t.Fatalf("Cancel with ended ctx failed: %v", err)
	}
	select {
	case <-cancelReceived:
	case <-time.After(time.Second):
		t.Fatalf("expected best-effort POST /cancel even with canceled ctx")
	}
}

func TestHeartbeatFailureSurfaced(t *testing.T) {
	var hbAttempts atomic.Int32
	streamConnected := make(chan struct{}, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dictations":
			_, _ = w.Write([]byte(`{"id":"hb-fail","ownerToken":"own-hb","sampleRate":16000}`))
		case "/dictations/hb-fail/heartbeat":
			n := hbAttempts.Add(1)
			if n == 1 {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"lease-expired"}`))
		case "/dictations/hb-fail/partials":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			_, _ = io.WriteString(w, ": open\n\n")
			flusher.Flush()
			streamConnected <- struct{}{}
			<-r.Context().Done()
		case "/dictations/hb-fail/cancel":
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
	c := New(Options{
		DiscoveryPath:     path,
		HeartbeatInterval: 15 * time.Millisecond,
		DisableAutoStart:  true,
	})

	d, err := c.Start(context.Background(), "")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = d.Cancel(context.Background()) }()

	streamErrCh := make(chan error, 1)
	go func() {
		streamErrCh <- d.Partials(context.Background(), func(Partial) {})
	}()

	select {
	case <-streamConnected:
	case <-time.After(time.Second):
		t.Fatalf("partials stream did not connect")
	}

	var hbErr error
	select {
	case err, ok := <-d.HeartbeatErr():
		if !ok || err == nil {
			t.Fatalf("expected heartbeat failure on HeartbeatErr, got ok=%v err=%v", ok, err)
		}
		hbErr = err
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for heartbeat failure")
	}

	if !errors.Is(hbErr, ErrNotFound) {
		t.Fatalf("expected ErrNotFound heartbeat error, got %v", hbErr)
	}
	if !errors.Is(d.Err(), ErrNotFound) {
		t.Fatalf("d.Err() mismatch: got %v", d.Err())
	}

	// Channel must be closed immediately after the single failure event.
	if extraErr, ok := <-d.HeartbeatErr(); ok || extraErr != nil {
		t.Fatalf("expected closed HeartbeatErr channel after failure, got ok=%v err=%v", ok, extraErr)
	}

	select {
	case sErr := <-streamErrCh:
		if !errors.Is(sErr, ErrNotFound) {
			t.Fatalf("expected Partials to surface heartbeat ErrNotFound, got %v", sErr)
		}
	case <-time.After(time.Second):
		t.Fatalf("Partials did not unblock on heartbeat failure")
	}

	time.Sleep(50 * time.Millisecond)
	if got := hbAttempts.Load(); got != 2 {
		t.Fatalf("expected heartbeat loop to stop after failure (2 attempts), got %d", got)
	}
}

func TestConcurrentFinishAndCancel(t *testing.T) {
	var finishCalls, cancelCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dictations":
			_, _ = w.Write([]byte(`{"id":"conc-1","ownerToken":"own-conc","sampleRate":16000}`))
		case "/dictations/conc-1/heartbeat":
			w.WriteHeader(http.StatusNoContent)
		case "/dictations/conc-1/finish":
			finishCalls.Add(1)
			time.Sleep(15 * time.Millisecond)
			_, _ = w.Write([]byte(`{"transcript":"done","durationMs":300}`))
		case "/dictations/conc-1/cancel":
			cancelCalls.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()

	path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
	c := New(Options{
		DiscoveryPath:     path,
		HeartbeatInterval: 10 * time.Millisecond,
		DisableAutoStart:  true,
	})

	d, err := c.Start(context.Background(), "")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = d.Finish(context.Background())
		}()
		go func() {
			defer wg.Done()
			_ = d.Cancel(context.Background())
		}()
	}
	wg.Wait()

	if finishCalls.Load() > 1 {
		t.Fatalf("expected at most 1 POST /finish, got %d", finishCalls.Load())
	}
	if cancelCalls.Load() > 1 {
		t.Fatalf("expected at most 1 POST /cancel, got %d", cancelCalls.Load())
	}
}

func TestLifecycleCancelStopsBackgroundAndPermitsIndependentCleanup(t *testing.T) {
	var (
		hbCount         atomic.Int32
		cancelCalls     atomic.Int32
		finishCalls     atomic.Int32
		streamConnected = make(chan struct{}, 2)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dictations":
			_, _ = w.Write([]byte(`{"id":"life-1","ownerToken":"own-life","sampleRate":16000}`))
		case "/dictations/life-1/heartbeat":
			hbCount.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case "/dictations/life-1/partials", "/dictations/life-1/levels":
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			_, _ = io.WriteString(w, ": ready\n\n")
			flusher.Flush()
			streamConnected <- struct{}{}
			<-r.Context().Done()
		case "/dictations/life-1/cancel":
			cancelCalls.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case "/dictations/life-1/finish":
			finishCalls.Add(1)
			_, _ = w.Write([]byte(`{"transcript":"late","durationMs":10}`))
		}
	}))
	defer srv.Close()

	path := writeServerDiscovery(t, t.TempDir(), srv, "tok")
	c := New(Options{
		DiscoveryPath:     path,
		HeartbeatInterval: 15 * time.Millisecond,
		DisableAutoStart:  true,
	})

	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	d, err := c.Start(lifeCtx, "")
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	pErrCh := make(chan error, 1)
	go func() {
		pErrCh <- d.Partials(context.Background(), func(Partial) {})
	}()
	lErrCh := make(chan error, 1)
	go func() {
		lErrCh <- d.Levels(context.Background(), func(Level) {})
	}()

	for i := 0; i < 2; i++ {
		select {
		case <-streamConnected:
		case <-time.After(time.Second):
			t.Fatalf("stream %d did not connect", i+1)
		}
	}

	lifeCancel()

	// Heartbeat loop stops cleanly and active streams unblock.
	select {
	case hbErr, ok := <-d.HeartbeatErr():
		if ok || hbErr != nil {
			t.Fatalf("expected clean heartbeat stop, got ok=%v err=%v", ok, hbErr)
		}
	case <-time.After(time.Second):
		t.Fatalf("heartbeat loop did not stop on lifeCtx cancel")
	}

	for name, ch := range map[string]chan error{"Partials": pErrCh, "Levels": lErrCh} {
		select {
		case err := <-ch:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled on %s, got %v", name, err)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s did not unblock on lifeCtx cancel", name)
		}
	}

	afterCancel := hbCount.Load()
	time.Sleep(45 * time.Millisecond)
	if got := hbCount.Load(); got != afterCancel {
		t.Fatalf("heartbeats continued after lifeCtx cancel: before=%d after=%d", afterCancel, got)
	}

	// Cleanup succeeds using an independent bounded context, with no duplicate terminal requests.
	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), time.Second)
	defer cleanupCancel()
	if err := d.Cancel(cleanupCtx); err != nil {
		t.Fatalf("independent cleanup Cancel failed: %v", err)
	}
	if err := d.Cancel(cleanupCtx); err != nil {
		t.Fatalf("repeated Cancel failed: %v", err)
	}
	if _, err := d.Finish(cleanupCtx); !errors.Is(err, ErrCanceled) {
		t.Fatalf("Finish after cleanup Cancel: got %v, want ErrCanceled", err)
	}

	if cancelCalls.Load() != 1 || finishCalls.Load() != 0 {
		t.Fatalf("expected 1 cancel and 0 finish requests, got cancel=%d finish=%d", cancelCalls.Load(), finishCalls.Load())
	}
}

// Hex may record from the moment it reads the request, so a cancel that lands while its answer is
// on the way still releases the lease.
func TestCancelBeforeStartAnswersStillReleasesTheLease(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	released := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dictations":
			cancel()
			time.Sleep(50 * time.Millisecond)
			_, _ = io.WriteString(w, `{"id":"late-1","ownerToken":"own-late","sampleRate":16000}`)
		case "/dictations/late-1/cancel":
			released <- struct{}{}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	c := New(Options{DiscoveryPath: writeServerDiscovery(t, t.TempDir(), srv, "tok"), DisableAutoStart: true})
	if d, err := c.Start(ctx, ""); !errors.Is(err, context.Canceled) || d != nil {
		t.Fatalf("Start = %v, %v; want context.Canceled", d, err)
	}
	select {
	case <-released:
	default:
		t.Fatal("Hex was left recording")
	}
}

func TestSanitizeDetailCutsBetweenCharacters(t *testing.T) {
	got := sanitizeDetail(strings.Repeat("a", maxErrorDetailLen-1) + "éé")
	if !utf8.ValidString(got) || got != strings.Repeat("a", maxErrorDetailLen-1)+"…" {
		t.Fatalf("detail %q", got)
	}
}
