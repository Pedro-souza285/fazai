package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

func catalogFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "models", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func hostileCatalogEnv(t *testing.T) []string {
	t.Helper()
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		testPrivateRootEnv(t),
		"XDG_CONFIG_HOME=" + t.TempDir(),
		"XDG_CACHE_HOME=" + t.TempDir(),
		"XDG_STATE_HOME=" + t.TempDir(),
		"TMPDIR=" + t.TempDir(),
		"LANG=C",
		"OPENAI_API_KEY=sk-openai-test-secret",
		"ANTHROPIC_API_KEY=sk-ant-test-secret",
		"ANTHROPIC_AUTH_TOKEN=auth-token-test-secret",
		"CLAUDE_CODE_OAUTH_TOKEN=claude-oauth-test-secret",
		"CLAUDE_CONFIG_DIR=" + t.TempDir(),
		"AWS_SECRET_ACCESS_KEY=aws-test-secret",
		"GITHUB_TOKEN=github-test-secret",
		"HTTPS_PROXY=http://user:proxy-password@proxy.example:8080",
		"OPENCODE_API_KEY=opencode-api-test-secret",
		"KIMI_API_KEY=kimi-api-test-secret",
		"ZHIPU_API_KEY=zhipu-api-test-secret",
		"OPENCODE_CONFIG=" + filepath.Join(t.TempDir(), "evil.json"),
		"OPENCODE_CONFIG_CONTENT={\"policies\":[]}",
		"OPENCODE_CONFIG_DIR=" + t.TempDir(),
		"OPENCODE_CONFIG_PROJECT_DISABLE=0",
		"OPENCODE_DISABLE_PROJECT_CONFIG=0",
		"OPENCODE_DISABLE_AUTOUPDATE=0",
		"OPENCODE_DISABLE_CLAUDE_CODE=0",
		"OPENCODE_MODELS_URL=http://models.invalid/api.json",
		"CODEX_HOME=" + t.TempDir(),
		"CODEX_SQLITE_HOME=" + t.TempDir(),
	}
}

func catalogTestDeps(t *testing.T) catalogDeps {
	t.Helper()
	return catalogDeps{
		env:            hostileCatalogEnv(t),
		commandTimeout: 2 * time.Second,
		httpTimeout:    2 * time.Second,
		maxCommand:     1 << 20,
		maxMetadata:    1 << 20,
	}
}

func assertCatalogEnvSafe(t *testing.T, env map[string]string) {
	t.Helper()
	for _, key := range []string{
		"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
		"CLAUDE_CONFIG_DIR", "AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN",
		"OPENCODE_API_KEY", "KIMI_API_KEY", "ZHIPU_API_KEY", "OPENCODE_CONFIG_CONTENT", "OPENCODE_MODELS_URL",
	} {
		if v, ok := env[key]; ok {
			t.Errorf("%s reached catalog CLI: %q", key, v)
		}
	}
	if env["PATH"] == "" || env["HOME"] == "" {
		t.Errorf("PATH/HOME missing from catalog environment: %v", env)
	}
}

func assertPrivateDirRemoved(t *testing.T, dir string) {
	t.Helper()
	if dir == "" {
		t.Fatal("fake CLI did not record its working directory")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("private catalog cwd survived: stat error %v", err)
	}
}

func assertOpenCodeCatalogConfig(t *testing.T, raw string) {
	t.Helper()
	var got any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("isolated OpenCode config is not valid JSON: %v\n%s", err, raw)
	}
	want := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"update":  "disable",
		"policies": []any{
			map[string]any{"action": "tool.use", "resource": "*", "effect": "deny"},
			map[string]any{"action": "plugin.use", "resource": "*", "effect": "deny"},
			map[string]any{"action": "skill.use", "resource": "*", "effect": "deny"},
			map[string]any{"action": "mcp.use", "resource": "*", "effect": "deny"},
			map[string]any{"action": "websearch.use", "resource": "*", "effect": "deny"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("isolated OpenCode config = %#v, want %#v", got, want)
	}
	for _, absent := range []string{`"integration.use"`, `"integration.connect"`} {
		if strings.Contains(raw, absent) {
			t.Errorf("isolated OpenCode config must not deny %s wildcard: %s", absent, raw)
		}
	}
}

