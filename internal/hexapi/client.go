package hexapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

const (
	defaultRequestTimeout    = 5 * time.Second
	defaultHeartbeatInterval = 3 * time.Second
	defaultStartTimeout      = 5 * time.Second
	defaultStartPollInterval = 150 * time.Millisecond
	defaultCleanupTimeout    = 2 * time.Second
	maxResponseBytes         = 1 << 20 // 1 MiB
)

// Options configures a Hex local API client.
type Options struct {
	// DiscoveryPath overrides $XDG_DATA_HOME/hex/local-api.json.
	DiscoveryPath string
	// HTTPClient overrides the default loopback HTTP client.
	// Its Timeout field is never mutated; per-request timeouts are applied via context.
	HTTPClient *http.Client
	// RequestTimeout bounds non-streaming RPC requests. Defaults to 5s.
	RequestTimeout time.Duration
	// HeartbeatInterval controls how often heartbeats refresh Hex's 10s lease. Defaults to 3s.
	HeartbeatInterval time.Duration
	// StartTimeout bounds the auto-start (`hex start`) and readiness polling window. Defaults to 5s.
	StartTimeout time.Duration
	// StartPollInterval is the delay between discovery polls after `hex start`. Defaults to 150ms.
	StartPollInterval time.Duration
	// CleanupTimeout bounds best-effort cancel calls after a caller context ends. Defaults to 2s.
	CleanupTimeout time.Duration
	// DisableAutoStart prevents launching `hex start` when Hex isn't running.
	DisableAutoStart bool
	// StartHex overrides the production `hex start` command launcher (for tests).
	StartHex func(ctx context.Context) error
}

// Client talks to Hex's loopback HTTP API.
type Client struct {
	discoveryPath     string
	httpClient        *http.Client
	requestTimeout    time.Duration
	heartbeatInterval time.Duration
	startTimeout      time.Duration
	startPollInterval time.Duration
	cleanupTimeout    time.Duration
	disableAutoStart  bool
	startHex          func(ctx context.Context) error
}

// New constructs a Client with safe loopback defaults.
func New(opts Options) *Client {
	reqTimeout := opts.RequestTimeout
	if reqTimeout <= 0 {
		reqTimeout = defaultRequestTimeout
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = newDefaultHTTPClient(reqTimeout)
	}
	hbInterval := opts.HeartbeatInterval
	if hbInterval <= 0 {
		hbInterval = defaultHeartbeatInterval
	}
	startTimeout := opts.StartTimeout
	if startTimeout <= 0 {
		startTimeout = defaultStartTimeout
	}
	pollInterval := opts.StartPollInterval
	if pollInterval <= 0 {
		pollInterval = defaultStartPollInterval
	}
	cleanupTimeout := opts.CleanupTimeout
	if cleanupTimeout <= 0 {
		cleanupTimeout = defaultCleanupTimeout
	}
	starter := opts.StartHex
	if starter == nil {
		starter = defaultStartHex
	}

	return &Client{
		discoveryPath:     opts.DiscoveryPath,
		httpClient:        hc,
		requestTimeout:    reqTimeout,
		heartbeatInterval: hbInterval,
		startTimeout:      startTimeout,
		startPollInterval: pollInterval,
		cleanupTimeout:    cleanupTimeout,
		disableAutoStart:  opts.DisableAutoStart,
		startHex:          starter,
	}
}

