package hexapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// recordedReq is one request a leaseServer saw.
type recordedReq struct {
	method string
	path   string
	owner  string
}

// leaseServer is a fake Hex local API: POST /dictations answers with a scripted status and
// body, and the lease routes answer as Hex 3.5.0 does (heartbeat and cancel 204, finish 200
// JSON, partials as a bare `data:` SSE that ends when the connection closes).
type leaseServer struct {
	srv *httptest.Server

	mu   sync.Mutex
	reqs []recordedReq
}

func newLeaseServer(t *testing.T, startStatus int, startBody string) *leaseServer {
	t.Helper()
	return newLeaseServerDeclaring(t, startStatus, startBody, 0)
}

// newLeaseServerDeclaring is newLeaseServer whose start answer declares a Content-Length of
// declaredLen while sending only startBody, so the connection is cut mid-body (a real
// transport truncation). Zero declares the true length.
func newLeaseServerDeclaring(t *testing.T, startStatus int, startBody string, declaredLen int) *leaseServer {
	t.Helper()
	ls := &leaseServer{}
	ls.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		ls.mu.Lock()
		ls.reqs = append(ls.reqs, recordedReq{r.Method, r.URL.Path, r.Header.Get("X-Hex-Dictation-Token")})
		ls.mu.Unlock()

		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/dictations":
			w.Header().Set("Content-Type", "application/json")
			if declaredLen > 0 {
				w.Header().Set("Content-Length", strconv.Itoa(declaredLen))
			}
			w.WriteHeader(startStatus)
			_, _ = io.WriteString(w, startBody)
		case strings.HasSuffix(r.URL.Path, "/heartbeat"), strings.HasSuffix(r.URL.Path, "/cancel"):
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/finish"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"transcript":"hello","durationMs":1200}`)
		case strings.HasSuffix(r.URL.Path, "/partials"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"stable\":\"hi\",\"tentative\":\"\"}\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ls.srv.Close)
	return ls
}

func (ls *leaseServer) client(t *testing.T, opts Options) *Client {
	t.Helper()
	opts.DiscoveryPath = writeServerDiscovery(t, t.TempDir(), ls.srv, "api-token")
	opts.DisableAutoStart = true
	return New(opts)
}

func (ls *leaseServer) requests() []recordedReq {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return append([]recordedReq(nil), ls.reqs...)
}

// cancels returns the POST .../cancel requests seen so far.
func (ls *leaseServer) cancels() []recordedReq {
	var out []recordedReq
	for _, r := range ls.requests() {
		if r.method == http.MethodPost && strings.HasSuffix(r.path, "/cancel") {
			out = append(out, r)
		}
	}
	return out
}

func (ls *leaseServer) waitFor(t *testing.T, method, path string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		for _, r := range ls.requests() {
			if r.method == method && r.path == path {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("never saw %s %s; saw %+v", method, path, ls.requests())
}

// Hex 3.5.0 sends the dictation id as a JSON number (a u64), not a string. This is the live
// failure: decoding it into a string made every start fail with a decode error.
func TestStartAcceptsNumericIDAndKeepsExactDecimalInURLs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		idJSON string
		wantID string
	}{
		{"small number", `42`, "42"},
		{"above float64 precision", `9007199254740993`, "9007199254740993"},
		{"max uint64", `18446744073709551615`, "18446744073709551615"},
		{"string id from earlier builds still accepted", `"dict-1"`, "dict-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const owner = "hex_owner_token"
			ls := newLeaseServer(t, http.StatusCreated, `{"id":`+tc.idJSON+`,"ownerToken":"`+owner+`","sampleRate":16000}`)
			c := ls.client(t, Options{HeartbeatInterval: 10 * time.Millisecond})

			ctx := context.Background()
			d, err := c.Start(ctx, "")
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer func() { _ = d.Cancel(ctx) }()
			if d.ID() != tc.wantID || d.SampleRate() != 16000 {
				t.Fatalf("id=%q sampleRate=%d, want id=%q 16000", d.ID(), d.SampleRate(), tc.wantID)
			}

			var partials []Partial
			if err := d.Partials(ctx, func(p Partial) { partials = append(partials, p) }); err != nil {
				t.Fatalf("Partials: %v", err)
			}
			if len(partials) != 1 || partials[0].Stable != "hi" {
				t.Fatalf("partials = %+v", partials)
			}

			base := "/dictations/" + tc.wantID
			ls.waitFor(t, http.MethodPost, base+"/heartbeat")

			res, err := d.Finish(ctx)
			if err != nil {
				t.Fatalf("Finish: %v", err)
			}
			if res.Transcript != "hello" || res.DurationMS != 1200 {
				t.Fatalf("result = %+v", res)
			}

			for _, r := range ls.requests() {
				if r.path == "/dictations" {
					continue
				}
				if !strings.HasPrefix(r.path, base+"/") {
					t.Errorf("request %s %s left the exact decimal id path %s", r.method, r.path, base)
				}
				if r.owner != owner {
					t.Errorf("request %s %s sent owner token %q", r.method, r.path, r.owner)
				}
			}
			ls.waitFor(t, http.MethodGet, base+"/partials")
			ls.waitFor(t, http.MethodPost, base+"/finish")
		})
	}
}