func withEnv(env []string, kv ...string) []string {
	return append(append([]string(nil), env...), kv...)
}

type catalogDoerFunc func(*http.Request) (*http.Response, error)

func (f catalogDoerFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func catalogHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func catalogTimeoutDoer() catalogHTTPDoer {
	return catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
}

type catalogBlockingBody struct {
	ctx  context.Context
	data string
	fail bool
	off  int
}

func (b *catalogBlockingBody) Read(p []byte) (int, error) {
	<-b.ctx.Done()
	if b.fail {
		return 0, b.ctx.Err()
	}
	if b.off >= len(b.data) {
		return 0, io.EOF
	}
	n := copy(p, b.data[b.off:])
	b.off += n
	return n, nil
}

func (b *catalogBlockingBody) Close() error { return nil }

type catalogErrorBody struct{ err error }

func (b catalogErrorBody) Read([]byte) (int, error) { return 0, b.err }
func (b catalogErrorBody) Close() error             { return nil }

type catalogTrackingBody struct{ closed atomic.Bool }

func (b *catalogTrackingBody) Read([]byte) (int, error) { return 0, errors.New("unread body") }
func (b *catalogTrackingBody) Close() error {
	b.closed.Store(true)
	return nil
}

type scriptedCancelContext struct {
	done        chan struct{}
	nilErrCalls int32
	calls       atomic.Int32
	closed      atomic.Bool
}

func newScriptedCancelContext(nilErrCalls int32) *scriptedCancelContext {
	return &scriptedCancelContext{done: make(chan struct{}), nilErrCalls: nilErrCalls}
}

func (c *scriptedCancelContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *scriptedCancelContext) Done() <-chan struct{}       { return c.done }
func (c *scriptedCancelContext) Value(any) any               { return nil }

func (c *scriptedCancelContext) Err() error {
	if c.closed.Load() {
		return context.Canceled
	}
	if c.calls.Add(1) <= c.nilErrCalls {
		return nil
	}
	if c.closed.CompareAndSwap(false, true) {
		close(c.done)
	}
	return context.Canceled
}

func catalogResponseWithBody(status int, body io.ReadCloser) *http.Response {
	resp := catalogHTTPResponse(status, "")
	resp.Body = body
	return resp
}

const openCodeMetadataOneVision = `{"providera":{"models":{"vision":{"name":"Provider A Vision","attachment":true}}}}`

func metadataFastDeps(t *testing.T, doer catalogHTTPDoer) catalogDeps {
	t.Helper()
	deps := catalogTestDeps(t)
	deps.httpDoer = doer
	deps.httpTimeout = 30 * time.Millisecond
	return deps
}

func TestListModelsClaudeAliases(t *testing.T) {
	want := []core.ModelInfo{
		{ID: "opus", Name: "Opus"},
		{ID: "sonnet", Name: "Sonnet"},
		{ID: "haiku", Name: "Haiku"},
		{ID: "fable", Name: "Fable"},
	}
	for _, kind := range []core.AgentKind{"", core.AgentClaude} {
		got, err := ListModels(context.Background(), kind)
		if err != nil {
			t.Fatalf("ListModels(%q): %v", kind, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("ListModels(%q) = %#v, want %#v", kind, got, want)
		}
	}
}

func TestListModelsUnknownKind(t *testing.T) {
	_, err := ListModels(context.Background(), core.AgentKind("unknown\x00kind"))
	if err == nil {
		t.Fatal("unknown kind succeeded")
	}
	if !strings.Contains(err.Error(), "unknown agent kind") {
		t.Fatalf("error = %q", err)
	}
	if strings.ContainsRune(err.Error(), '\x00') {
		t.Errorf("error contains a raw control character: %q", err)
	}
}

func TestListModelsCodexMissingCLI(t *testing.T) {
	deps := catalogTestDeps(t)
	deps.codexExe = filepath.Join(t.TempDir(), "missing-codex")
	_, err := listModels(context.Background(), core.AgentCodex, deps)
	if err == nil {
		t.Fatal("missing Codex CLI succeeded")
	}
	if !strings.Contains(err.Error(), "codex model catalog") {
		t.Fatalf("error = %q", err)
	}
}

func opencodeTestOutput() string {
	return strings.Join([]string{
		"providera/vision",
		"providera/text",
		"providera/attach",
		"providera/cap-object",
		"providera/cap-array",
		"providera/cap-text",
		"providera/cap-malformed",
		"providera/cap-bad-input",
		"providera/cap-missing-image",
		"providera/mime",
		"providera/group/model",
		"providera/unknown",
		"other/vision",
		"missing/vision",
		"providera/vision",
	}, "\n") + "\n"
}

func TestOrderedOpenCodeVisionModelsPrefersProvenMuseAndMarksOneDefault(t *testing.T) {
	input := []core.ModelInfo{
		{ID: "z-provider/vision", Name: "Z Vision", Default: true},
		{ID: openCodeProvenVisionModel, Name: "Muse"},
		{ID: "a-provider/vision", Name: "A Vision", Default: true},
	}
	got := orderedOpenCodeVisionModels(input)
	want := []core.ModelInfo{
		{ID: openCodeProvenVisionModel, Name: "Muse", Default: true},
		{ID: "z-provider/vision", Name: "Z Vision"},
		{ID: "a-provider/vision", Name: "A Vision"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ordered models = %#v, want %#v", got, want)
	}
	defaults := 0
	for _, model := range got {
		if model.Default {
			defaults++
		}
	}
	if defaults != 1 {
		t.Fatalf("Default entries = %d, want exactly 1", defaults)
	}
	if input[0].ID != "z-provider/vision" || input[1].ID != openCodeProvenVisionModel || !input[0].Default {
		t.Errorf("input catalog was mutated: %#v", input)
	}

	withoutMuse := orderedOpenCodeVisionModels([]core.ModelInfo{{ID: "z/vision", Default: true}, {ID: "a/vision"}})
	if !reflect.DeepEqual(withoutMuse, []core.ModelInfo{{ID: "z/vision", Default: true}, {ID: "a/vision"}}) {
		t.Errorf("ordering without Muse = %#v, want original order with only the first Default", withoutMuse)
	}
}

func openCodeMetadataDoer(t *testing.T) catalogHTTPDoer {
	t.Helper()
	return catalogDoerFunc(func(*http.Request) (*http.Response, error) {
		return catalogHTTPResponse(http.StatusOK, catalogFixture(t, "models-dev.json")), nil
	})
}

func TestOpenCodeMetadataDefaultHTTPTimeout(t *testing.T) {
	if catalogHTTPTimeout <= 0 || catalogHTTPTimeout > 5*time.Second {
		t.Fatalf("catalogHTTPTimeout = %s, want positive and no more than 5s", catalogHTTPTimeout)
	}
	deps := defaultCatalogDeps()
	if deps.httpTimeout != catalogHTTPTimeout {
		t.Errorf("default http timeout = %s, want %s", deps.httpTimeout, catalogHTTPTimeout)
	}
	client, ok := deps.httpDoer.(*http.Client)
	if !ok {
		t.Fatalf("default HTTP doer = %T, want *http.Client", deps.httpDoer)
	}
	if client.Timeout != catalogHTTPTimeout {
		t.Errorf("default HTTP client timeout = %s, want %s", client.Timeout, catalogHTTPTimeout)
	}
}

func TestFetchOpenCodeMetadataUsesFixedPublicGETWithoutUserData(t *testing.T) {
	var gotReq *http.Request
	deps := defaultCatalogDeps()
	deps.httpDoer = catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		gotReq = req
		return catalogHTTPResponse(http.StatusOK, openCodeMetadataOneVision), nil
	})
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(metadata) != 1 {
		t.Fatalf("metadata providers = %#v", metadata)
	}
	if gotReq == nil {
		t.Fatal("metadata doer did not receive a request")
	}
	if gotReq.Method != http.MethodGet {
		t.Errorf("method = %q, want GET", gotReq.Method)
	}
	if gotReq.URL.String() != modelsDevAPIURL {
		t.Errorf("URL = %q, want fixed public catalog %q", gotReq.URL.String(), modelsDevAPIURL)
	}
	if gotReq.URL.RawQuery != "" {
		t.Errorf("metadata request query = %q, want empty", gotReq.URL.RawQuery)
	}
	if gotReq.Body != nil {
		t.Errorf("metadata GET carried a body")
	}
	for _, key := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		if value := gotReq.Header.Get(key); value != "" {
			t.Errorf("metadata request carried %s: %q", key, value)
		}
	}
	wantHeaders := map[string]string{"Accept": "application/json", "User-Agent": "fazai"}
	if len(gotReq.Header) != len(wantHeaders) {
		t.Errorf("metadata request headers = %#v, want exactly %#v", gotReq.Header, wantHeaders)
	}
	for key, want := range wantHeaders {
		values := gotReq.Header.Values(key)
		if len(values) != 1 || values[0] != want {
			t.Errorf("%s header = %#v, want %q", key, values, want)
		}
	}
}