func newDefaultHTTPClient(headerTimeout time.Duration) *http.Client {
	// Loopback requests must bypass environment proxies and refuse redirects so bearer
	// and dictation ownership tokens are never forwarded off 127.0.0.1.
	// ResponseHeaderTimeout bounds waiting for SSE/RPC headers while leaving Client.Timeout
	// unset so long-lived SSE bodies stay open and cancellable via request context.
	transport := &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   2 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ResponseHeaderTimeout: headerTimeout,
		MaxIdleConns:          8,
		IdleConnTimeout:       30 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Discover reads and validates Hex's local-api.json metadata without exposing the bearer token.
func (c *Client) Discover(ctx context.Context) (Info, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ep, err := c.discover(ctx)
	if err != nil {
		return Info{}, err
	}
	return ep.info, nil
}

func (c *Client) discover(ctx context.Context) (endpoint, error) {
	path := c.discoveryPath
	if path == "" {
		var err error
		path, err = DefaultDiscoveryPath()
		if err != nil {
			return endpoint{}, err
		}
	}
	return readDiscovery(ctx, path)
}

// Start begins a live dictation session on Hex.
//
// ctx governs both the start call and the lifetime of the returned Dictation's
// heartbeat loop and SSE streams. The language parameter is part of the backend seam;
// Hex 3.5.0's verified local API only accepts {"source":"fazai","partials":true}, so
// unverified language fields are intentionally omitted from the request payload.
//
// When Hex isn't running and auto-start is enabled, Start performs one bounded
// `hex start` attempt and polls fresh discovery until Hex accepts the dictation or
// StartTimeout expires.
func (c *Client) Start(ctx context.Context, _ string) (*Dictation, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	d, err := c.startOnce(ctx)
	if err == nil {
		return d, nil
	}
	if !errors.Is(err, ErrNotRunning) || c.disableAutoStart || ctx.Err() != nil {
		return nil, err
	}

	return c.startAfterAutoStart(ctx)
}

func (c *Client) startOnce(ctx context.Context) (*Dictation, error) {
	ep, err := c.discover(ctx)
	if err != nil {
		return nil, err
	}
	return c.createDictation(ctx, ep)
}

func (c *Client) startAfterAutoStart(ctx context.Context) (*Dictation, error) {
	startCtx, cancel := context.WithTimeout(ctx, c.startTimeout)
	defer cancel()

	if err := c.startHex(startCtx); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, ErrNotRunning) {
			return nil, err
		}
		return nil, fmt.Errorf("start Hex (%s): %w", sanitizeDetail(err.Error()), ErrNotRunning)
	}

	for {
		d, err := c.startOnceWithLifetime(startCtx, ctx)
		if err == nil {
			return d, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if startCtx.Err() != nil {
			return nil, fmt.Errorf("Hex did not become ready within %s: %w", c.startTimeout, ErrNotRunning)
		}
		if !errors.Is(err, ErrNotRunning) {
			return nil, err
		}

		timer := time.NewTimer(c.startPollInterval)
		select {
		case <-startCtx.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("Hex did not become ready within %s: %w", c.startTimeout, ErrNotRunning)
		case <-timer.C:
		}
	}
}

func (c *Client) startOnceWithLifetime(reqParentCtx, lifeCtx context.Context) (*Dictation, error) {
	ep, err := c.discover(reqParentCtx)
	if err != nil {
		return nil, err
	}
	return c.createDictationWithLifetime(reqParentCtx, lifeCtx, ep)
}

func (c *Client) createDictation(ctx context.Context, ep endpoint) (*Dictation, error) {
	return c.createDictationWithLifetime(ctx, ctx, ep)
}

func (c *Client) createDictationWithLifetime(reqParentCtx, lifeCtx context.Context, ep endpoint) (*Dictation, error) {
	reqPayload, err := json.Marshal(struct {
		Source   string `json:"source"`
		Partials bool   `json:"partials"`
	}{
		Source:   "fazai",
		Partials: true,
	})
	if err != nil {
		return nil, fmt.Errorf("encode start dictation request: %w", err)
	}

	var resp struct {
		ID         string          `json:"id"`
		OwnerToken string          `json:"ownerToken"`
		SampleRate json.RawMessage `json:"sampleRate"`
	}
	if err := c.doJSON(reqParentCtx, "start dictation", http.MethodPost, ep.baseURL()+"/dictations", ep.token, "", reqPayload, &resp); err != nil {
		// If decoding a 2xx response failed partway after extracting a usable lease id and
		// ownerToken, release the acquired lease instead of leaving Hex busy.
		if isValidLeaseIdentity(resp.ID, resp.OwnerToken) {
			_ = c.sendBestEffortCancel(ep, resp.ID, resp.OwnerToken)
		}
		return nil, err
	}

	sampleRate, srOK := parseSampleRate(resp.SampleRate)
	if !isValidLeaseIdentity(resp.ID, resp.OwnerToken) || !srOK {
		// If Hex allocated a lease with a usable id and ownerToken but returned invalid
		// metadata (missing, non-positive, or wrong-type sampleRate), release the lease now.
		if isValidLeaseIdentity(resp.ID, resp.OwnerToken) {
			_ = c.sendBestEffortCancel(ep, resp.ID, resp.OwnerToken)
			return nil, errors.New("start dictation: Hex returned missing or invalid sampleRate")
		}
		return nil, errors.New("start dictation: Hex returned incomplete dictation metadata")
	}

	// If the caller cancelled right as POST /dictations succeeded, release the lease
	// immediately with a bounded cleanup request instead of stranding Hex busy for 10s.
	if lifeCtx.Err() != nil {
		_ = c.sendBestEffortCancel(ep, resp.ID, resp.OwnerToken)
		return nil, lifeCtx.Err()
	}

	return newDictation(c, ep, resp.ID, resp.OwnerToken, sampleRate, lifeCtx), nil
}