// An id that Hex could never have issued is refused without a cancel, since there is no
// valid lease to release.
func TestStartRejectsInvalidNumericIDs(t *testing.T) {
	for _, idJSON := range []string{
		`-1`, `1.5`, `1e3`, `18446744073709551616`, `true`, `null`, `{}`, `[]`, `""`, `"   "`,
	} {
		t.Run(idJSON, func(t *testing.T) {
			ls := newLeaseServer(t, http.StatusCreated, `{"id":`+idJSON+`,"ownerToken":"hex_secret","sampleRate":16000}`)
			c := ls.client(t, Options{HeartbeatInterval: time.Hour})
			d, err := c.Start(context.Background(), "")
			if err == nil || d != nil {
				t.Fatalf("expected error and nil dictation, got (%v, %v)", d, err)
			}
			if got := ls.cancels(); len(got) != 0 {
				t.Fatalf("cancel sent without a valid lease identity: %+v", got)
			}
			if strings.Contains(err.Error(), "hex_secret") {
				t.Fatalf("error leaked owner token: %v", err)
			}
		})
	}
}

// A 2xx start whose body cannot be fully decoded may still have created a lease on Hex. When
// the top-level id and ownerToken were both read with the right types before the problem, the
// lease is released at once instead of leaving Hex recording until its heartbeat expires.
func TestStartMalformed2xxReleasesRecoverableLease(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		wantPath string
	}{
		{"truncated mid sampleRate value", 201, `{"id":77,"ownerToken":"hex_trunc","sampleRate":`, "/dictations/77/cancel"},
		{"truncated mid sampleRate key", 201, `{"id":77,"ownerToken":"hex_trunc","sampleR`, "/dictations/77/cancel"},
		{"truncated before closing brace", 201, `{"id":77,"ownerToken":"hex_trunc","sampleRate":16000`, "/dictations/77/cancel"},
		{"sampleRate wrong type string", 201, `{"id":77,"ownerToken":"hex_trunc","sampleRate":"16000"}`, "/dictations/77/cancel"},
		{"sampleRate wrong type object", 201, `{"id":77,"ownerToken":"hex_trunc","sampleRate":{"hz":16000}}`, "/dictations/77/cancel"},
		{"sampleRate missing", 201, `{"id":77,"ownerToken":"hex_trunc"}`, "/dictations/77/cancel"},
		{"sampleRate zero", 201, `{"id":77,"ownerToken":"hex_trunc","sampleRate":0}`, "/dictations/77/cancel"},
		{"trailing garbage after object", 201, `{"id":77,"ownerToken":"hex_trunc","sampleRate":16000} garbage`, "/dictations/77/cancel"},
		{"second object after first", 201, `{"id":77,"ownerToken":"hex_trunc","sampleRate":16000}{"id":78}`, "/dictations/77/cancel"},
		{"id beyond float64 precision", 201, `{"id":9007199254740993,"ownerToken":"hex_trunc","sampleRate":`, "/dictations/9007199254740993/cancel"},
		{"string id", 201, `{"id":"dict-9","ownerToken":"hex_trunc","sampleRate":`, "/dictations/dict-9/cancel"},
		{"token before id", 201, `{"ownerToken":"hex_trunc","id":77,"sampleRate":`, "/dictations/77/cancel"},
		{"unrelated wrong-typed field first", 201, `{"extra":[1,2],"id":77,"ownerToken":"hex_trunc","sampleRate":[`, "/dictations/77/cancel"},
		{"200 instead of 201", 200, `{"id":77,"ownerToken":"hex_trunc","sampleRate":`, "/dictations/77/cancel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ls := newLeaseServer(t, tc.status, tc.body)
			c := ls.client(t, Options{HeartbeatInterval: time.Hour})
			d, err := c.Start(context.Background(), "")
			if err == nil || d != nil {
				t.Fatalf("expected error and nil dictation, got (%v, %v)", d, err)
			}
			got := ls.cancels()
			if len(got) != 1 || got[0].path != tc.wantPath || got[0].owner != "hex_trunc" {
				t.Fatalf("cancels = %+v, want one POST %s with the owner token", got, tc.wantPath)
			}
			for _, secret := range []string{"hex_trunc", "api-token", tc.body} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked %q: %v", secret, err)
				}
			}
		})
	}
}