func TestFetchOpenCodeMetadataTimeout(t *testing.T) {
	deps := metadataFastDeps(t, catalogTimeoutDoer())
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil on timeout", metadata)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout error = %v, want DeadlineExceeded", err)
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("timeout error = %q, want clear timeout text", err)
	}
}

func TestFetchOpenCodeMetadataClosesResponseWhenDoerReturnsError(t *testing.T) {
	body := &catalogTrackingBody{}
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		return catalogResponseWithBody(http.StatusOK, body), errors.New("transport failed")
	}))
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil after doer error", metadata)
	}
	if err == nil {
		t.Fatal("doer error succeeded")
	}
	if !body.closed.Load() {
		t.Error("response body was not closed when doer returned response plus error")
	}
}

func TestFetchOpenCodeMetadataTransportDeadlineIsTyped(t *testing.T) {
	secret := "transport-secret-userinfo"
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("transport private detail %s: %w", secret, context.DeadlineExceeded)
	}))
	deps.httpTimeout = time.Second
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil after transport deadline", metadata)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("transport-deadline error = %v, want DeadlineExceeded", err)
	}
	if !strings.Contains(err.Error(), "request timed out") {
		t.Errorf("transport-deadline error = %q, want clear timeout text", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("transport-deadline error leaks raw diagnostics: %q", err)
	}
	if strings.Contains(err.Error(), "unavailable;") {
		t.Errorf("user-facing error prefix contains a semicolon: %q", err)
	}
}