func isValidLeaseIdentity(id, ownerToken string) bool {
	return strings.TrimSpace(id) != "" &&
		strings.TrimSpace(ownerToken) != "" &&
		!strings.ContainsAny(ownerToken, "\r\n")
}

func parseSampleRate(raw json.RawMessage) (int, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return 0, false
	}
	var sr int
	if err := json.Unmarshal(raw, &sr); err != nil || sr <= 0 {
		return 0, false
	}
	return sr, true
}

func (c *Client) sendBestEffortCancel(ep endpoint, id, ownerToken string) error {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), c.cleanupTimeout)
	defer cancel()
	err := c.doJSON(cleanupCtx, "cancel dictation", http.MethodPost, dictationURL(ep, id, "cancel"), ep.token, ownerToken, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func (c *Client) doJSON(ctx context.Context, op, method, rawURL, apiToken, ownerToken string, reqBody []byte, dst any) error {
	reqCtx, cancel := context.WithTimeout(ctx, c.requestTimeout)
	defer cancel()

	var body io.Reader = http.NoBody
	if len(reqBody) > 0 {
		body = bytes.NewReader(reqBody)
	}

	req, err := http.NewRequestWithContext(reqCtx, method, rawURL, body)
	if err != nil {
		return fmt.Errorf("%s: build request: %w", op, errors.New(redactTokens(err.Error(), apiToken, ownerToken)))
	}
	req.ContentLength = int64(len(reqBody))
	req.Header.Set("Authorization", "Bearer "+apiToken)
	if ownerToken != "" {
		req.Header.Set("X-Hex-Dictation-Token", ownerToken)
	}
	if len(reqBody) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if reqCtx.Err() != nil {
			return fmt.Errorf("%s: %w", op, reqCtx.Err())
		}
		if isDialError(err) {
			return fmt.Errorf("%s: %w", op, ErrNotRunning)
		}
		return fmt.Errorf("%s: %s", op, sanitizeDetail(err.Error(), apiToken, ownerToken))
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if reqCtx.Err() != nil {
			return fmt.Errorf("%s: %w", op, reqCtx.Err())
		}
		return fmt.Errorf("%s: read response: %s", op, sanitizeDetail(err.Error(), apiToken, ownerToken))
	}
	if len(respBody) > maxResponseBytes {
		return fmt.Errorf("%s: response exceeded %d byte limit", op, maxResponseBytes)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return classifyHTTPError(op, resp.StatusCode, respBody, apiToken, ownerToken)
	}

	if dst != nil {
		if len(bytes.TrimSpace(respBody)) == 0 {
			return fmt.Errorf("%s: Hex returned an empty response body", op)
		}
		if err := json.Unmarshal(respBody, dst); err != nil {
			return fmt.Errorf("%s: decode response JSON: %s", op, sanitizeDetail(err.Error(), apiToken, ownerToken))
		}
	}
	return nil
}

func dictationURL(ep endpoint, id, suffix string) string {
	return ep.baseURL() + "/dictations/" + url.PathEscape(id) + "/" + suffix
}

func defaultStartHex(ctx context.Context) error {
	hexPath, err := exec.LookPath("hex")
	if err != nil {
		return fmt.Errorf("hex command not found: %w", ErrNotRunning)
	}
	cmd := exec.CommandContext(ctx, hexPath, "start")
	// Leave stdio nil (/dev/null) so a detached Hex daemon never holds open pipes.
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("hex start failed: %w", err)
	}
	return nil
}