// Only unique, correctly typed, top-level identity fields count. Anything ambiguous or
// nested is not a lease, and sending a cancel for it would be a guess.
func TestStartMalformed2xxDoesNotGuessALease(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{"nested identity only", `{"lease":{"id":5,"ownerToken":"hex_x"},"sampleRate":16000}`},
		{"nested id with top-level token", `{"lease":{"id":5},"ownerToken":"hex_x","sampleRate":`},
		{"duplicate id", `{"id":1,"id":2,"ownerToken":"hex_x","sampleRate":`},
		{"duplicate ownerToken", `{"id":1,"ownerToken":"hex_x","ownerToken":"hex_y","sampleRate":`},
		{"ownerToken wrong type", `{"id":1,"ownerToken":12345,"sampleRate":16000}`},
		{"ownerToken null", `{"id":1,"ownerToken":null,"sampleRate":16000}`},
		{"ownerToken empty", `{"id":1,"ownerToken":"","sampleRate":16000}`},
		{"ownerToken with newline", `{"id":1,"ownerToken":"a\nb","sampleRate":16000}`},
		{"token truncated before its value", `{"id":1,"ownerToken`},
		{"token string truncated", `{"id":1,"ownerToken":"hex_x`},
		{"id missing", `{"ownerToken":"hex_x","sampleRate":`},
		{"id truncated", `{"id":12`},
		{"array body", `[{"id":1,"ownerToken":"hex_x","sampleRate":16000}]`},
		{"not json", `created`},
		{"keys differ in case", `{"ID":1,"OwnerToken":"hex_x","sampleRate":`},
		{"duplicate id with truncated second value", `{"id":1,"ownerToken":"hex_x","id":`},
		{"duplicate id with truncated second key", `{"id":1,"ownerToken":"hex_x","id"`},
		{"duplicate id with truncated second number", `{"id":1,"ownerToken":"hex_x","id":2`},
		{"duplicate ownerToken with truncated second value", `{"id":1,"ownerToken":"hex_x","ownerToken":"hex_y`},
		{"duplicate ownerToken before id, truncated", `{"ownerToken":"hex_x","ownerToken":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ls := newLeaseServer(t, http.StatusCreated, tc.body)
			c := ls.client(t, Options{HeartbeatInterval: time.Hour})
			d, err := c.Start(context.Background(), "")
			if err == nil || d != nil {
				t.Fatalf("expected error and nil dictation, got (%v, %v)", d, err)
			}
			if got := ls.cancels(); len(got) != 0 {
				t.Fatalf("cancel sent for an unrecoverable lease: %+v", got)
			}
			if strings.Contains(err.Error(), "hex_x") {
				t.Fatalf("error leaked owner token: %v", err)
			}
		})
	}
}

// A non-2xx answer created no lease, whatever its body says, so nothing is cancelled.
func TestStartNon2xxNeverSendsCancel(t *testing.T) {
	for _, status := range []int{http.StatusConflict, http.StatusInternalServerError, http.StatusServiceUnavailable, http.StatusNotFound} {
		ls := newLeaseServer(t, status, `{"id":9,"ownerToken":"hex_x","sampleRate":16000}`)
		c := ls.client(t, Options{HeartbeatInterval: time.Hour})
		d, err := c.Start(context.Background(), "")
		if err == nil || d != nil {
			t.Fatalf("status %d: expected error, got (%v, %v)", status, d, err)
		}
		if got := ls.cancels(); len(got) != 0 {
			t.Fatalf("status %d: cancel sent: %+v", status, got)
		}
	}
}

func TestDecodeStartResponse(t *testing.T) {
	lease, err := decodeStartResponse([]byte(` {"id":18446744073709551615,"ownerToken":"hex_a","sampleRate":48000} `))
	if err != nil || lease != (startLease{id: "18446744073709551615", ownerToken: "hex_a", sampleRate: 48000}) {
		t.Fatalf("got (%+v, %v)", lease, err)
	}

	lease, err = decodeStartResponse([]byte(`{"id":5,"ownerToken":"hex_a","sampleRate":`))
	if !errors.Is(err, errStartUndecodable) || lease.id != "5" || lease.ownerToken != "hex_a" || lease.sampleRate != 0 {
		t.Fatalf("truncated: got (%+v, %v)", lease, err)
	}

	// Unknown top-level fields are ignored.
	lease, err = decodeStartResponse([]byte(`{"extra":{"id":1},"id":5,"ownerToken":"hex_a","sampleRate":16000,"more":[1]}`))
	if err != nil || lease.id != "5" {
		t.Fatalf("unknown fields: got (%+v, %v)", lease, err)
	}

	// A body over the bound is malformed even if the prefix is a complete object, but the
	// identity the prefix names unambiguously is still reported so it can be released.
	lease, err = decodeStartResponse([]byte(`{"id":5,"ownerToken":"hex_a","sampleRate":16000}` + strings.Repeat(" ", maxStartScan)))
	if !errors.Is(err, errStartUndecodable) || lease.id != "5" || lease.ownerToken != "hex_a" {
		t.Fatalf("oversized complete prefix: got (%+v, %v)", lease, err)
	}

	// A duplicate whose second value is truncated is ambiguous, not unique.
	lease, err = decodeStartResponse([]byte(`{"id":5,"ownerToken":"hex_a","id":`))
	if err == nil || lease.id != "" || lease.ownerToken != "hex_a" {
		t.Fatalf("duplicate id then cut: got (%+v, %v)", lease, err)
	}

	// The scan is bounded: a lease after the bound is not recovered.
	padding := strings.Repeat("x", maxStartScan)
	lease, err = decodeStartResponse([]byte(`{"pad":"` + padding + `","id":5,"ownerToken":"hex_a","sampleRate":16000}`))
	if err == nil || lease.id != "" || lease.ownerToken != "" {
		t.Fatalf("oversized: got (%+v, %v)", lease, err)
	}
}

// The connection dies after Hex sent a 2xx status and part of the body. The lease may exist
// on Hex, so the prefix that was read is used to release it; the error stays the transport
// error and carries neither the prefix nor the token.
func TestStartTransportTruncated201ReleasesLeaseFromPrefix(t *testing.T) {
	for _, tc := range []struct {
		name       string
		body       string
		wantCancel string
	}{
		{"cut inside sampleRate", `{"id":77,"ownerToken":"hex_trunc","sampleRate":160`, "/dictations/77/cancel"},
		{"cut after token", `{"id":77,"ownerToken":"hex_trunc",`, "/dictations/77/cancel"},
		{"complete object but declared body longer", `{"id":77,"ownerToken":"hex_trunc","sampleRate":16000}`, "/dictations/77/cancel"},
		{"numeric id above float64 precision", `{"id":9007199254740993,"ownerToken":"hex_trunc","sampl`, "/dictations/9007199254740993/cancel"},
		{"cut before token value", `{"id":77,"ownerToken":`, ""},
		{"cut inside token value", `{"id":77,"ownerToken":"hex_tr`, ""},
		{"cut before id", `{"ownerT`, ""},
		{"duplicate id then cut", `{"id":77,"ownerToken":"hex_trunc","id":`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ls := newLeaseServerDeclaring(t, http.StatusCreated, tc.body, len(tc.body)+64)
			c := ls.client(t, Options{HeartbeatInterval: time.Hour})
			d, err := c.Start(context.Background(), "")
			if err == nil || d != nil {
				t.Fatalf("expected error and nil dictation, got (%v, %v)", d, err)
			}
			got := ls.cancels()
			if tc.wantCancel == "" {
				if len(got) != 0 {
					t.Fatalf("cancel sent without an unambiguous lease: %+v", got)
				}
			} else if len(got) != 1 || got[0].path != tc.wantCancel || got[0].owner != "hex_trunc" {
				t.Fatalf("cancels = %+v, want one POST %s with the owner token", got, tc.wantCancel)
			}
			for _, secret := range []string{"hex_trunc", "api-token", tc.body} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked %q: %v", secret, err)
				}
			}
		})
	}
}

// A body past the scan bound is malformed even when what precedes the bound is a complete
// object, and one past the response limit is a read error; either way the lease named early
// in the body is released and nothing is guessed from beyond the bound.
func TestStartOversized2xxBody(t *testing.T) {
	const head = `{"id":77,"ownerToken":"hex_trunc","sampleRate":16000}`
	for _, tc := range []struct {
		name       string
		body       string
		wantCancel bool
	}{
		{"complete object then whitespace past scan bound", head + strings.Repeat(" ", maxStartScan+10), true},
		{"complete object then garbage past scan bound", head + strings.Repeat("x", maxStartScan+10), true},
		{"lease first then 2 MiB padding", head[:len(head)-1] + `,"pad":"` + strings.Repeat("x", 2<<20) + `"}`, true},
		{"identity only after the scan bound", `{"pad":"` + strings.Repeat("x", maxStartScan) + `","id":77,"ownerToken":"hex_trunc","sampleRate":16000}`, false},
		{"identity only after the response limit", `{"pad":"` + strings.Repeat("x", 2<<20) + `","id":77,"ownerToken":"hex_trunc","sampleRate":16000}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ls := newLeaseServer(t, http.StatusCreated, tc.body)
			c := ls.client(t, Options{HeartbeatInterval: time.Hour})
			d, err := c.Start(context.Background(), "")
			if err == nil || d != nil {
				t.Fatalf("expected error and nil dictation, got (%v, %v)", d, err)
			}
			got := ls.cancels()
			if tc.wantCancel {
				if len(got) != 1 || got[0].path != "/dictations/77/cancel" || got[0].owner != "hex_trunc" {
					t.Fatalf("cancels = %+v, want one POST /dictations/77/cancel", got)
				}
			} else if len(got) != 0 {
				t.Fatalf("cancel sent from beyond the scan bound: %+v", got)
			}
			if strings.Contains(err.Error(), "hex_trunc") {
				t.Fatalf("error leaked owner token: %v", err)
			}
		})
	}
}

// A non-2xx body is never used to release anything, however large or lease-shaped.
func TestStartNon2xxBodyNeverUsedForCleanup(t *testing.T) {
	body := `{"id":77,"ownerToken":"hex_trunc","pad":"` + strings.Repeat("x", 2<<20) + `"}`
	ls := newLeaseServer(t, http.StatusInternalServerError, body)
	c := ls.client(t, Options{HeartbeatInterval: time.Hour})
	if d, err := c.Start(context.Background(), ""); err == nil || d != nil {
		t.Fatalf("expected error, got (%v, %v)", d, err)
	}
	if got := ls.cancels(); len(got) != 0 {
		t.Fatalf("cancel sent for a non-2xx body: %+v", got)
	}
}