func TestFetchOpenCodeMetadataBodyDeadlineIsTyped(t *testing.T) {
	secret := "body-secret-token"
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		body := catalogErrorBody{err: fmt.Errorf("body private detail %s: %w", secret, context.DeadlineExceeded)}
		return catalogResponseWithBody(http.StatusOK, body), nil
	}))
	deps.httpTimeout = time.Second
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil after body deadline", metadata)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("body transport-deadline error = %v, want DeadlineExceeded", err)
	}
	if !strings.Contains(err.Error(), "request timed out") {
		t.Errorf("body transport-deadline error = %q, want clear timeout text", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("body transport-deadline error leaks raw diagnostics: %q", err)
	}
}

func TestFetchOpenCodeMetadataNetworkErrorIsGeneric(t *testing.T) {
	secret := "proxy-userinfo-password"
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("proxyconnect to http://user:%s@proxy.invalid using token %s", secret, secret)
	}))
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil after network failure", metadata)
	}
	if err == nil {
		t.Fatal("network failure succeeded")
	}
	for _, want := range []string{"opencode model metadata unavailable", "image-capable models cannot be verified", "network request failed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want %q", err, want)
		}
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "proxy.invalid") {
		t.Errorf("network error leaks transport diagnostics: %q", err)
	}
}

func TestFetchOpenCodeMetadataBodyReadErrorIsGeneric(t *testing.T) {
	secret := "sk-body-read-test-secret"
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		body := catalogErrorBody{err: errors.New("body token " + secret)}
		return catalogResponseWithBody(http.StatusOK, body), nil
	}))
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil after body failure", metadata)
	}
	if err == nil {
		t.Fatal("body failure succeeded")
	}
	for _, want := range []string{"opencode model metadata unavailable", "image-capable models cannot be verified", "response could not be read"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want %q", err, want)
		}
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("body-read error leaks response diagnostics: %q", err)
	}
}

func TestFetchOpenCodeMetadataCancellationHasPriorityOverDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		cancel()
		return nil, req.Context().Err()
	}))
	metadata, err := fetchOpenCodeMetadata(ctx, deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil after cancellation", metadata)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation-priority error = %v, want context.Canceled", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancellation-priority error also reports deadline: %v", err)
	}
}

func TestFetchOpenCodeMetadataLateResponseRejected(t *testing.T) {
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return catalogHTTPResponse(http.StatusOK, openCodeMetadataOneVision), nil
	}))
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil for late response", metadata)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("late-response error = %v, want DeadlineExceeded", err)
	}
}

func TestFetchOpenCodeMetadataBodyReadDeadline(t *testing.T) {
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		body := &catalogBlockingBody{ctx: req.Context(), fail: true}
		return catalogResponseWithBody(http.StatusOK, body), nil
	}))
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil after body deadline", metadata)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("body-deadline error = %v, want DeadlineExceeded", err)
	}
}

func TestFetchOpenCodeMetadataLateBodyRejected(t *testing.T) {
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		body := &catalogBlockingBody{ctx: req.Context(), data: openCodeMetadataOneVision}
		return catalogResponseWithBody(http.StatusOK, body), nil
	}))
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil for late body", metadata)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("late-body error = %v, want DeadlineExceeded", err)
	}
}

func TestFetchOpenCodeMetadataCancellationAfterDecodeRejected(t *testing.T) {
	ctx := newScriptedCancelContext(2)
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		return catalogHTTPResponse(http.StatusOK, openCodeMetadataOneVision), nil
	}))
	deps.httpTimeout = time.Second
	metadata, err := fetchOpenCodeMetadata(ctx, deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil when cancellation follows decode", metadata)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("post-decode cancellation error = %v, want context.Canceled", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("post-decode cancellation error also reports deadline: %v", err)
	}
}

func TestParseOpenCodeVersion(t *testing.T) {
	tests := []struct {
		in   string
		want [3]int
		ok   bool
	}{
		{in: "opencode v2.5.0\n", want: [3]int{2, 5, 0}, ok: true},
		{in: "2.2.6", want: [3]int{2, 2, 6}, ok: true},
		{in: "v2.10.3\n", want: [3]int{2, 10, 3}, ok: true},
		{in: "dev", ok: false},
		{in: "2.5", ok: false},
		{in: "2.5.0-beta.1", ok: false},
		{in: "-1.2.3", ok: false},
		{in: "+2.5.0", ok: false},
		{in: "2.5.-0", ok: false},
		{in: "2.+5.0", ok: false},
		{in: "2.5.0.1", ok: false},
	}
	for _, tt := range tests {
		got, ok := parseOpenCodeVersion([]byte(tt.in))
		if ok != tt.ok || (ok && got != tt.want) {
			t.Errorf("parseOpenCodeVersion(%q) = %v, %v; want %v, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
	if openCodeVersionAtLeast([3]int{2, 2, 5}, [3]int{2, 2, 6}) {
		t.Error("2.2.5 should be below 2.2.6")
	}
	for _, v := range [][3]int{{2, 2, 6}, {2, 3, 0}, {2, 10, 0}, {3, 0, 0}} {
		if !openCodeVersionAtLeast(v, [3]int{2, 2, 6}) {
			t.Errorf("%v should satisfy 2.2.6", v)
		}
	}
	if openCodeVersionAtLeast([3]int{1, 99, 99}, [3]int{2, 2, 6}) {
		t.Error("1.99.99 should be below 2.2.6")
	}
}

func TestOpenCodeVisionEvidence(t *testing.T) {
	modalities := func(input ...string) *openCodeModalities {
		return &openCodeModalities{Input: input}
	}
	tests := []struct {
		name  string
		model openCodeModelMetadata
		want  bool
	}{
		{name: "modalities image", model: openCodeModelMetadata{Modalities: modalities("text", "image")}, want: true},
		{name: "modalities image MIME", model: openCodeModelMetadata{Modalities: modalities("text", "image/png")}, want: true},
		{name: "text only overrides attachment", model: openCodeModelMetadata{Attachment: true, Modalities: modalities("text")}, want: false},
		{name: "empty modalities override attachment", model: openCodeModelMetadata{Attachment: true, Modalities: &openCodeModalities{Input: []string{}}}, want: false},
		{name: "attachment without input evidence", model: openCodeModelMetadata{Attachment: true}, want: true},
		{name: "attachment false without input evidence", model: openCodeModelMetadata{}, want: false},
		{name: "null capabilities are absent", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`null`)}, want: true},
		{name: "capability object image", model: openCodeModelMetadata{Capabilities: []byte(`{"input":{"text":true,"image":true}}`)}, want: true},
		{name: "capability object text overrides attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`{"input":{"text":true,"image":false}}`)}, want: false},
		{name: "capability array image", model: openCodeModelMetadata{Capabilities: []byte(`{"input":["text","image"]}`)}, want: true},
		{name: "capability array text", model: openCodeModelMetadata{Capabilities: []byte(`{"input":["text"]}`)}, want: false},
		{name: "malformed capabilities JSON rejects attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`{"input":`)}, want: false},
		{name: "array capabilities rejects attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`[]`)}, want: false},
		{name: "scalar capabilities rejects attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`"image"`)}, want: false},
		{name: "numeric capability input rejects attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`{"input":7}`)}, want: false},
		{name: "capability object missing image rejects attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`{"input":{"text":true}}`)}, want: false},
		{name: "capability object bad bool rejects attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`{"input":{"image":true,"text":"yes"}}`)}, want: false},
		{name: "capability array bad element rejects attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`{"input":["text",1]}`)}, want: false},
		{name: "malformed capabilities override modalities image", model: openCodeModelMetadata{Modalities: modalities("image"), Capabilities: []byte(`[]`)}, want: false},
		{name: "conflicting explicit input evidence fails closed", model: openCodeModelMetadata{Modalities: modalities("text"), Capabilities: []byte(`{"input":{"image":true}}`)}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := openCodeModelHasImageInput(tt.model); got != tt.want {
				t.Errorf("openCodeModelHasImageInput = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestListModelsOpenCodeMissingCLI(t *testing.T) {
	deps := catalogTestDeps(t)
	deps.opencodeExe = filepath.Join(t.TempDir(), "missing-opencode")
	_, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err == nil {
		t.Fatal("missing OpenCode CLI succeeded")
	}
	if !strings.Contains(err.Error(), "opencode model catalog") {
		t.Fatalf("error = %q", err)
	}
}

func TestParseOpenCodeIDsRejectsWhitespaceAndDuplicates(t *testing.T) {
	bad := []string{
		"providera/vision extra\n",
		"-provider/vision\n",
		"providera/\n",
		"/vision\n",
		"providera/vision\x00\n",
	}
	for _, input := range bad {
		if _, err := parseOpenCodeIDs([]byte(input)); err == nil {
			t.Errorf("parseOpenCodeIDs(%q) succeeded", input)
		}
	}
	ids, err := parseOpenCodeIDs([]byte("providera/group/model\nprovidera/group/model\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0].provider != "providera" || ids[0].model != "group/model" || ids[0].full != "providera/group/model" {
		t.Fatalf("ids = %#v", ids)
	}
}

func TestParseCodexCatalogRejectsMalformedEntries(t *testing.T) {
	got, err := parseCodexCatalog([]byte(`{"models":[
		{"slug":"ok-vision","display_name":"","visibility":"list","priority":1,"input_modalities":["image"]},
		{"slug":"ok-vision","display_name":"Duplicate","visibility":"list","priority":2,"input_modalities":["image"]},
		{"slug":"-flag","display_name":"Flag","visibility":"list","priority":1,"input_modalities":["image"]},
		{"slug":"has space","display_name":"Space","visibility":"list","priority":1,"input_modalities":["image"]},
		{"slug":"ctrl\u0000","display_name":"Ctrl","visibility":"list","priority":1,"input_modalities":["image"]},
		{"slug":"hidden","display_name":"Hidden","visibility":"hide","priority":1,"input_modalities":["image"]},
		{"slug":"text","display_name":"Text","visibility":"list","priority":1,"input_modalities":["text"]}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []core.ModelInfo{{ID: "ok-vision", Name: "ok-vision"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %#v, want %#v", got, want)
	}
	if _, err := parseCodexCatalog([]byte(`{"models":[]} trailing`)); err == nil {
		t.Fatal("trailing catalog JSON accepted")
	}
}

func TestParseCodexCatalogRequiresModelsArray(t *testing.T) {
	for _, input := range []string{
		`{}`,
		`{"models":null}`,
		`{"models":{}}`,
		`{"models":"x"}`,
		`{"models":[{"slug":1}]}`,
	} {
		if _, err := parseCodexCatalog([]byte(input)); err == nil {
			t.Errorf("parseCodexCatalog(%s) succeeded, want malformed error", input)
		}
	}
	got, err := parseCodexCatalog([]byte(`{"models":[]}`))
	if err != nil || len(got) != 0 {
		t.Fatalf("empty models array = %#v, %v; want empty list without error", got, err)
	}
}

func TestModelDisplayNamesSanitizedAndBounded(t *testing.T) {
	longWords := strings.Repeat("word ", 100)
	codex, err := parseCodexCatalog([]byte(`{"models":[
		{"slug":"ctrl","display_name":"bad\u001b[31m\nname\u0000","visibility":"list","priority":1,"input_modalities":["image"]},
		{"slug":"empty","display_name":"\u0000\u001b[0m \t\n","visibility":"list","priority":2,"input_modalities":["image"]},
		{"slug":"blob","display_name":"` + strings.Repeat("a", 96) + `","visibility":"list","priority":3,"input_modalities":["image"]},
		{"slug":"words","display_name":"` + longWords + `","visibility":"list","priority":4,"input_modalities":["image"]}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(codex) != 4 {
		t.Fatalf("codex models = %#v", codex)
	}
	if codex[0].Name != "bad name" {
		t.Errorf("codex control name = %q, want %q", codex[0].Name, "bad name")
	}
	if codex[1].Name != "empty" {
		t.Errorf("codex empty name = %q, want slug fallback %q", codex[1].Name, "empty")
	}
	if codex[2].Name != "[redacted]" {
		t.Errorf("codex blob name = %q, want redacted", codex[2].Name)
	}
	if n := len([]rune(codex[3].Name)); n > 401 || !strings.HasPrefix(codex[3].Name, "…") {
		t.Errorf("codex long name is not bounded: %d runes, %q", n, codex[3].Name)
	}

	ids := []openCodeID{
		{provider: "p", model: "ctrl", full: "p/ctrl"},
		{provider: "p", model: "empty", full: "p/empty"},
		{provider: "p", model: "blob", full: "p/blob"},
		{provider: "p", model: "words", full: "p/words"},
	}
	metadata := map[string]openCodeProviderMetadata{"p": {Models: map[string]openCodeModelMetadata{
		"ctrl":  {Name: "bad\x1b[31m\nname\x00", Attachment: true},
		"empty": {Name: "\x00\x1b[0m \t\n", Attachment: true},
		"blob":  {Name: strings.Repeat("z", 96), Attachment: true},
		"words": {Name: longWords, Attachment: true},
	}}}
	openCode := intersectOpenCodeModels(ids, metadata)
	if len(openCode) != 4 {
		t.Fatalf("openCode models = %#v", openCode)
	}
	if openCode[0].Name != "bad name" {
		t.Errorf("openCode control name = %q, want %q", openCode[0].Name, "bad name")
	}
	if openCode[1].Name != "empty" {
		t.Errorf("openCode empty name = %q, want ID fallback %q", openCode[1].Name, "empty")
	}
	if openCode[2].Name != "[redacted]" {
		t.Errorf("openCode blob name = %q, want redacted", openCode[2].Name)
	}
	if n := len([]rune(openCode[3].Name)); n > 401 || !strings.HasPrefix(openCode[3].Name, "…") {
		t.Errorf("openCode long name is not bounded: %d runes, %q", n, openCode[3].Name)
	}
}
