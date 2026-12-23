//go:build !windows

package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/mcp"
	toolregistry "github.com/nathabonfim59/fazai/internal/tools"
)

const (
	liveOpenCodeImageEnv          = "FAZAI_LIVE_OPENCODE_IMAGE"
	liveOpenCodeAgentModelEnv     = "FAZAI_LIVE_AGENT_MODEL"
	liveOpenCodeCatalogEnv        = "FAZAI_LIVE_OPENCODE_CATALOG"
	liveOpenCodeTransportEnv      = "FAZAI_LIVE_OPENCODE_TRANSPORT"
	liveOpenCodeTransportACP      = "acp"
	liveOpenCodeTransportRun      = "run"
	liveOpenCodeRunMaxOutput      = 1 << 20
	liveOpenCodeFakeMCPEnv        = "FAZAI_LIVE_OPENCODE_FAKE_MCP"
	liveOpenCodeFakeMCPDirEnv     = "FAZAI_LIVE_OPENCODE_FAKE_MCP_MARKERS"
	liveOpenCodeFakeMCPCodeEnv    = "FAZAI_LIVE_OPENCODE_FAKE_MCP_CODE"
	liveOpenCodeCatalogPinned     = "pinned"
	liveOpenCodeCatalogBundled    = "bundled"
	liveOpenCodeProbeOutput       = "probe"
	liveOpenCodeProbeCapability   = "opencode-image-probe-capability"
	liveOpenCodeCatalogMaxBytes   = catalogMaxMetadataSize
	liveOpenCodeProbeRunTimeout   = 120 * time.Second
	liveOpenCodeMCPListMarker     = "tools/list\n"
	liveOpenCodeMCPCallMarker     = "screenshot\n"
	liveOpenCodeMCPExtraMarker    = "extra screenshot call\n"
	liveOpenCodeMCPBadCallMarker  = "unexpected MCP call\n"
	liveOpenCodeMCPListFile       = "list"
	liveOpenCodeMCPCallOneFile    = "call-screenshot-1"
	liveOpenCodeMCPCallTwoFile    = "call-screenshot-2"
	liveOpenCodeMCPExtraFile      = "call-screenshot-extra"
	liveOpenCodeMCPBadCallFile    = "call-unexpected"
	liveOpenCodeMCPUnexpectedText = "strict image probe rejected an unexpected MCP call"
	liveOpenCodeMCPExtraText      = "strict image probe rejected an extra screenshot call"
	liveOpenCodeMCPRecordText     = "strict image probe could not record the MCP call"
	liveOpenCodeMCPRunText        = "strict image probe screenshot failed"
	liveOpenCodeConfigEnv         = "FAZAI_LIVE_OPENCODE_CONFIG"
	liveOpenCodeConfigDefault     = "default-agent"
	liveOpenCodeConfigMinimal     = "minimal"
	liveOpenCodeTraceEnv          = "FAZAI_LIVE_OPENCODE_TRACE"
	liveOpenCodeTracePluginDir    = "trace-plugin"
	liveOpenCodeTraceHTTPFile     = "trace-http.ndjson"
	liveOpenCodeTraceWSFile       = "trace-ws.ndjson"
	liveOpenCodeTraceMaxRecords   = 16
	liveOpenCodeTraceMaxFileBytes = 8192
	liveOpenCodeTraceMaxLineBytes = 512
)

const (
	liveOpenCodeTraceReplacementNone          = "none"
	liveOpenCodeTraceReplacementUnsupported   = "unsupported-image-input"
	liveOpenCodeTraceReplacementInvalidBase64 = "invalid-image-base64"
	liveOpenCodeTraceIntegrationUnbound       = "<unbound>"
)

// liveOpenCodeCatalogURL is the exact v2.5 public catalog request (models-dev.ts catalogPath on
// the default source). The diagnostic fetch carries no credentials, cookies or user data.
const liveOpenCodeCatalogURL = "https://models.opencode.ai/experimental/v2.0/api.json?type=chat,decision,image,video,realtime,embedding,transcription&include=openai-codex,openai-chatgpt"

func init() {
	if os.Getenv(liveOpenCodeFakeMCPEnv) != "1" {
		return
	}
	if !validLiveOpenCodeFakeMCPArgv(os.Args) {
		os.Exit(2)
	}
	os.Exit(runLiveOpenCodeImageMCPChild())
}

func validLiveOpenCodeFakeMCPArgv(argv []string) bool {
	return len(argv) == 2 && argv[1] == "mcp"
}

const (
	liveOpenCodeDigitScale  = 16
	liveOpenCodeDigitWidth  = 5
	liveOpenCodeDigitHeight = 7
	liveOpenCodeDigitGap    = 2
	liveOpenCodeImageMargin = 24
)

var liveOpenCodeDigitGlyphs = [10][liveOpenCodeDigitHeight]string{
	{"01110", "10001", "10011", "10101", "11001", "10001", "01110"},
	{"00100", "01100", "00100", "00100", "00100", "00100", "01110"},
	{"01110", "10001", "00001", "00010", "00100", "01000", "11111"},
	{"11110", "00001", "00001", "01110", "00001", "00001", "11110"},
	{"00010", "00110", "01010", "10010", "11111", "00010", "00010"},
	{"11111", "10000", "11110", "00001", "00001", "10001", "01110"},
	{"00110", "01000", "10000", "11110", "10001", "10001", "01110"},
	{"11111", "00001", "00010", "00100", "01000", "01000", "01000"},
	{"01110", "10001", "10001", "01110", "10001", "10001", "01110"},
	{"01110", "10001", "10001", "01111", "00001", "00010", "01100"},
}

func newLiveOpenCodeImageCode() (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate image probe code: %w", err)
	}
	out := make([]byte, len(b))
	for i, v := range b {
		out[i] = byte('0' + v%10)
	}
	return string(out), nil
}

func validLiveOpenCodeImageCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

func liveOpenCodeImageSize(chars int) (int, int) {
	w := 2*liveOpenCodeImageMargin + chars*liveOpenCodeDigitWidth*liveOpenCodeDigitScale
	if chars > 1 {
		w += (chars - 1) * liveOpenCodeDigitGap * liveOpenCodeDigitScale
	}
	h := 2*liveOpenCodeImageMargin + liveOpenCodeDigitHeight*liveOpenCodeDigitScale
	return w, h
}

func renderLiveOpenCodeImage(code string) (*image.RGBA, error) {
	if !validLiveOpenCodeImageCode(code) {
		return nil, errors.New("image probe code must be exactly six digits")
	}
	w, h := liveOpenCodeImageSize(len(code))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: color.RGBA{R: 0, G: 0, B: 0, A: 0xff}}, image.Point{}, draw.Src)
	white := color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
	stride := (liveOpenCodeDigitWidth + liveOpenCodeDigitGap) * liveOpenCodeDigitScale
	for pos := 0; pos < len(code); pos++ {
		glyph := liveOpenCodeDigitGlyphs[code[pos]-'0']
		baseX := liveOpenCodeImageMargin + pos*stride
		for row, line := range glyph {
			for col, bit := range line {
				if bit != '1' {
					continue
				}
				x0 := baseX + col*liveOpenCodeDigitScale
				y0 := liveOpenCodeImageMargin + row*liveOpenCodeDigitScale
				for y := y0; y < y0+liveOpenCodeDigitScale; y++ {
					for x := x0; x < x0+liveOpenCodeDigitScale; x++ {
						img.SetRGBA(x, y, white)
					}
				}
			}
		}
	}
	return img, nil
}

func readLiveOpenCodeBitmapCode(img image.Image) (string, error) {
	chars := 6
	w, h := liveOpenCodeImageSize(chars)
	if img.Bounds().Dx() != w || img.Bounds().Dy() != h {
		return "", fmt.Errorf("image probe bitmap size = %dx%d, want %dx%d", img.Bounds().Dx(), img.Bounds().Dy(), w, h)
	}
	stride := (liveOpenCodeDigitWidth + liveOpenCodeDigitGap) * liveOpenCodeDigitScale
	var out strings.Builder
	for pos := 0; pos < chars; pos++ {
		matched := -1
		for digit := 0; digit < 10; digit++ {
			glyph := liveOpenCodeDigitGlyphs[digit]
			ok := true
			for row, line := range glyph {
				for col, bit := range line {
					x := liveOpenCodeImageMargin + pos*stride + col*liveOpenCodeDigitScale + liveOpenCodeDigitScale/2
					y := liveOpenCodeImageMargin + row*liveOpenCodeDigitScale + liveOpenCodeDigitScale/2
					c := color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
					on := int(c.R)+int(c.G)+int(c.B) > 3*0x80
					if on != (bit == '1') {
						ok = false
						break
					}
				}
				if !ok {
					break
				}
			}
			if ok {
				if matched != -1 {
					return "", errors.New("image probe bitmap digit is ambiguous")
				}
				matched = digit
			}
		}
		if matched == -1 {
			return "", fmt.Errorf("image probe bitmap digit %d is unreadable", pos)
		}
		out.WriteByte(byte('0' + matched))
	}
	return out.String(), nil
}

type liveOpenCodeImageScreen struct {
	output desktop.Output
	img    *image.RGBA
}

var _ desktop.Screen = (*liveOpenCodeImageScreen)(nil)

func newLiveOpenCodeImageScreen(code string) (*liveOpenCodeImageScreen, error) {
	img, err := renderLiveOpenCodeImage(code)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	return &liveOpenCodeImageScreen{
		output: desktop.Output{
			Name:    liveOpenCodeProbeOutput,
			Label:   "synthetic image probe",
			Logical: desktop.Rect{X: 0, Y: 0, W: float64(b.Dx()), H: float64(b.Dy())},
			Scale:   1,
			Focused: true,
		},
		img: img,
	}, nil
}

func (s *liveOpenCodeImageScreen) Outputs(ctx context.Context) ([]desktop.Output, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return []desktop.Output{s.output}, nil
}

func cloneLiveOpenCodeRGBA(src *image.RGBA) *image.RGBA {
	dst := image.NewRGBA(src.Bounds())
	copy(dst.Pix, src.Pix)
	return dst
}

func (s *liveOpenCodeImageScreen) Capture(ctx context.Context, output string) (desktop.Capture, error) {
	if err := ctx.Err(); err != nil {
		return desktop.Capture{}, err
	}
	if output != "" && output != s.output.Name {
		return desktop.Capture{}, fmt.Errorf("image probe has no output %q", output)
	}
	return desktop.Capture{Output: s.output, Image: cloneLiveOpenCodeRGBA(s.img)}, nil
}

func newLiveOpenCodeImageRegistry(code string) (*toolregistry.Registry, error) {
	screen, err := newLiveOpenCodeImageScreen(code)
	if err != nil {
		return nil, err
	}
	registry, err := toolregistry.New(toolregistry.Dependencies{Screen: screen})
	if err != nil {
		return nil, fmt.Errorf("build image probe tool registry: %w", err)
	}
	return registry, nil
}

type liveOpenCodeImageMCPMarkers struct {
	dir        string
	list       string
	callOne    string
	callTwo    string
	extra      string
	unexpected string
}

func newLiveOpenCodeImageMCPMarkers(dir string) liveOpenCodeImageMCPMarkers {
	return liveOpenCodeImageMCPMarkers{
		dir:        dir,
		list:       filepath.Join(dir, liveOpenCodeMCPListFile),
		callOne:    filepath.Join(dir, liveOpenCodeMCPCallOneFile),
		callTwo:    filepath.Join(dir, liveOpenCodeMCPCallTwoFile),
		extra:      filepath.Join(dir, liveOpenCodeMCPExtraFile),
		unexpected: filepath.Join(dir, liveOpenCodeMCPBadCallFile),
	}
}

func writeLiveOpenCodeMCPMarker(path, marker string) error {
	if err := os.WriteFile(path, []byte(marker), 0o600); err != nil {
		return fmt.Errorf("write fixed fake MCP marker: %w", err)
	}
	return nil
}

func createLiveOpenCodeMCPMarkerOnce(path, marker string) (bool, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("create fixed fake MCP marker: %w", err)
	}
	if _, err := f.Write([]byte(marker)); err != nil {
		_ = f.Close()
		return false, fmt.Errorf("write fixed fake MCP marker: %w", err)
	}
	if err := f.Close(); err != nil {
		return false, fmt.Errorf("close fixed fake MCP marker: %w", err)
	}
	return true, nil
}

func cloneLiveOpenCodeMCPTools(tools []mcp.Tool) []mcp.Tool {
	out := make([]mcp.Tool, len(tools))
	for i, tool := range tools {
		out[i] = tool
		out[i].InputSchema = append(json.RawMessage(nil), tool.InputSchema...)
	}
	return out
}

type liveOpenCodeImageMCPProxy struct {
	registry *toolregistry.Registry
	tools    []mcp.Tool
	code     string
	markers  liveOpenCodeImageMCPMarkers
	cancel   context.CancelFunc
	mu       sync.Mutex
}

func newLiveOpenCodeImageMCPProxy(registry *toolregistry.Registry, code, markerDir string, cancel context.CancelFunc) *liveOpenCodeImageMCPProxy {
	if cancel == nil {
		cancel = func() {}
	}
	tools := registry.List()
	return &liveOpenCodeImageMCPProxy{
		registry: registry,
		tools:    cloneLiveOpenCodeMCPTools(tools),
		code:     code,
		markers:  newLiveOpenCodeImageMCPMarkers(markerDir),
		cancel:   cancel,
	}
}

func (p *liveOpenCodeImageMCPProxy) ListTools(ctx context.Context) ([]mcp.Tool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := writeLiveOpenCodeMCPMarker(p.markers.list, liveOpenCodeMCPListMarker); err != nil {
		return nil, err
	}
	return cloneLiveOpenCodeMCPTools(p.tools), nil
}

func validLiveOpenCodeScreenshotArguments(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return false
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return false
	}
	for name, value := range args {
		if name != "output" {
			return false
		}
		var output string
		if err := json.Unmarshal(value, &output); err != nil || output != liveOpenCodeProbeOutput {
			return false
		}
	}
	return true
}

func recordLiveOpenCodeMCPViolation(path, marker string) error {
	_, err := createLiveOpenCodeMCPMarkerOnce(path, marker)
	return err
}

func (p *liveOpenCodeImageMCPProxy) rejectUnexpected() (mcp.CallResult, error) {
	err := recordLiveOpenCodeMCPViolation(p.markers.unexpected, liveOpenCodeMCPBadCallMarker)
	p.cancel()
	if err != nil {
		return mcp.CallResult{}, errors.New(liveOpenCodeMCPRecordText)
	}
	return mcp.CallResult{}, errors.New(liveOpenCodeMCPUnexpectedText)
}

func liveOpenCodeScreenshotSuccessMarkerExists(path string) (bool, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("check fixed fake MCP screenshot marker: %w", err)
	}
	return true, nil
}

func (p *liveOpenCodeImageMCPProxy) screenshotSuccessCount() (int, error) {
	one, err := liveOpenCodeScreenshotSuccessMarkerExists(p.markers.callOne)
	if err != nil {
		return 0, err
	}
	two, err := liveOpenCodeScreenshotSuccessMarkerExists(p.markers.callTwo)
	if err != nil {
		return 0, err
	}
	count := 0
	if one {
		count++
	}
	if two {
		count++
	}
	if two && !one {
		return 0, errors.New("fixed fake MCP screenshot markers are inconsistent")
	}
	return count, nil
}

func (p *liveOpenCodeImageMCPProxy) recordScreenshotSuccess() error {
	one, err := liveOpenCodeScreenshotSuccessMarkerExists(p.markers.callOne)
	if err != nil {
		return err
	}
	path := p.markers.callOne
	if one {
		path = p.markers.callTwo
	}
	created, err := createLiveOpenCodeMCPMarkerOnce(path, liveOpenCodeMCPCallMarker)
	if err != nil {
		return err
	}
	if !created {
		return errors.New("fixed fake MCP screenshot marker already exists")
	}
	return nil
}

func (p *liveOpenCodeImageMCPProxy) rejectExtraScreenshot() (mcp.CallResult, error) {
	err := recordLiveOpenCodeMCPViolation(p.markers.extra, liveOpenCodeMCPExtraMarker)
	p.cancel()
	if err != nil {
		return mcp.CallResult{}, errors.New(liveOpenCodeMCPRecordText)
	}
	return mcp.CallResult{}, errors.New(liveOpenCodeMCPExtraText)
}

func (p *liveOpenCodeImageMCPProxy) failScreenshotRun() (mcp.CallResult, error) {
	p.cancel()
	return mcp.CallResult{}, errors.New(liveOpenCodeMCPRunText)
}

func (p *liveOpenCodeImageMCPProxy) CallTool(ctx context.Context, params mcp.CallParams) (mcp.CallResult, error) {
	if err := ctx.Err(); err != nil {
		return mcp.CallResult{}, err
	}
	if params.Name != "screenshot" || !validLiveOpenCodeScreenshotArguments(params.Arguments) {
		return p.rejectUnexpected()
	}
	// Serializing the two permitted calls makes the success count exact even when the MCP
	// server dispatches concurrent requests. The markers mean completed, validated image/png
	// results, never merely attempted calls.
	p.mu.Lock()
	defer p.mu.Unlock()
	successes, err := p.screenshotSuccessCount()
	if err != nil {
		p.cancel()
		return mcp.CallResult{}, errors.New(liveOpenCodeMCPRecordText)
	}
	if successes >= 2 {
		return p.rejectExtraScreenshot()
	}
	prepared, err := p.registry.Prepare(ctx, params.Name, params.Arguments)
	if err != nil {
		return p.failScreenshotRun()
	}
	result, err := prepared.Run(ctx)
	if err != nil {
		return p.failScreenshotRun()
	}
	if err := validateLiveOpenCodeScreenshotResult(result, p.code); err != nil {
		return p.failScreenshotRun()
	}
	if err := p.recordScreenshotSuccess(); err != nil {
		p.cancel()
		return mcp.CallResult{}, errors.New(liveOpenCodeMCPRecordText)
	}
	return result, nil
}

func runLiveOpenCodeImageMCPChild() int {
	code := os.Getenv(liveOpenCodeFakeMCPCodeEnv)
	if !validLiveOpenCodeImageCode(code) {
		return 2
	}
	markerDir := os.Getenv(liveOpenCodeFakeMCPDirEnv)
	if markerDir == "" {
		return 2
	}
	registry, err := newLiveOpenCodeImageRegistry(code)
	if err != nil {
		return 2
	}
	serveCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proxy := newLiveOpenCodeImageMCPProxy(registry, code, markerDir, cancel)
	if err := mcp.Serve(serveCtx, os.Stdin, os.Stdout, proxy); err != nil {
		return 2
	}
	return 0
}

func newLiveOpenCodeImageMCPWrapper(t *testing.T, code string) (string, liveOpenCodeImageMCPMarkers) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	markerDir := filepath.Join(dir, "markers")
	if err := os.Mkdir(markerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	markers := newLiveOpenCodeImageMCPMarkers(markerDir)
	exe := filepath.Join(dir, "fazai-mcp")
	script := fmt.Sprintf("#!/bin/sh\n%s=1 %s=%s %s=%s exec %s \"$@\"\n",
		liveOpenCodeFakeMCPEnv,
		liveOpenCodeFakeMCPDirEnv, shellQuote(markerDir),
		liveOpenCodeFakeMCPCodeEnv, shellQuote(code),
		shellQuote(self))
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return exe, markers
}

func checkLiveOpenCodeMCPMarker(path, want string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("lstat fixed fake MCP marker: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("fixed fake MCP marker is not a regular file")
	}
	if info.Mode().Perm() != 0o600 {
		return fmt.Errorf("fixed fake MCP marker mode = %v, want 0600", info.Mode().Perm())
	}
	if info.Size() != int64(len(want)) {
		return fmt.Errorf("fixed fake MCP marker size = %d, want %d", info.Size(), len(want))
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read fixed fake MCP marker: %w", err)
	}
	if string(raw) != want {
		return errors.New("fixed fake MCP marker content mismatch")
	}
	return nil
}

func optionalLiveOpenCodeMCPMarker(path, want string) (bool, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err := checkLiveOpenCodeMCPMarker(path, want); err != nil {
		return false, err
	}
	return true, nil
}

type liveOpenCodeMCPMarkerState struct {
	list       bool
	calls      int
	extra      bool
	unexpected bool
}

func inspectLiveOpenCodeMCPMarkers(markers liveOpenCodeImageMCPMarkers) (liveOpenCodeMCPMarkerState, error) {
	var state liveOpenCodeMCPMarkerState
	var err error
	if state.list, err = optionalLiveOpenCodeMCPMarker(markers.list, liveOpenCodeMCPListMarker); err != nil {
		return state, err
	}
	one, err := optionalLiveOpenCodeMCPMarker(markers.callOne, liveOpenCodeMCPCallMarker)
	if err != nil {
		return state, err
	}
	two, err := optionalLiveOpenCodeMCPMarker(markers.callTwo, liveOpenCodeMCPCallMarker)
	if err != nil {
		return state, err
	}
	if one {
		state.calls++
	}
	if two {
		state.calls++
	}
	if two && !one {
		return state, errors.New("second screenshot marker exists without the first")
	}
	if state.extra, err = optionalLiveOpenCodeMCPMarker(markers.extra, liveOpenCodeMCPExtraMarker); err != nil {
		return state, err
	}
	if state.unexpected, err = optionalLiveOpenCodeMCPMarker(markers.unexpected, liveOpenCodeMCPBadCallMarker); err != nil {
		return state, err
	}
	entries, err := os.ReadDir(markers.dir)
	if err != nil {
		return state, fmt.Errorf("read fixed fake MCP marker directory: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	want := []string{}
	if state.list {
		want = append(want, liveOpenCodeMCPListFile)
	}
	if one {
		want = append(want, liveOpenCodeMCPCallOneFile)
	}
	if two {
		want = append(want, liveOpenCodeMCPCallTwoFile)
	}
	if state.extra {
		want = append(want, liveOpenCodeMCPExtraFile)
	}
	if state.unexpected {
		want = append(want, liveOpenCodeMCPBadCallFile)
	}
	sort.Strings(names)
	sort.Strings(want)
	if !reflect.DeepEqual(names, want) {
		return state, errors.New("fixed fake MCP marker files differ from the expected set")
	}
	return state, nil
}

func upsertLiveOpenCodeEnv(env []string, key, value string) []string {
	out := append([]string(nil), env...)
	for i, kv := range out {
		k, _, ok := strings.Cut(kv, "=")
		if ok && k == key {
			out[i] = key + "=" + value
			return out
		}
	}
	return append(out, key+"="+value)
}

func fetchLiveOpenCodeCatalog(ctx context.Context, doer catalogHTTPDoer, url string, maxBytes int64) ([]byte, error) {
	if doer == nil {
		doer = &http.Client{Timeout: catalogHTTPTimeout}
	}
	if maxBytes <= 0 {
		maxBytes = liveOpenCodeCatalogMaxBytes
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build OpenCode catalog request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "fazai")
	resp, err := doer.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("fetch OpenCode catalog: %w", ctx.Err())
		}
		return nil, errors.New("fetch OpenCode catalog: request failed")
	}
	if resp == nil || resp.Body == nil {
		return nil, errors.New("fetch OpenCode catalog: response is incomplete")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch OpenCode catalog: HTTP status %d", resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return nil, errors.New("fetch OpenCode catalog: response is too large")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("read OpenCode catalog: %w", ctx.Err())
		}
		return nil, errors.New("read OpenCode catalog: response failed")
	}
	if int64(len(body)) > maxBytes {
		return nil, errors.New("fetch OpenCode catalog: response is too large")
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return nil, errors.New("fetch OpenCode catalog: response is not a JSON object")
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("fetch OpenCode catalog: %w", err)
	}
	return body, nil
}

func applyLiveOpenCodeCatalogDiagnostic(ctx context.Context, spec *openCodeLaunchSpec, mode string, doer catalogHTTPDoer, url string) error {
	switch mode {
	case "":
		return nil
	case liveOpenCodeCatalogBundled:
		spec.env = upsertLiveOpenCodeEnv(spec.env, "OPENCODE_DISABLE_MODELS_FETCH", "1")
		return nil
	case liveOpenCodeCatalogPinned:
		if filepath.Base(spec.cwd) != "cwd" {
			return errors.New("OpenCode image probe launch cwd is not the private cwd")
		}
		if url == "" {
			url = liveOpenCodeCatalogURL
		}
		catalog, err := fetchLiveOpenCodeCatalog(ctx, doer, url, liveOpenCodeCatalogMaxBytes)
		if err != nil {
			return err
		}
		path := filepath.Join(filepath.Dir(spec.cwd), "models-catalog.json")
		if err := writeOpenCodeConfig(path, catalog); err != nil {
			return fmt.Errorf("write pinned OpenCode catalog in the private root: %w", err)
		}
		spec.env = upsertLiveOpenCodeEnv(spec.env, "OPENCODE_MODELS_PATH", path)
		spec.env = upsertLiveOpenCodeEnv(spec.env, "OPENCODE_DISABLE_MODELS_FETCH", "1")
		return nil
	default:
		return errors.New("unknown OpenCode image probe catalog diagnostic")
	}
}

func prepareLiveOpenCodeImageLaunch(ctx context.Context, opts Options, mode string, doer catalogHTTPDoer) (*openCodeLaunchSpec, error) {
	spec, err := prepareOpenCodeLaunch(ctx, opts)
	if err != nil {
		return nil, err
	}
	if err := applyLiveOpenCodeCatalogDiagnostic(ctx, spec, mode, doer, liveOpenCodeCatalogURL); err != nil {
		cleanupErr := error(nil)
		if spec.cleanup != nil {
			cleanupErr = spec.cleanup()
		}
		if cleanupErr != nil {
			return nil, errors.Join(err, fmt.Errorf("clean up OpenCode image probe session: %w", cleanupErr))
		}
		return nil, err
	}
	return spec, nil
}

func liveOpenCodeCatalogMode() (string, error) {
	mode := os.Getenv(liveOpenCodeCatalogEnv)
	switch mode {
	case "", liveOpenCodeCatalogPinned, liveOpenCodeCatalogBundled:
		return mode, nil
	default:
		return "", errors.New("unknown catalog diagnostic")
	}
}

func liveOpenCodeTransportMode() (string, error) {
	mode := os.Getenv(liveOpenCodeTransportEnv)
	switch mode {
	case "", liveOpenCodeTransportACP:
		return liveOpenCodeTransportACP, nil
	case liveOpenCodeTransportRun:
		return liveOpenCodeTransportRun, nil
	default:
		return "", errors.New("unknown OpenCode image probe transport")
	}
}

func liveOpenCodeConfigMode() (string, error) {
	mode := os.Getenv(liveOpenCodeConfigEnv)
	switch mode {
	case "", liveOpenCodeConfigDefault, liveOpenCodeConfigMinimal:
		return mode, nil
	default:
		return "", errors.New("unknown OpenCode image probe config diagnostic")
	}
}

func liveOpenCodeTraceMode() (bool, error) {
	switch value := os.Getenv(liveOpenCodeTraceEnv); value {
	case "", "0":
		return false, nil
	case "1":
		return true, nil
	default:
		return false, errors.New("unknown OpenCode image probe trace setting")
	}
}

func liveOpenCodeSessionConfigPath(spec *openCodeLaunchSpec) (string, error) {
	if spec == nil || filepath.Base(spec.cwd) != "cwd" {
		return "", errors.New("OpenCode image probe launch cwd is not the private cwd")
	}
	path := filepath.Join(filepath.Dir(spec.cwd), "config", "opencode.json")
	if envValue(spec.env, "OPENCODE_CONFIG") != path {
		return "", errors.New("OpenCode image probe session config path is not the generated private config")
	}
	return path, nil
}

func liveOpenCodeProbePolicyPresent(policies []any, action, resource, effect string) bool {
	for _, item := range policies {
		rule, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if rule["action"] == action && rule["resource"] == resource && rule["effect"] == effect {
			return true
		}
	}
	return false
}

func decodeLiveOpenCodeProbeConfig(raw []byte) (map[string]any, error) {
	if len(raw) == 0 || len(raw) > 1<<20 {
		return nil, errors.New("OpenCode image probe session config has an invalid size")
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil || cfg == nil {
		return nil, errors.New("OpenCode image probe session config is not a JSON object")
	}
	if cfg["share"] != "disabled" {
		return nil, errors.New("OpenCode image probe session config does not disable sharing")
	}
	permissions, ok := cfg["permissions"].([]any)
	if !ok || len(permissions) != 2 {
		return nil, errors.New("OpenCode image probe session config permissions are malformed")
	}
	for i, want := range [][3]string{{"*", "*", "deny"}, {"fazai_*", "*", "allow"}} {
		rule, ok := permissions[i].(map[string]any)
		if !ok || rule["action"] != want[0] || rule["resource"] != want[1] || rule["effect"] != want[2] {
			return nil, errors.New("OpenCode image probe session config permissions differ from the generated isolation")
		}
	}
	policies, ok := cfg["policies"].([]any)
	if !ok {
		return nil, errors.New("OpenCode image probe session config policies are malformed")
	}
	for _, want := range [][3]string{
		{"tool.use", "*", "deny"},
		{"tool.use", "fazai_*:*", "allow"},
		{"plugin.use", "*", "deny"},
		{"skill.use", "*", "deny"},
		{"mcp.use", "*", "deny"},
		{"mcp.use", "fazai", "allow"},
		{"websearch.use", "*", "deny"},
		{"integration.connect", "*", "deny"},
	} {
		if !liveOpenCodeProbePolicyPresent(policies, want[0], want[1], want[2]) {
			return nil, errors.New("OpenCode image probe session config policies differ from the generated isolation")
		}
	}
	mcpConfig, ok := cfg["mcp"].(map[string]any)
	if !ok {
		return nil, errors.New("OpenCode image probe session config MCP isolation is malformed")
	}
	servers, ok := mcpConfig["servers"].(map[string]any)
	if !ok || len(servers) != 1 {
		return nil, errors.New("OpenCode image probe session config does not contain exactly one MCP server")
	}
	if _, ok := servers["fazai"].(map[string]any); !ok {
		return nil, errors.New("OpenCode image probe session config MCP server is not fazai")
	}
	return cfg, nil
}

func transformLiveOpenCodeProbeConfig(raw []byte, mode string) ([]byte, error) {
	cfg, err := decodeLiveOpenCodeProbeConfig(raw)
	if err != nil {
		return nil, err
	}
	switch mode {
	case liveOpenCodeConfigDefault:
		agents, ok := cfg["agents"].(map[string]any)
		if !ok {
			return nil, errors.New("OpenCode image probe generated agents are malformed")
		}
		if _, ok := agents["fazai"]; !ok {
			return nil, errors.New("OpenCode image probe generated config has no custom fazai agent")
		}
		delete(agents, "fazai")
		// v2.5 config agent overrides patch built-ins in place. Removing the build entry leaves
		// the normal visible built-in primary instead of a partial hidden=false overlay.
		delete(agents, "build")
		cfg["default_agent"] = "build"
		if len(agents) == 0 {
			delete(cfg, "agents")
		}
	case liveOpenCodeConfigMinimal:
		// Keep the generated feature-disable and policy isolation unchanged. The minimal bisect
		// removes only the custom/default agent layer and the experimental flag block, including
		// media_blob, so upstream defaults decide those request-lowering behaviors.
		delete(cfg, "agents")
		delete(cfg, "default_agent")
		delete(cfg, "experimental")
	default:
		return nil, errors.New("unknown OpenCode image probe config diagnostic")
	}
	out, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.New("encode OpenCode image probe diagnostic config failed")
	}
	return out, nil
}

func replaceLiveOpenCodeProbeConfig(path string, content []byte) error {
	st, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("lstat OpenCode image probe session config: %w", err)
	}
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
		return errors.New("OpenCode image probe session config is not a regular 0600 file")
	}
	tmp := path + ".new"
	if err := writeOpenCodeConfig(tmp, content); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace OpenCode image probe session config: %w", err)
	}
	return nil
}

func applyLiveOpenCodeConfigMode(spec *openCodeLaunchSpec, mode string) error {
	if mode == "" {
		return nil
	}
	path, err := liveOpenCodeSessionConfigPath(spec)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read OpenCode image probe session config: %w", err)
	}
	out, err := transformLiveOpenCodeProbeConfig(raw, mode)
	if err != nil {
		return err
	}
	return replaceLiveOpenCodeProbeConfig(path, out)
}

func validLiveOpenCodeTracePolicyPath(path string) bool {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	for _, r := range path {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
		switch r {
		case '*', '?', '[', ']', '{', '}', '\\':
			return false
		}
	}
	return true
}

const liveOpenCodeTracePackageJSON = `{
  "name": "fazai-opencode-image-trace",
  "version": "0.0.0",
  "private": true,
  "type": "module",
  "exports": {
    ".": "./server.js",
    "./server": "./server.js"
  }
}
`

// liveOpenCodeTracePluginJS is intentionally dependency-free: v2.5.0 core/src/plugin/module.ts
// accepts a default {id,setup} object, so the probe does not import @opencode/plugin or any npm code.
const liveOpenCodeTracePluginJS = `import { appendFile, lstat } from "node:fs/promises"
import { Buffer } from "node:buffer"
import path from "node:path"

const maxBodyBytes = 32 * 1024 * 1024
const maxRecords = 16
const maxFileBytes = 8192
const maxLineBytes = 512
const safeID = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/
const safeModelID = /^[A-Za-z0-9][A-Za-z0-9._/-]{0,191}$/
const pngBinary = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a])
const pngBase64 = Buffer.from("iVBORw0KGgo", "ascii")
const pngMIME = Buffer.from("image/png", "ascii")
const replacements = [
  ["unsupported-image-input", Buffer.from("ERROR: Cannot read image (this model does not support image input). Inform the user.", "ascii")],
  ["invalid-image-base64", Buffer.from("ERROR: Cannot read image (the image data is empty or not valid base64). Inform the user.", "ascii")],
]

function fail(message) {
  throw new Error("fazai image trace: " + message)
}

function countBytes(haystack, needle) {
  let count = 0
  let offset = 0
  for (;;) {
    const at = haystack.indexOf(needle, offset)
    if (at === -1) return count
    count++
    offset = at + needle.length
  }
}

function traceOptions(options) {
  if (typeof options !== "object" || options === null || Array.isArray(options)) fail("plugin options are malformed")
  const keys = Object.keys(options).sort()
  if (keys.length !== 2 || keys[0] !== "http" || keys[1] !== "ws") fail("plugin options are malformed")
  const out = { http: options.http, ws: options.ws }
  for (const [kind, file] of Object.entries(out)) {
    const want = kind === "http" ? "trace-http.ndjson" : "trace-ws.ndjson"
    if (typeof file !== "string" || !path.isAbsolute(file) || path.basename(file) !== want || file.includes("\0")) {
      fail("trace output path is malformed")
    }
  }
  if (out.http === out.ws || path.dirname(out.http) !== path.dirname(out.ws)) fail("trace output paths are malformed")
  return out
}

async function verifyEmptyTraceFile(file) {
  let st
  try {
    st = await lstat(file)
  } catch {
    fail("trace output is missing")
  }
  if (!st.isFile() || (st.mode & 0o777) !== 0o600 || st.size !== 0) fail("trace output is not an empty private 0600 file")
}

async function readBoundedBody(request) {
  if (!request || typeof request.clone !== "function") fail("HTTP request hook event is malformed")
  const clone = request.clone()
  if (!clone.body || typeof clone.body.getReader !== "function") fail("HTTP request body cannot be cloned")
  const reader = clone.body.getReader()
  const chunks = []
  let total = 0
  for (;;) {
    const part = await reader.read()
    if (part.done) break
    if (!(part.value instanceof Uint8Array)) fail("HTTP request body chunk is malformed")
    total += part.value.byteLength
    if (total > maxBodyBytes) {
      // Cancelling one branch of a body tee can wait on its sibling. Cancel without awaiting so
      // the hook cannot hang inside the provider's cloned request pipeline.
      void reader.cancel().catch(() => {})
      fail("HTTP request body exceeds the fixed trace bound")
    }
    chunks.push(part.value)
  }
  if (total === 0) fail("HTTP request body is empty")
  return Buffer.concat(chunks, total)
}

function inspectPayload(bytes) {
  const binaryPNG = bytes.indexOf(pngBinary) !== -1
  const mimePNG = bytes.indexOf(pngMIME) !== -1
  const base64PNG = bytes.indexOf(pngBase64) !== -1
  let replacement = "none"
  let replacementCount = 0
  for (const [name, exact] of replacements) {
    const count = countBytes(bytes, exact)
    if (count > 1) fail("fixed image replacement is ambiguous")
    if (count === 1) {
      replacementCount++
      replacement = name
    }
  }
  if (replacementCount > 1) fail("fixed image replacement is ambiguous")
  return { png: binaryPNG || (mimePNG && base64PNG), replacement }
}

function validEventIDs(event) {
  if (!event || event.kind !== "primary") return undefined
  if (!event.model) fail("trace model reference is unsupported")
  if (event.model.variant !== undefined && (typeof event.model.variant !== "string" || !safeID.test(event.model.variant))) {
    fail("trace model variant is unsafe or malformed")
  }
  const ids = {
    providerID: event.model.providerID,
    modelID: event.model.id,
    agentID: event.agent,
  }
  if (typeof ids.providerID !== "string" || typeof ids.modelID !== "string" || typeof ids.agentID !== "string") {
    fail("trace event IDs are unsafe or malformed")
  }
  if (!safeID.test(ids.providerID) || !safeModelID.test(ids.modelID) || !safeID.test(ids.agentID)) {
    fail("trace event IDs are unsafe or malformed")
  }
  return ids
}

async function registryIDs(ctx, ids) {
  const models = await ctx.model.list()
  if (!models || !Array.isArray(models.data)) fail("model registry response is malformed")
  const matches = models.data.filter((model) => model && model.providerID === ids.providerID && model.id === ids.modelID)
  if (matches.length !== 1) fail("effective trace model is absent or ambiguous")
  const input = matches[0].capabilities && matches[0].capabilities.input
  if (!Array.isArray(input) || input.some((item) => typeof item !== "string")) fail("effective model capabilities are malformed")
  const providerAnswer = await ctx.provider.get({ providerID: ids.providerID })
  const provider = providerAnswer && providerAnswer.data
  if (!provider || provider.id !== ids.providerID) fail("effective trace provider is absent or malformed")
  const integrationID = provider.integrationID === undefined ? "<unbound>" : provider.integrationID
  if (typeof integrationID !== "string") fail("effective integration ID is unsafe or malformed")
  if (integrationID !== "<unbound>" && !safeID.test(integrationID)) fail("effective integration ID is unsafe or malformed")
  return {
    integrationID,
    vision: input.some((item) => item.startsWith("image")),
  }
}

async function appendTrace(ctx, state, file, event, bytes) {
  const ids = validEventIDs(event)
  if (ids === undefined) return
  const registry = await registryIDs(ctx, ids)
  const inspected = inspectPayload(bytes)
  const record = {
    providerID: ids.providerID,
    modelID: ids.modelID,
    agentID: ids.agentID,
    integrationID: registry.integrationID,
    vision: registry.vision,
    png: inspected.png,
    replacement: inspected.replacement,
  }
  const text = JSON.stringify(record)
  if (text.length > maxLineBytes) fail("trace record exceeds the fixed line bound")
  const line = text + "\n"
  const previous = state.queues.get(file) ?? Promise.resolve()
  const next = previous.then(async () => {
    // The per-file queue serializes hooks that overlap across model requests. Reserve the fixed
    // record slot inside that critical section; a later write failure may burn the slot, never
    // exceed the bound.
    const count = state.counts.get(file) ?? 0
    if (count >= maxRecords) fail("trace record count exceeds the fixed bound")
    state.counts.set(file, count + 1)
    const st = await lstat(file)
    if (!st.isFile() || (st.mode & 0o777) !== 0o600) fail("trace output is not a private 0600 file")
    if (st.size + line.length > maxFileBytes) fail("trace output exceeds the fixed size bound")
    await appendFile(file, line, { mode: 0o600 })
  })
  state.queues.set(file, next.catch(() => {}))
  await next
}

async function disposeAll(registrations) {
  for (const registration of registrations.splice(0)) await registration.dispose()
}

export default {
  id: "fazai-opencode-image-trace",
  async setup(ctx) {
    if (!ctx || !ctx.session || typeof ctx.session.hook !== "function" || !ctx.model || typeof ctx.model.list !== "function" || !ctx.provider || typeof ctx.provider.get !== "function") {
      fail("plugin context is malformed")
    }
    const files = traceOptions(ctx.options)
    await verifyEmptyTraceFile(files.http)
    await verifyEmptyTraceFile(files.ws)
    const state = { counts: new Map(), queues: new Map() }
    const registrations = []
    try {
      registrations.push(await ctx.session.hook("http.request", async (event) => {
        if (!event || event.kind !== "primary") return
        const bytes = await readBoundedBody(event.request)
        await appendTrace(ctx, state, files.http, event, bytes)
      }))
      registrations.push(await ctx.session.hook("experimental.ws.send", async (event) => {
        if (!event || event.kind !== "primary") return
        if (typeof event.frame !== "string" || event.frame.length === 0 || event.frame.length > maxBodyBytes) fail("WebSocket frame is missing or exceeds the fixed trace bound")
        const bytes = Buffer.from(event.frame, "utf8")
        if (bytes.byteLength > maxBodyBytes) fail("WebSocket frame exceeds the fixed trace bound")
        await appendTrace(ctx, state, files.ws, event, bytes)
      }))
    } catch (error) {
      await disposeAll(registrations)
      throw error
    }
    return async () => {
      await disposeAll(registrations)
    }
  },
}
`

func liveOpenCodeTraceConfig(raw []byte, pluginDir, httpTrace, wsTrace string) ([]byte, error) {
	for _, candidate := range []string{pluginDir, httpTrace, wsTrace} {
		if !validLiveOpenCodeTracePolicyPath(candidate) {
			return nil, errors.New("OpenCode image probe trace path cannot be represented as an exact safe policy path")
		}
	}
	if httpTrace == wsTrace || filepath.Dir(httpTrace) != filepath.Dir(wsTrace) || filepath.Dir(pluginDir) != filepath.Dir(httpTrace) {
		return nil, errors.New("OpenCode image probe trace paths are not sibling fixed private paths")
	}
	cfg, err := decodeLiveOpenCodeProbeConfig(raw)
	if err != nil {
		return nil, err
	}
	plugins, ok := cfg["plugins"].([]any)
	if !ok || len(plugins) != 0 {
		return nil, errors.New("OpenCode image probe generated plugins are not empty")
	}
	policies, ok := cfg["policies"].([]any)
	if !ok {
		return nil, errors.New("OpenCode image probe session config policies are malformed")
	}
	cfg["plugins"] = []any{map[string]any{
		"package": pluginDir,
		"options": map[string]any{"http": httpTrace, "ws": wsTrace},
	}}
	// v2.5.0 core/src/plugin/module.ts uses findLast over policy order. This exact local path
	// allow must therefore follow the generated blanket plugin.use deny.
	cfg["policies"] = append(policies, map[string]any{"action": "plugin.use", "resource": pluginDir, "effect": "allow"})
	out, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.New("encode OpenCode image probe trace config failed")
	}
	return out, nil
}

func installLiveOpenCodeTrace(spec *openCodeLaunchSpec) error {
	path, err := liveOpenCodeSessionConfigPath(spec)
	if err != nil {
		return err
	}
	root := filepath.Dir(spec.cwd)
	if err := verifyPrivateRoot(root); err != nil {
		return fmt.Errorf("verify OpenCode image probe private root for trace plugin: %w", err)
	}
	pluginDir := filepath.Join(root, liveOpenCodeTracePluginDir)
	httpTrace := filepath.Join(root, liveOpenCodeTraceHTTPFile)
	wsTrace := filepath.Join(root, liveOpenCodeTraceWSFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read OpenCode image probe session config for trace plugin: %w", err)
	}
	out, err := liveOpenCodeTraceConfig(raw, pluginDir, httpTrace, wsTrace)
	if err != nil {
		return err
	}
	if err := os.Mkdir(pluginDir, 0o700); err != nil {
		return fmt.Errorf("create OpenCode image trace plugin directory: %w", err)
	}
	if err := os.Chmod(pluginDir, 0o700); err != nil {
		return fmt.Errorf("secure OpenCode image trace plugin directory: %w", err)
	}
	if err := verifyPrivateRoot(pluginDir); err != nil {
		return fmt.Errorf("verify OpenCode image trace plugin directory: %w", err)
	}
	for file, content := range map[string]string{
		filepath.Join(pluginDir, "package.json"): liveOpenCodeTracePackageJSON,
		filepath.Join(pluginDir, "server.js"):    liveOpenCodeTracePluginJS,
		httpTrace:                                "",
		wsTrace:                                  "",
	} {
		if err := writeOpenCodeConfig(file, []byte(content)); err != nil {
			return fmt.Errorf("write OpenCode image trace private file: %w", err)
		}
	}

	return replaceLiveOpenCodeProbeConfig(path, out)
}

type liveOpenCodeTraceRecord struct {
	ProviderID    string `json:"providerID"`
	ModelID       string `json:"modelID"`
	AgentID       string `json:"agentID"`
	IntegrationID string `json:"integrationID"`
	Vision        bool   `json:"vision"`
	PNG           bool   `json:"png"`
	Replacement   string `json:"replacement"`
}

type liveOpenCodeTraceEvidence struct {
	http []liveOpenCodeTraceRecord
	ws   []liveOpenCodeTraceRecord
}

var (
	liveOpenCodeTraceSafeIDPattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	liveOpenCodeTraceSafeModelIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,191}$`)
)

func validLiveOpenCodeTraceReplacement(value string) bool {
	switch value {
	case liveOpenCodeTraceReplacementNone, liveOpenCodeTraceReplacementUnsupported, liveOpenCodeTraceReplacementInvalidBase64:
		return true
	default:
		return false
	}
}

func liveOpenCodeTraceObjectFields(line string) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(strings.NewReader(line))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("OpenCode image trace record is malformed")
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return nil, errors.New("OpenCode image trace record is malformed")
		}
		key, ok := keyToken.(string)
		if !ok || key == "" || fields[key] != nil {
			return nil, errors.New("OpenCode image trace record is malformed")
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, errors.New("OpenCode image trace record is malformed")
		}
		fields[key] = raw
	}
	token, err = decoder.Token()
	if err != nil || token != json.Delim('}') {
		return nil, errors.New("OpenCode image trace record is malformed")
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, errors.New("OpenCode image trace record is malformed")
	}
	return fields, nil
}

func liveOpenCodeTraceStringField(fields map[string]json.RawMessage, key string) (string, bool) {
	raw, ok := fields[key]
	if !ok {
		return "", false
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", false
	}
	return value, true
}

func liveOpenCodeTraceBoolField(fields map[string]json.RawMessage, key string) (bool, bool) {
	raw, ok := fields[key]
	if !ok {
		return false, false
	}
	switch string(raw) {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

func parseLiveOpenCodeTraceRecord(line string) (liveOpenCodeTraceRecord, error) {
	var record liveOpenCodeTraceRecord
	if line == "" || len(line) > liveOpenCodeTraceMaxLineBytes {
		return record, errors.New("OpenCode image trace record is malformed")
	}
	fields, err := liveOpenCodeTraceObjectFields(line)
	if err != nil {
		return record, err
	}
	want := []string{"providerID", "modelID", "agentID", "integrationID", "vision", "png", "replacement"}
	if len(fields) != len(want) {
		return record, errors.New("OpenCode image trace record is malformed")
	}
	for _, key := range want {
		if fields[key] == nil {
			return record, errors.New("OpenCode image trace record is malformed")
		}
	}
	var ok bool
	if record.ProviderID, ok = liveOpenCodeTraceStringField(fields, "providerID"); !ok {
		return record, errors.New("OpenCode image trace record is malformed")
	}
	if record.ModelID, ok = liveOpenCodeTraceStringField(fields, "modelID"); !ok {
		return record, errors.New("OpenCode image trace record is malformed")
	}
	if record.AgentID, ok = liveOpenCodeTraceStringField(fields, "agentID"); !ok {
		return record, errors.New("OpenCode image trace record is malformed")
	}
	if record.IntegrationID, ok = liveOpenCodeTraceStringField(fields, "integrationID"); !ok {
		return record, errors.New("OpenCode image trace record is malformed")
	}
	if record.Replacement, ok = liveOpenCodeTraceStringField(fields, "replacement"); !ok {
		return record, errors.New("OpenCode image trace record is malformed")
	}
	if record.Vision, ok = liveOpenCodeTraceBoolField(fields, "vision"); !ok {
		return record, errors.New("OpenCode image trace record is malformed")
	}
	if record.PNG, ok = liveOpenCodeTraceBoolField(fields, "png"); !ok {
		return record, errors.New("OpenCode image trace record is malformed")
	}
	validIntegration := record.IntegrationID == liveOpenCodeTraceIntegrationUnbound || liveOpenCodeTraceSafeIDPattern.MatchString(record.IntegrationID)
	if !liveOpenCodeTraceSafeIDPattern.MatchString(record.ProviderID) ||
		!liveOpenCodeTraceSafeModelIDPattern.MatchString(record.ModelID) ||
		!liveOpenCodeTraceSafeIDPattern.MatchString(record.AgentID) ||
		!validIntegration ||
		!validLiveOpenCodeTraceReplacement(record.Replacement) {
		return liveOpenCodeTraceRecord{}, errors.New("OpenCode image trace record failed fixed safety validation")
	}
	return record, nil
}

func parseLiveOpenCodeTraceFile(path string) ([]liveOpenCodeTraceRecord, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, errors.New("OpenCode image trace marker is absent")
	}
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 || st.Size() > liveOpenCodeTraceMaxFileBytes {
		return nil, errors.New("OpenCode image trace file is malformed")
	}
	raw, err := os.ReadFile(path)
	if err != nil || int64(len(raw)) != st.Size() {
		return nil, errors.New("OpenCode image trace file is malformed")
	}
	if len(raw) == 0 {
		return nil, nil
	}
	if raw[len(raw)-1] != '\n' {
		return nil, errors.New("OpenCode image trace file is malformed")
	}
	lines := bytes.Split(raw[:len(raw)-1], []byte{'\n'})
	if len(lines) > liveOpenCodeTraceMaxRecords {
		return nil, errors.New("OpenCode image trace file exceeds the fixed record bound")
	}
	out := make([]liveOpenCodeTraceRecord, 0, len(lines))
	for _, line := range lines {
		record, err := parseLiveOpenCodeTraceRecord(string(line))
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, nil
}

func readLiveOpenCodeTrace(root string) (liveOpenCodeTraceEvidence, error) {
	var evidence liveOpenCodeTraceEvidence
	var errs []error
	for _, item := range []struct {
		name string
		dst  *[]liveOpenCodeTraceRecord
	}{
		{liveOpenCodeTraceHTTPFile, &evidence.http},
		{liveOpenCodeTraceWSFile, &evidence.ws},
	} {
		records, err := parseLiveOpenCodeTraceFile(filepath.Join(root, item.name))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		*item.dst = records
	}
	if err := errors.Join(errs...); err != nil {
		return liveOpenCodeTraceEvidence{}, err
	}
	if len(evidence.http)+len(evidence.ws) == 0 {
		return evidence, errors.New("OpenCode image trace marker is absent")
	}
	return evidence, nil
}

func printLiveOpenCodeTraceEvidence(evidence liveOpenCodeTraceEvidence) {
	for _, item := range []struct {
		kind    string
		records []liveOpenCodeTraceRecord
	}{
		{"http", evidence.http},
		{"ws", evidence.ws},
	} {
		for _, record := range item.records {
			raw, err := json.Marshal(record)
			if err != nil {
				continue
			}
			fmt.Printf("opencode image trace %s: %s\n", item.kind, raw)
		}
	}
}

type liveOpenCodeTraceReport struct {
	once     sync.Once
	captured bool
	err      error
}

func captureLiveOpenCodeTrace(root string) error {
	evidence, err := readLiveOpenCodeTrace(root)
	if err != nil {
		return err
	}
	printLiveOpenCodeTraceEvidence(evidence)
	return nil
}

func wrapLiveOpenCodeTraceCleanup(spec *openCodeLaunchSpec) *liveOpenCodeTraceReport {
	report := &liveOpenCodeTraceReport{}
	root := filepath.Dir(spec.cwd)
	base := spec.cleanup
	spec.cleanup = func() error {
		report.once.Do(func() {
			report.captured = true
			report.err = captureLiveOpenCodeTrace(root)
		})
		if base == nil {
			return nil
		}
		return base()
	}
	return report
}

func requireLiveOpenCodeTrace(t *testing.T, label string, report *liveOpenCodeTraceReport) {
	t.Helper()
	if report == nil {
		return
	}
	if !report.captured {
		t.Fatalf("%s trace was not captured before private cleanup", label)
	}
	if report.err != nil {
		t.Fatalf("%s trace validation failed: %v", label, report.err)
	}
}

func liveOpenCodeBareToolNames(tools []mcp.Tool) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		out = append(out, tool.Name)
	}
	return out
}

func liveOpenCodeCanonicalToolNames(tools []mcp.Tool) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		out = append(out, toolPrefix+tool.Name)
	}
	return out
}

func normalizeLiveOpenCodeImageAnswer(text string) string {
	var out strings.Builder
	for _, r := range text {
		if unicode.IsSpace(r) {
			continue
		}
		switch r {
		case '*', '_', '`', '~':
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

func liveOpenCodeImageFinalText(events []Event) string {
	final := ""
	for _, ev := range events {
		if text, ok := ev.(AssistantText); ok {
			final = text.Text
		}
	}
	return final
}

func validateLiveOpenCodeImageToolUses(events []Event, calls int) error {
	var uses []ToolUse
	for _, ev := range events {
		if _, forbidden := ev.(ForbiddenTool); forbidden {
			return errors.New("probe emitted forbidden tool activity")
		}
		if use, ok := ev.(ToolUse); ok {
			uses = append(uses, use)
		}
	}
	if len(uses) != calls {
		return fmt.Errorf("probe emitted %d canonical tool uses for %d fake MCP screenshot calls", len(uses), calls)
	}
	if len(uses) > 2 {
		return errors.New("probe emitted more than two tool uses")
	}
	seen := map[string]bool{}
	for _, use := range uses {
		if use.ID == "" || seen[use.ID] || use.Name != toolPrefix+"screenshot" || len(use.Input) != 0 {
			return errors.New("probe ToolUse metadata is not the canonical screenshot call")
		}
		seen[use.ID] = true
	}
	return nil
}

type liveOpenCodeRunObservation struct {
	finalText            string
	successfulScreenshot int
	failedScreenshot     int
	sawError             bool
}

func parseLiveOpenCodeRunOutput(stdout []byte) (liveOpenCodeRunObservation, error) {
	var obs liveOpenCodeRunObservation
	if len(bytes.TrimSpace(stdout)) == 0 {
		return obs, errors.New("plain OpenCode run produced no JSON events")
	}
	var final strings.Builder
	for _, line := range bytes.Split(stdout, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if !json.Valid(line) {
			return obs, errors.New("plain OpenCode run output is not bounded NDJSON")
		}
		var envelope struct {
			Type string          `json:"type"`
			Part json.RawMessage `json:"part"`
		}
		if err := json.Unmarshal(line, &envelope); err != nil || envelope.Type == "" {
			return obs, errors.New("plain OpenCode run output event has an invalid envelope")
		}
		switch envelope.Type {
		case "text":
			var part struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if err := json.Unmarshal(envelope.Part, &part); err != nil || part.Type != "text" {
				return obs, errors.New("plain OpenCode run text event has an invalid shape")
			}
			final.WriteString(part.Text)
		case "tool_use":
			var part struct {
				Type  string `json:"type"`
				Tool  string `json:"tool"`
				State struct {
					Status string          `json:"status"`
					Input  json.RawMessage `json:"input"`
				} `json:"state"`
			}
			if err := json.Unmarshal(envelope.Part, &part); err != nil || part.Type != "tool" {
				return obs, errors.New("plain OpenCode run tool event has an invalid shape")
			}
			if part.Tool != "fazai_screenshot" {
				return obs, errors.New("plain OpenCode run emitted an unexpected tool")
			}
			if !validLiveOpenCodeScreenshotArguments(part.State.Input) {
				return obs, errors.New("plain OpenCode run screenshot arguments are invalid")
			}
			switch part.State.Status {
			case "completed":
				obs.successfulScreenshot++
			case "error":
				obs.failedScreenshot++
			default:
				return obs, errors.New("plain OpenCode run screenshot event is not terminal")
			}
			if obs.successfulScreenshot+obs.failedScreenshot > 2 {
				return obs, errors.New("plain OpenCode run emitted more than two screenshot calls")
			}
			final.Reset()
		case "error":
			obs.sawError = true
		}
	}
	obs.finalText = final.String()
	return obs, nil
}

func runLiveOpenCodePlainProbe(ctx context.Context, spec *openCodeLaunchSpec, prompt string) ([]byte, error) {
	if spec == nil {
		return nil, errors.New("plain OpenCode run has no launch specification")
	}
	args := []string{"run", "--standalone", "--log-level", "none", "--format", "json", prompt}
	argv := append([]string{spec.exe}, args...)
	res, err := toolregistry.RunProcess(ctx, toolregistry.Cmd{
		Argv:      argv,
		Env:       spec.env,
		Dir:       spec.cwd,
		MaxOutput: liveOpenCodeRunMaxOutput,
		Lifetime:  toolregistry.ReapGroup,
	})
	zeroBytes(res.Stderr)
	if err != nil {
		zeroBytes(res.Stdout)
		cause := openCodeRunnerCause(err)
		if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(cause, ctxErr) {
			cause = errors.Join(cause, ctxErr)
		}
		if cause != nil {
			return nil, fmt.Errorf("plain OpenCode run did not complete: %w", cause)
		}
		return nil, errors.New("plain OpenCode run did not complete")
	}
	if res.OutputIncomplete || res.StdoutDropped > 0 {
		zeroBytes(res.Stdout)
		return nil, errors.New("plain OpenCode run output is incomplete or too large")
	}
	if res.ExitCode != 0 {
		zeroBytes(res.Stdout)
		return nil, fmt.Errorf("plain OpenCode run failed with exit status %d", res.ExitCode)
	}
	return res.Stdout, nil
}

func liveOpenCodeImageProbePrompt() string {
	return "This is a vision protocol test. Call the screenshot tool exactly once with no arguments. The screenshot is synthetic and shows a six-digit code in large white digits. Read the code from the returned image. Do not call any other tool. Reply with only the six digits, with no explanation. If the image is unavailable or unreadable, reply exactly UNREADABLE instead of guessing or calling again."
}

func requireLiveOpenCodeImageMarkers(t *testing.T, label string, markers liveOpenCodeImageMCPMarkers) liveOpenCodeMCPMarkerState {
	t.Helper()
	state, err := inspectLiveOpenCodeMCPMarkers(markers)
	if err != nil {
		t.Fatalf("%s fake MCP markers are invalid: %v", label, err)
	}
	if !state.list {
		t.Fatalf("%s fake MCP never received tools/list", label)
	}
	if state.unexpected {
		t.Fatalf("%s fake MCP rejected a native, unknown or wrongly shaped tool call", label)
	}
	if state.extra {
		t.Fatalf("%s fake MCP rejected a third screenshot call", label)
	}
	return state
}

func requireLiveOpenCodeImageFinalAnswer(t *testing.T, label string, calls int, finalText, code string) {
	t.Helper()
	if calls == 0 {
		t.Fatalf("%s completed no validated fake MCP screenshot result, consistent with the permitted tool never being called", label)
	}
	answer := normalizeLiveOpenCodeImageAnswer(finalText)
	if answer == code {
		return
	}
	if answer == "UNREADABLE" {
		t.Fatalf("%s completed %d validated fake MCP screenshot result(s), but the model reported the image unreadable", label, calls)
	}
	if len(answer) != len(code) {
		t.Fatalf("%s completed %d validated fake MCP screenshot result(s), but the final answer had the wrong normalized length", label, calls)
	}
	t.Fatalf("%s completed %d validated fake MCP screenshot result(s), but the final answer was the wrong code", label, calls)
}

type liveOpenCodeCatalogRoundTripper func(*http.Request) (*http.Response, error)

func (f liveOpenCodeCatalogRoundTripper) Do(req *http.Request) (*http.Response, error) {
	return f(req)
}

type liveOpenCodeCatalogTrackingBody struct {
	closed *bool
}

func (b liveOpenCodeCatalogTrackingBody) Read([]byte) (int, error) {
	return 0, io.EOF
}

func (b liveOpenCodeCatalogTrackingBody) Close() error {
	*b.closed = true
	return nil
}

func TestOpenCodeImageBitmapReadback(t *testing.T) {
	code := "482910"
	img, err := renderLiveOpenCodeImage(code)
	if err != nil {
		t.Fatal(err)
	}
	w, h := liveOpenCodeImageSize(len(code))
	if img.Bounds().Dx() != w || img.Bounds().Dy() != h {
		t.Fatalf("bitmap size = %dx%d, want %dx%d", img.Bounds().Dx(), img.Bounds().Dy(), w, h)
	}
	got, err := readLiveOpenCodeBitmapCode(img)
	if err != nil {
		t.Fatal(err)
	}
	if got != code {
		t.Fatal("bitmap readback does not round-trip the generated code")
	}
}

func requireLiveOpenCodeProductionRegistry(t *testing.T, code string) *toolregistry.Registry {
	t.Helper()
	registry, err := newLiveOpenCodeImageRegistry(code)
	if err != nil {
		t.Fatal(err)
	}
	tools := registry.List()
	if len(tools) == 0 {
		t.Fatal("production tool registry is empty")
	}
	var screenshot *mcp.Tool
	for i := range tools {
		if tools[i].Name == "" || tools[i].Description == "" || !rawObject(tools[i].InputSchema) {
			t.Fatalf("production tool descriptor is incomplete: %q", tools[i].Name)
		}
		if tools[i].Name == "screenshot" {
			screenshot = &tools[i]
		}
	}
	if screenshot == nil {
		t.Fatal("production tool registry does not contain screenshot")
	}
	var schema map[string]json.RawMessage
	if err := json.Unmarshal(screenshot.InputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	// Exactly these three keys, so there is no "required" list and every argument is optional.
	if len(schema) != 3 || string(schema["type"]) != `"object"` || string(schema["additionalProperties"]) != "false" {
		t.Fatal("production screenshot schema is not a closed object with only optional arguments")
	}
	var properties map[string]map[string]string
	if err := json.Unmarshal(schema["properties"], &properties); err != nil {
		t.Fatalf("production screenshot schema properties: %v", err)
	}
	want := map[string]string{"output": "string", "x": "number", "y": "number", "width": "number", "height": "number"}
	if len(properties) != len(want) {
		t.Fatalf("production screenshot schema has %d arguments, want %d", len(properties), len(want))
	}
	for name, typ := range want {
		if got := properties[name]; len(got) != 2 || got["type"] != typ || got["description"] == "" {
			t.Fatalf("production screenshot argument %q = %v, want a described %s", name, got, typ)
		}
	}
	return registry
}

func validateLiveOpenCodeScreenshotResult(result mcp.CallResult, code string) error {
	if result.IsError || len(result.Content) != 2 {
		return errors.New("screenshot result is not exactly text metadata plus image content")
	}
	text := result.Content[0]
	imageContent := result.Content[1]
	if text.Type != "text" || text.Text == "" || text.Data != "" || text.MimeType != "" {
		return errors.New("screenshot text metadata content has the wrong shape")
	}
	if strings.Contains(text.Text, code) {
		return errors.New("screenshot text metadata contains the image code")
	}
	if !strings.Contains(text.Text, "Outputs:\n- probe") || !strings.Contains(text.Text, "The image is ") {
		return errors.New("screenshot text metadata is not the production inventory shape")
	}
	if imageContent.Type != "image" || imageContent.MimeType != "image/png" || imageContent.Text != "" || imageContent.Data == "" {
		return errors.New("screenshot image content is not base64 image/png")
	}
	raw, err := base64.StdEncoding.DecodeString(imageContent.Data)
	if err != nil {
		return errors.New("screenshot image content is not valid base64")
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return errors.New("screenshot image content is not a valid PNG")
	}
	got, err := readLiveOpenCodeBitmapCode(img)
	if err != nil || got != code {
		return errors.New("screenshot PNG bitmap does not contain the generated image code")
	}
	return nil
}

func requireLiveOpenCodeScreenshotResult(t *testing.T, result mcp.CallResult, code string) {
	t.Helper()
	if err := validateLiveOpenCodeScreenshotResult(result, code); err != nil {
		t.Fatal(err)
	}
}

func TestOpenCodeImageFakeProxy(t *testing.T) {
	code := "735081"
	registry := requireLiveOpenCodeProductionRegistry(t, code)
	production := registry.List()

	t.Run("list inventory", func(t *testing.T) {
		markerDir := t.TempDir()
		proxy := newLiveOpenCodeImageMCPProxy(registry, code, markerDir, nil)
		for i := 0; i < 2; i++ {
			listed, err := proxy.ListTools(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(listed, production) {
				t.Fatal("fake MCP tools differ from production registry inventory")
			}
		}
		state, err := inspectLiveOpenCodeMCPMarkers(proxy.markers)
		if err != nil {
			t.Fatal(err)
		}
		if !state.list || state.calls != 0 || state.extra || state.unexpected {
			t.Fatalf("unexpected marker state after list: %+v", state)
		}
	})

	t.Run("two canonical screenshot calls", func(t *testing.T) {
		markerDir := t.TempDir()
		canceled := false
		proxy := newLiveOpenCodeImageMCPProxy(registry, code, markerDir, func() { canceled = true })
		if _, err := proxy.ListTools(context.Background()); err != nil {
			t.Fatal(err)
		}
		for i, raw := range []json.RawMessage{nil, json.RawMessage(`{}`)} {
			result, err := proxy.CallTool(context.Background(), mcp.CallParams{Name: "screenshot", Arguments: raw})
			if err != nil {
				t.Fatalf("canonical screenshot call %d rejected: %v", i, err)
			}
			requireLiveOpenCodeScreenshotResult(t, result, code)
		}
		if canceled {
			t.Fatal("canonical screenshot calls canceled the fake MCP child")
		}
		state, err := inspectLiveOpenCodeMCPMarkers(proxy.markers)
		if err != nil {
			t.Fatal(err)
		}
		if !state.list || state.calls != 2 || state.extra || state.unexpected {
			t.Fatalf("unexpected marker state after canonical calls: %+v", state)
		}
	})

	t.Run("explicit synthetic output", func(t *testing.T) {
		markerDir := t.TempDir()
		proxy := newLiveOpenCodeImageMCPProxy(registry, code, markerDir, nil)
		result, err := proxy.CallTool(context.Background(), mcp.CallParams{Name: "screenshot", Arguments: json.RawMessage(`{"output":"probe"}`)})
		if err != nil {
			t.Fatalf("explicit-output screenshot call rejected: %v", err)
		}
		requireLiveOpenCodeScreenshotResult(t, result, code)
	})

	t.Run("unexpected tool denied", func(t *testing.T) {
		markerDir := t.TempDir()
		canceled := false
		proxy := newLiveOpenCodeImageMCPProxy(registry, code, markerDir, func() { canceled = true })
		result, err := proxy.CallTool(context.Background(), mcp.CallParams{Name: "windows", Arguments: json.RawMessage(`{}`)})
		if err == nil || err.Error() != liveOpenCodeMCPUnexpectedText {
			t.Fatalf("unexpected MCP call error = %v, want fixed rejection", err)
		}
		if len(result.Content) != 0 || result.IsError {
			t.Fatal("unexpected MCP call returned content")
		}
		if !canceled {
			t.Fatal("unexpected MCP call did not cancel the fake MCP child")
		}
		state, inspectErr := inspectLiveOpenCodeMCPMarkers(proxy.markers)
		if inspectErr != nil {
			t.Fatal(inspectErr)
		}
		if !state.unexpected || state.calls != 0 {
			t.Fatalf("unexpected marker state after unexpected tool: %+v", state)
		}
	})

	t.Run("unexpected arguments denied without payload logging", func(t *testing.T) {
		payload := "arguments-payload-should-never-leak"
		for i, raw := range []json.RawMessage{
			json.RawMessage(`null`),
			json.RawMessage(`[]`),
			json.RawMessage(`{"output":"wrong"}`),
			json.RawMessage(`{"output":null}`),
			json.RawMessage(`{"x":0,"y":0,"width":64,"height":64}`), // a valid zoom, but not the probe's canonical call
			json.RawMessage(`{"payload":"` + payload + `"}`),
		} {
			t.Run(fmt.Sprint(i), func(t *testing.T) {
				markerDir := t.TempDir()
				canceled := false
				proxy := newLiveOpenCodeImageMCPProxy(registry, code, markerDir, func() { canceled = true })
				_, err := proxy.CallTool(context.Background(), mcp.CallParams{Name: "screenshot", Arguments: raw})
				if err == nil || err.Error() != liveOpenCodeMCPUnexpectedText {
					t.Fatalf("unexpected screenshot arguments error = %v, want fixed rejection", err)
				}
				if strings.Contains(err.Error(), payload) {
					t.Fatal("MCP call error contains raw arguments")
				}
				if !canceled {
					t.Fatal("unexpected screenshot arguments did not cancel the fake MCP child")
				}
			})
		}
	})

	t.Run("third screenshot denied", func(t *testing.T) {
		markerDir := t.TempDir()
		canceled := false
		proxy := newLiveOpenCodeImageMCPProxy(registry, code, markerDir, func() { canceled = true })
		for i := 0; i < 2; i++ {
			if _, err := proxy.CallTool(context.Background(), mcp.CallParams{Name: "screenshot", Arguments: json.RawMessage(`{}`)}); err != nil {
				t.Fatalf("canonical screenshot call %d rejected: %v", i, err)
			}
		}
		_, err := proxy.CallTool(context.Background(), mcp.CallParams{Name: "screenshot", Arguments: json.RawMessage(`{}`)})
		if err == nil || err.Error() != liveOpenCodeMCPExtraText {
			t.Fatalf("third screenshot error = %v, want fixed rejection", err)
		}
		if !canceled {
			t.Fatal("third screenshot did not cancel the fake MCP child")
		}
		state, inspectErr := inspectLiveOpenCodeMCPMarkers(proxy.markers)
		if inspectErr != nil {
			t.Fatal(inspectErr)
		}
		if state.calls != 2 || !state.extra || state.unexpected {
			t.Fatalf("unexpected marker state after third screenshot: %+v", state)
		}
	})

	t.Run("invalid screenshot result records no success", func(t *testing.T) {
		screen, err := newLiveOpenCodeImageScreen("654321")
		if err != nil {
			t.Fatal(err)
		}
		badRegistry, err := toolregistry.New(toolregistry.Dependencies{Screen: screen})
		if err != nil {
			t.Fatal(err)
		}
		markerDir := t.TempDir()
		canceled := false
		proxy := newLiveOpenCodeImageMCPProxy(badRegistry, code, markerDir, func() { canceled = true })
		_, err = proxy.CallTool(context.Background(), mcp.CallParams{Name: "screenshot", Arguments: json.RawMessage(`{}`)})
		if err == nil || err.Error() != liveOpenCodeMCPRunText {
			t.Fatalf("invalid screenshot result error = %v, want fixed run failure", err)
		}
		if strings.Contains(err.Error(), "654321") || strings.Contains(err.Error(), code) {
			t.Fatal("invalid screenshot result error contains an image code")
		}
		if !canceled {
			t.Fatal("invalid screenshot result did not cancel the fake MCP child")
		}
		state, inspectErr := inspectLiveOpenCodeMCPMarkers(proxy.markers)
		if inspectErr != nil {
			t.Fatal(inspectErr)
		}
		if state.calls != 0 || state.extra || state.unexpected || state.list {
			t.Fatalf("invalid screenshot result recorded an ambiguous marker state: %+v", state)
		}
	})
}

func TestOpenCodeImageFakeMCPArgvGuard(t *testing.T) {
	if !validLiveOpenCodeFakeMCPArgv([]string{"fazai", "mcp"}) {
		t.Fatal("literal mcp argv rejected")
	}
	for _, argv := range [][]string{
		nil,
		{"fazai"},
		{"fazai", "serve"},
		{"fazai", "mcp", "extra"},
	} {
		if validLiveOpenCodeFakeMCPArgv(argv) {
			t.Fatalf("non-literal mcp argv %v accepted", argv)
		}
	}
}

func TestOpenCodeImageAnswerNormalization(t *testing.T) {
	code := "602417"
	for _, answer := range []string{
		code,
		"  " + code + "\n",
		"**" + code + "**",
		"`" + code + "`",
		"6 0 2 4 1 7",
	} {
		if got := normalizeLiveOpenCodeImageAnswer(answer); got != code {
			t.Fatalf("normalized answer %q = %q, want generated code shape", answer, got)
		}
	}
	if got := normalizeLiveOpenCodeImageAnswer(code + "\x1b"); got == code {
		t.Fatal("normalization stripped a control character outside whitespace/emphasis")
	}
}

func TestOpenCodeImageCatalogDiagnosticSpec(t *testing.T) {
	catalog := []byte(`{"provider":{"id":"provider","name":"Provider","env":[],"models":{}}}`)
	doer := liveOpenCodeCatalogRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.String() != liveOpenCodeCatalogURL || req.Header.Get("Accept") != "application/json" || req.Header.Get("User-Agent") != "fazai" {
			return nil, errors.New("unexpected catalog request")
		}
		return &http.Response{
			StatusCode:    http.StatusOK,
			Body:          io.NopCloser(bytes.NewReader(catalog)),
			ContentLength: int64(len(catalog)),
		}, nil
	})
	root := t.TempDir()
	cwd := filepath.Join(root, "cwd")
	if err := os.Mkdir(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	spec := &openCodeLaunchSpec{
		cwd: cwd,
		env: []string{"PATH=/bin", "OPENCODE_MODELS_PATH=old", "OPENCODE_DISABLE_MODELS_FETCH=0"},
	}
	if err := applyLiveOpenCodeCatalogDiagnostic(context.Background(), spec, liveOpenCodeCatalogPinned, doer, liveOpenCodeCatalogURL); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "models-catalog.json")
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("pinned catalog mode = %v, want regular 0600", info.Mode())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, catalog) {
		t.Fatal("pinned catalog bytes differ from the bounded GET response")
	}
	joined := strings.Join(spec.env, "\n")
	if strings.Count(joined, "OPENCODE_MODELS_PATH=") != 1 || !strings.Contains(joined, "OPENCODE_MODELS_PATH="+path) {
		t.Fatal("pinned catalog env does not name exactly the private catalog path")
	}
	if strings.Count(joined, "OPENCODE_DISABLE_MODELS_FETCH=") != 1 || !strings.Contains(joined, "OPENCODE_DISABLE_MODELS_FETCH=1") {
		t.Fatal("pinned catalog env does not disable the catalog fetch exactly once")
	}

	bundled := &openCodeLaunchSpec{cwd: cwd, env: []string{"PATH=/bin"}}
	if err := applyLiveOpenCodeCatalogDiagnostic(context.Background(), bundled, liveOpenCodeCatalogBundled, doer, liveOpenCodeCatalogURL); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(bundled.env, "\n"); !strings.Contains(got, "OPENCODE_DISABLE_MODELS_FETCH=1") || strings.Contains(got, "OPENCODE_MODELS_PATH=") {
		t.Fatal("bundled diagnostic env is not fetch-disabled without a catalog path")
	}
	if err := applyLiveOpenCodeCatalogDiagnostic(context.Background(), bundled, "unknown", doer, liveOpenCodeCatalogURL); err == nil {
		t.Fatal("unknown catalog diagnostic accepted")
	}
}

func TestOpenCodeImageCatalogFetchBounds(t *testing.T) {
	t.Run("bound", func(t *testing.T) {
		doer := liveOpenCodeCatalogRoundTripper(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"a":1}`))}, nil
		})
		if _, err := fetchLiveOpenCodeCatalog(context.Background(), doer, liveOpenCodeCatalogURL, 4); err == nil {
			t.Fatal("oversized catalog accepted")
		}
	})
	t.Run("status", func(t *testing.T) {
		doer := liveOpenCodeCatalogRoundTripper(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader("bad gateway"))}, nil
		})
		if _, err := fetchLiveOpenCodeCatalog(context.Background(), doer, liveOpenCodeCatalogURL, 1024); err == nil || !strings.Contains(err.Error(), "502") {
			t.Fatalf("catalog status error = %v, want bounded status diagnostic", err)
		}
	})
	t.Run("shape", func(t *testing.T) {
		doer := liveOpenCodeCatalogRoundTripper(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`[]`))}, nil
		})
		if _, err := fetchLiveOpenCodeCatalog(context.Background(), doer, liveOpenCodeCatalogURL, 1024); err == nil {
			t.Fatal("non-object catalog accepted")
		}
	})
	t.Run("network error redacted", func(t *testing.T) {
		payload := "catalog-network-payload-should-never-leak"
		doer := liveOpenCodeCatalogRoundTripper(func(*http.Request) (*http.Response, error) {
			return nil, errors.New(payload)
		})
		_, err := fetchLiveOpenCodeCatalog(context.Background(), doer, liveOpenCodeCatalogURL, 1024)
		if err == nil || err.Error() != "fetch OpenCode catalog: request failed" {
			t.Fatalf("catalog network error = %v, want fixed request diagnostic", err)
		}
		if strings.Contains(err.Error(), payload) {
			t.Fatal("catalog network error contains raw transport text")
		}
	})
	t.Run("canceled context preserved", func(t *testing.T) {
		payload := "catalog-cancel-payload-should-never-leak"
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		doer := liveOpenCodeCatalogRoundTripper(func(*http.Request) (*http.Response, error) {
			return nil, errors.New(payload)
		})
		_, err := fetchLiveOpenCodeCatalog(ctx, doer, liveOpenCodeCatalogURL, 1024)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("catalog cancellation error = %v, want context cancellation", err)
		}
		if strings.Contains(err.Error(), payload) {
			t.Fatal("catalog cancellation error contains raw transport text")
		}
	})
	t.Run("response body closed with error", func(t *testing.T) {
		payload := "catalog-response-error-payload-should-never-leak"
		closed := false
		doer := liveOpenCodeCatalogRoundTripper(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: liveOpenCodeCatalogTrackingBody{closed: &closed}}, errors.New(payload)
		})
		_, err := fetchLiveOpenCodeCatalog(context.Background(), doer, liveOpenCodeCatalogURL, 1024)
		if err == nil || err.Error() != "fetch OpenCode catalog: request failed" {
			t.Fatalf("catalog response-plus-error error = %v, want fixed request diagnostic", err)
		}
		if !closed {
			t.Fatal("catalog response-plus-error body was not closed")
		}
		if strings.Contains(err.Error(), payload) {
			t.Fatal("catalog response-plus-error error contains raw transport text")
		}
	})
	t.Run("late canceled success rejected", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		doer := liveOpenCodeCatalogRoundTripper(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"a":1}`))}, nil
		})
		_, err := fetchLiveOpenCodeCatalog(ctx, doer, liveOpenCodeCatalogURL, 1024)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("late-canceled catalog error = %v, want context cancellation", err)
		}
	})
}

func liveOpenCodeRunTestEvent(eventType, part string) string {
	return `{"type":"` + eventType + `","timestamp":1,"sessionID":"ses_test","part":` + part + `}`
}

func liveOpenCodeRunTestTextPart(t *testing.T, text string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"id":        "prt_text",
		"sessionID": "ses_test",
		"messageID": "msg_test",
		"type":      "text",
		"text":      text,
		"time":      map[string]int{"start": 1, "end": 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func liveOpenCodeRunTestToolPart(status, input string) string {
	if input == "" {
		input = `{}`
	}
	prefix := `{"partID":"prt_tool","sessionID":"ses_test","messageID":"msg_test","type":"tool","id":"call_test","tool":"fazai_screenshot","state":{"status":"` + status + `","input":` + input + `,`
	if status == "error" {
		return prefix + `"error":"fixed tool error","metadata":{},"time":{"start":1,"end":2}}}`
	}
	return prefix + `"output":"","title":"fazai_screenshot","metadata":{"metadata":{},"content":[{"type":"text","text":"metadata"},{"type":"image","data":"synthetic-payload","mimeType":"image/png"}]},"time":{"start":1,"end":2}}}`
}

func TestOpenCodeImagePlainRunOutput(t *testing.T) {
	t.Run("successful screenshot and chunked final", func(t *testing.T) {
		stdout := strings.Join([]string{
			liveOpenCodeRunTestEvent("text", liveOpenCodeRunTestTextPart(t, "before tool")),
			liveOpenCodeRunTestEvent("tool_use", liveOpenCodeRunTestToolPart("completed", `{}`)),
			liveOpenCodeRunTestEvent("text", liveOpenCodeRunTestTextPart(t, "482")),
			liveOpenCodeRunTestEvent("text", liveOpenCodeRunTestTextPart(t, "910")),
		}, "\n") + "\n"
		obs, err := parseLiveOpenCodeRunOutput([]byte(stdout))
		if err != nil {
			t.Fatal(err)
		}
		if obs.finalText != "482910" || obs.successfulScreenshot != 1 || obs.failedScreenshot != 0 || obs.sawError {
			t.Fatalf("unexpected plain-run observation: %+v", obs)
		}
	})

	t.Run("omitted input accepted", func(t *testing.T) {
		part := strings.Replace(liveOpenCodeRunTestToolPart("completed", `{}`), `"input":{}`, `"input":null`, 1)
		part = strings.Replace(part, `"input":null,`, ``, 1)
		obs, err := parseLiveOpenCodeRunOutput([]byte(liveOpenCodeRunTestEvent("tool_use", part) + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		if obs.successfulScreenshot != 1 {
			t.Fatal("omitted screenshot input was not accepted")
		}
	})

	t.Run("synthetic output input accepted", func(t *testing.T) {
		obs, err := parseLiveOpenCodeRunOutput([]byte(liveOpenCodeRunTestEvent("tool_use", liveOpenCodeRunTestToolPart("completed", `{"output":"probe"}`)) + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		if obs.successfulScreenshot != 1 {
			t.Fatal("synthetic-output screenshot input was not accepted")
		}
	})

	t.Run("invalid input rejected without payload", func(t *testing.T) {
		payload := "run-input-payload-should-never-leak"
		input := `{"output":"` + payload + `"}`
		_, err := parseLiveOpenCodeRunOutput([]byte(liveOpenCodeRunTestEvent("tool_use", liveOpenCodeRunTestToolPart("completed", input)) + "\n"))
		if err == nil || err.Error() != "plain OpenCode run screenshot arguments are invalid" {
			t.Fatalf("plain-run input error = %v, want fixed rejection", err)
		}
		if strings.Contains(err.Error(), payload) {
			t.Fatal("plain-run input error contains tool input")
		}
	})

	t.Run("unexpected tool rejected without identifier", func(t *testing.T) {
		payload := "unexpected-tool-identifier-should-never-leak"
		part := strings.Replace(liveOpenCodeRunTestToolPart("completed", `{}`), "fazai_screenshot", payload, 2)
		_, err := parseLiveOpenCodeRunOutput([]byte(liveOpenCodeRunTestEvent("tool_use", part) + "\n"))
		if err == nil || err.Error() != "plain OpenCode run emitted an unexpected tool" {
			t.Fatalf("plain-run unexpected tool error = %v, want fixed rejection", err)
		}
		if strings.Contains(err.Error(), payload) {
			t.Fatal("plain-run unexpected tool error contains the tool identifier")
		}
	})

	t.Run("failed and extra screenshots classified", func(t *testing.T) {
		obs, err := parseLiveOpenCodeRunOutput([]byte(liveOpenCodeRunTestEvent("tool_use", liveOpenCodeRunTestToolPart("error", `{}`)) + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		if obs.failedScreenshot != 1 || obs.successfulScreenshot != 0 {
			t.Fatalf("failed screenshot observation = %+v", obs)
		}
		three := strings.Repeat(liveOpenCodeRunTestEvent("tool_use", liveOpenCodeRunTestToolPart("completed", `{}`))+"\n", 3)
		if _, err := parseLiveOpenCodeRunOutput([]byte(three)); err == nil {
			t.Fatal("third plain-run screenshot accepted")
		}
	})

	t.Run("malformed output rejected generically", func(t *testing.T) {
		payload := "run-output-payload-should-never-leak"
		_, err := parseLiveOpenCodeRunOutput([]byte(payload + "\n"))
		if err == nil || err.Error() != "plain OpenCode run output is not bounded NDJSON" {
			t.Fatalf("plain-run malformed output error = %v, want fixed rejection", err)
		}
		if strings.Contains(err.Error(), payload) {
			t.Fatal("plain-run malformed output error contains raw stdout")
		}
	})
}

func liveOpenCodeProbeTestConfig(t *testing.T) []byte {
	t.Helper()
	raw, err := openCodeSessionConfig("/bin/fazai", "/private/cwd", "/run/fazai.sock", "capability", "anthropic", "anthropic", "anthropic/claude", "prompt")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func liveOpenCodeDecodeTestJSON(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestLiveOpenCodeDiagnosticModes(t *testing.T) {
	for _, mode := range []string{"", liveOpenCodeConfigDefault, liveOpenCodeConfigMinimal} {
		t.Setenv(liveOpenCodeConfigEnv, mode)
		got, err := liveOpenCodeConfigMode()
		if err != nil || got != mode {
			t.Fatalf("config mode %q = %q, %v", mode, got, err)
		}
	}
	t.Setenv(liveOpenCodeConfigEnv, "unknown")
	if _, err := liveOpenCodeConfigMode(); err == nil {
		t.Fatal("unknown config diagnostic accepted")
	}
	for _, value := range []string{"", "0"} {
		t.Setenv(liveOpenCodeTraceEnv, value)
		enabled, err := liveOpenCodeTraceMode()
		if err != nil || enabled {
			t.Fatalf("trace mode %q = %v, %v", value, enabled, err)
		}
	}
	t.Setenv(liveOpenCodeTraceEnv, "1")
	enabled, err := liveOpenCodeTraceMode()
	if err != nil || !enabled {
		t.Fatalf("trace mode 1 = %v, %v", enabled, err)
	}
	t.Setenv(liveOpenCodeTraceEnv, "yes")
	if _, err := liveOpenCodeTraceMode(); err == nil {
		t.Fatal("unknown trace diagnostic accepted")
	}
}

func TestLiveOpenCodeProbeConfigTransform(t *testing.T) {
	raw := liveOpenCodeProbeTestConfig(t)
	base := liveOpenCodeDecodeTestJSON(t, raw)
	preserved := []string{"permissions", "policies", "mcp", "experimental", "model", "share", "plugins"}

	defaultRaw, err := transformLiveOpenCodeProbeConfig(raw, liveOpenCodeConfigDefault)
	if err != nil {
		t.Fatalf("default-agent transform: %v", err)
	}
	defaultCfg := liveOpenCodeDecodeTestJSON(t, defaultRaw)
	if defaultCfg["default_agent"] != "build" {
		t.Fatalf("default-agent default_agent = %v", defaultCfg["default_agent"])
	}
	agents, ok := defaultCfg["agents"].(map[string]any)
	if !ok {
		t.Fatal("default-agent agents are malformed")
	}
	if _, ok := agents["fazai"]; ok {
		t.Fatal("default-agent retained the custom fazai agent")
	}
	if _, ok := agents["build"]; ok {
		t.Fatal("default-agent retained the generated build overlay")
	}
	for _, name := range []string{"general", "explore", "plan"} {
		if _, ok := agents[name]; !ok {
			t.Fatalf("default-agent lost generated hidden agent %s", name)
		}
	}
	for _, key := range preserved {
		if !reflect.DeepEqual(defaultCfg[key], base[key]) {
			t.Fatalf("default-agent changed preserved config key %s", key)
		}
	}

	minimalRaw, err := transformLiveOpenCodeProbeConfig(raw, liveOpenCodeConfigMinimal)
	if err != nil {
		t.Fatalf("minimal transform: %v", err)
	}
	minimal := liveOpenCodeDecodeTestJSON(t, minimalRaw)
	for _, key := range []string{"agents", "default_agent", "experimental"} {
		if _, ok := minimal[key]; ok {
			t.Fatalf("minimal retained %s", key)
		}
	}
	for _, key := range []string{"permissions", "policies", "mcp", "model", "share", "plugins"} {
		if !reflect.DeepEqual(minimal[key], base[key]) {
			t.Fatalf("minimal changed preserved config key %s", key)
		}
	}
	if _, err := decodeLiveOpenCodeProbeConfig(minimalRaw); err != nil {
		t.Fatalf("minimal config lost mandatory isolation: %v", err)
	}
	if _, err := decodeLiveOpenCodeProbeConfig(defaultRaw); err != nil {
		t.Fatalf("default-agent config lost mandatory isolation: %v", err)
	}

	if _, err := transformLiveOpenCodeProbeConfig(raw, "unknown"); err == nil {
		t.Fatal("unknown config transform accepted")
	}
	var tampered map[string]any
	if err := json.Unmarshal(raw, &tampered); err != nil {
		t.Fatal(err)
	}
	policies := tampered["policies"].([]any)
	kept := policies[:0]
	for _, item := range policies {
		rule := item.(map[string]any)
		if !(rule["action"] == "integration.connect" && rule["resource"] == "*") {
			kept = append(kept, item)
		}
	}
	tampered["policies"] = kept
	tamperedRaw, err := json.Marshal(tampered)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transformLiveOpenCodeProbeConfig(tamperedRaw, liveOpenCodeConfigMinimal); err == nil {
		t.Fatal("config transform accepted a missing integration.connect deny")
	}
}

func TestLiveOpenCodeTraceConfigMutation(t *testing.T) {
	root := "/tmp/fazai-trace-test"
	pluginDir := filepath.Join(root, liveOpenCodeTracePluginDir)
	httpTrace := filepath.Join(root, liveOpenCodeTraceHTTPFile)
	wsTrace := filepath.Join(root, liveOpenCodeTraceWSFile)
	baseRaw := liveOpenCodeProbeTestConfig(t)
	configs := map[string][]byte{"full": baseRaw}
	for _, mode := range []string{liveOpenCodeConfigDefault, liveOpenCodeConfigMinimal} {
		raw, err := transformLiveOpenCodeProbeConfig(baseRaw, mode)
		if err != nil {
			t.Fatal(err)
		}
		configs[mode] = raw
	}
	for name, raw := range configs {
		t.Run(name, func(t *testing.T) {
			base := liveOpenCodeDecodeTestJSON(t, raw)
			mutatedRaw, err := liveOpenCodeTraceConfig(raw, pluginDir, httpTrace, wsTrace)
			if err != nil {
				t.Fatalf("trace config mutation: %v", err)
			}
			mutated := liveOpenCodeDecodeTestJSON(t, mutatedRaw)
			plugins, ok := mutated["plugins"].([]any)
			if !ok || len(plugins) != 1 {
				t.Fatalf("trace plugins = %#v", mutated["plugins"])
			}
			plugin, ok := plugins[0].(map[string]any)
			if !ok || len(plugin) != 2 || plugin["package"] != pluginDir {
				t.Fatalf("trace plugin entry = %#v", plugins[0])
			}
			options, ok := plugin["options"].(map[string]any)
			if !ok || len(options) != 2 || options["http"] != httpTrace || options["ws"] != wsTrace {
				t.Fatalf("trace plugin options = %#v", plugin["options"])
			}
			basePolicies := base["policies"].([]any)
			policies := mutated["policies"].([]any)
			if len(policies) != len(basePolicies)+1 {
				t.Fatalf("trace policy count = %d, want %d", len(policies), len(basePolicies)+1)
			}
			if !reflect.DeepEqual(policies[:len(basePolicies)], basePolicies) {
				t.Fatal("trace mutation reordered or changed existing policies")
			}
			last := policies[len(policies)-1].(map[string]any)
			if last["action"] != "plugin.use" || last["resource"] != pluginDir || last["effect"] != "allow" {
				t.Fatalf("final exact plugin allow = %#v", last)
			}
			denyAt := -1
			for i, item := range policies {
				rule := item.(map[string]any)
				if rule["action"] == "plugin.use" && rule["resource"] == "*" && rule["effect"] == "deny" {
					denyAt = i
				}
			}
			if denyAt == -1 || denyAt >= len(policies)-1 {
				t.Fatal("blanket plugin deny is not before the exact local allow")
			}
			for _, key := range []string{"permissions", "mcp", "share", "model"} {
				if !reflect.DeepEqual(mutated[key], base[key]) {
					t.Fatalf("trace mutation changed preserved config key %s", key)
				}
			}
			if _, err := liveOpenCodeTraceConfig(mutatedRaw, pluginDir, httpTrace, wsTrace); err == nil {
				t.Fatal("trace mutation accepted an already nonempty plugin list")
			}
		})
	}
	if _, err := liveOpenCodeTraceConfig(baseRaw, pluginDir+"*", httpTrace, wsTrace); err == nil {
		t.Fatal("trace config accepted a wildcard-capable plugin path")
	}
	if _, err := liveOpenCodeTraceConfig(baseRaw, pluginDir, httpTrace, filepath.Join(root, "other", liveOpenCodeTraceWSFile)); err == nil {
		t.Fatal("trace config accepted nonsibling output paths")
	}
}

func liveOpenCodeTraceTestFields() map[string]any {
	return map[string]any{
		"providerID":    "anthropic",
		"modelID":       "anthropic/claude-opus-4.5",
		"agentID":       "fazai",
		"integrationID": "anthropic",
		"vision":        true,
		"png":           true,
		"replacement":   liveOpenCodeTraceReplacementNone,
	}
}

func liveOpenCodeTraceTestLine(t *testing.T, fields map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestLiveOpenCodeTraceRecordParser(t *testing.T) {
	valid := liveOpenCodeTraceTestLine(t, liveOpenCodeTraceTestFields())
	record, err := parseLiveOpenCodeTraceRecord(valid)
	if err != nil {
		t.Fatalf("valid trace record rejected: %v", err)
	}
	if record.ProviderID != "anthropic" || record.ModelID != "anthropic/claude-opus-4.5" || record.AgentID != "fazai" || record.IntegrationID != "anthropic" || !record.Vision || !record.PNG || record.Replacement != liveOpenCodeTraceReplacementNone {
		t.Fatalf("unexpected trace record: %+v", record)
	}

	unbound := liveOpenCodeTraceTestFields()
	unbound["integrationID"] = liveOpenCodeTraceIntegrationUnbound
	if _, err := parseLiveOpenCodeTraceRecord(liveOpenCodeTraceTestLine(t, unbound)); err != nil {
		t.Fatalf("fixed unbound integration sentinel rejected: %v", err)
	}

	cases := map[string]func(map[string]any){
		"null vision":         func(fields map[string]any) { fields["vision"] = nil },
		"numeric vision":      func(fields map[string]any) { fields["vision"] = 1 },
		"null png":            func(fields map[string]any) { fields["png"] = nil },
		"null provider":       func(fields map[string]any) { fields["providerID"] = nil },
		"empty provider":      func(fields map[string]any) { fields["providerID"] = "" },
		"unsafe agent":        func(fields map[string]any) { fields["agentID"] = "bad agent" },
		"unsafe model":        func(fields map[string]any) { fields["modelID"] = "bad model" },
		"unsafe integration":  func(fields map[string]any) { fields["integrationID"] = "bad integration" },
		"unknown replacement": func(fields map[string]any) { fields["replacement"] = "IMAGE_REMOVED" },
		"extra field":         func(fields map[string]any) { fields["extra"] = true },
		"missing replacement": func(fields map[string]any) { delete(fields, "replacement") },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			fields := liveOpenCodeTraceTestFields()
			mutate(fields)
			if _, err := parseLiveOpenCodeTraceRecord(liveOpenCodeTraceTestLine(t, fields)); err == nil {
				t.Fatal("malformed trace record accepted")
			}
		})
	}

	duplicate := strings.Replace(valid, `"providerID":"anthropic"`, `"providerID":"anthropic","providerID":"other"`, 1)
	if _, err := parseLiveOpenCodeTraceRecord(duplicate); err == nil {
		t.Fatal("duplicate trace field accepted")
	}
	if _, err := parseLiveOpenCodeTraceRecord(valid + " {}"); err == nil {
		t.Fatal("trace record with trailing data accepted")
	}
	if _, err := parseLiveOpenCodeTraceRecord(""); err == nil {
		t.Fatal("empty trace record accepted")
	}
	if _, err := parseLiveOpenCodeTraceRecord(valid + strings.Repeat("x", liveOpenCodeTraceMaxLineBytes)); err == nil {
		t.Fatal("oversized trace record accepted")
	}
}

func writeLiveOpenCodeTraceTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLiveOpenCodeTraceFileParser(t *testing.T) {
	valid := liveOpenCodeTraceTestLine(t, liveOpenCodeTraceTestFields()) + "\n"
	dir := t.TempDir()
	path := filepath.Join(dir, liveOpenCodeTraceHTTPFile)
	writeLiveOpenCodeTraceTestFile(t, path, valid+valid)
	records, err := parseLiveOpenCodeTraceFile(path)
	if err != nil {
		t.Fatalf("valid trace file rejected: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("trace record count = %d, want 2", len(records))
	}

	writeLiveOpenCodeTraceTestFile(t, path, "")
	records, err = parseLiveOpenCodeTraceFile(path)
	if err != nil || len(records) != 0 {
		t.Fatalf("empty trace file = %d records, %v", len(records), err)
	}

	writeLiveOpenCodeTraceTestFile(t, path, strings.TrimSuffix(valid, "\n"))
	if _, err := parseLiveOpenCodeTraceFile(path); err == nil {
		t.Fatal("trace file without a trailing newline accepted")
	}

	writeLiveOpenCodeTraceTestFile(t, path, strings.Repeat(valid, liveOpenCodeTraceMaxRecords+1))
	if _, err := parseLiveOpenCodeTraceFile(path); err == nil {
		t.Fatal("trace file above the record bound accepted")
	}

	writeLiveOpenCodeTraceTestFile(t, path, strings.Repeat("x", liveOpenCodeTraceMaxFileBytes+1))
	if _, err := parseLiveOpenCodeTraceFile(path); err == nil {
		t.Fatal("trace file above the byte bound accepted")
	}

	writeLiveOpenCodeTraceTestFile(t, path, valid)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := parseLiveOpenCodeTraceFile(path); err == nil {
		t.Fatal("non-0600 trace file accepted")
	}

	if _, err := parseLiveOpenCodeTraceFile(filepath.Join(dir, "absent")); err == nil {
		t.Fatal("absent trace file accepted")
	}
}

func TestReadLiveOpenCodeTraceRequiresMarker(t *testing.T) {
	dir := t.TempDir()
	httpTrace := filepath.Join(dir, liveOpenCodeTraceHTTPFile)
	wsTrace := filepath.Join(dir, liveOpenCodeTraceWSFile)
	writeLiveOpenCodeTraceTestFile(t, httpTrace, "")
	writeLiveOpenCodeTraceTestFile(t, wsTrace, "")
	if _, err := readLiveOpenCodeTrace(dir); err == nil {
		t.Fatal("empty trace files did not fail the absent-marker check")
	}

	writeLiveOpenCodeTraceTestFile(t, httpTrace, liveOpenCodeTraceTestLine(t, liveOpenCodeTraceTestFields())+"\n")
	evidence, err := readLiveOpenCodeTrace(dir)
	if err != nil {
		t.Fatalf("valid trace evidence rejected: %v", err)
	}
	if len(evidence.http) != 1 || len(evidence.ws) != 0 {
		t.Fatalf("trace evidence counts = %d/%d, want 1/0", len(evidence.http), len(evidence.ws))
	}

	writeLiveOpenCodeTraceTestFile(t, wsTrace, "malformed\n")
	if _, err := readLiveOpenCodeTrace(dir); err == nil {
		t.Fatal("malformed websocket trace accepted because HTTP trace was valid")
	}
}

func TestLiveOpenCodeImage(t *testing.T) {
	if os.Getenv(liveOpenCodeImageEnv) != "1" {
		t.Skip("set FAZAI_LIVE_OPENCODE_IMAGE=1 to run the installed-OpenCode image probe")
	}
	transport, err := liveOpenCodeTransportMode()
	if err != nil {
		t.Fatalf("%s must be empty, acp or run", liveOpenCodeTransportEnv)
	}
	configMode, err := liveOpenCodeConfigMode()
	if err != nil {
		t.Fatalf("%s must be empty, default-agent or minimal", liveOpenCodeConfigEnv)
	}
	if configMode != "" && transport != liveOpenCodeTransportRun {
		t.Fatalf("%s is a plain-run diagnostic and cannot be used with the ACP transport", liveOpenCodeConfigEnv)
	}
	trace, err := liveOpenCodeTraceMode()
	if err != nil {
		t.Fatalf("%s must be empty, 0 or 1", liveOpenCodeTraceEnv)
	}
	switch transport {
	case liveOpenCodeTransportACP:
		runLiveOpenCodeImageACP(t, trace)
	case liveOpenCodeTransportRun:
		runLiveOpenCodeImagePlain(t, configMode, trace)
	default:
		t.Fatal("unreachable OpenCode image probe transport")
	}
}

func setupLiveOpenCodeImageProbe(t *testing.T) (code string, production []mcp.Tool, mcpExe string, markers liveOpenCodeImageMCPMarkers, catalogMode string) {
	t.Helper()
	code, err := newLiveOpenCodeImageCode()
	if err != nil {
		t.Fatal(err)
	}
	registry := requireLiveOpenCodeProductionRegistry(t, code)
	production = registry.List()
	mcpExe, markers = newLiveOpenCodeImageMCPWrapper(t, code)
	catalogMode, err = liveOpenCodeCatalogMode()
	if err != nil {
		t.Fatalf("%s must be empty, pinned or bundled", liveOpenCodeCatalogEnv)
	}
	return code, production, mcpExe, markers, catalogMode
}

func liveOpenCodeImageOptions(t *testing.T, mcpExe string, production []mcp.Tool) Options {
	t.Helper()
	return Options{
		Kind:              core.AgentOpenCode,
		MCPExecutable:     mcpExe,
		Socket:            filepath.Join(t.TempDir(), "fazai.sock"),
		SessionCapability: liveOpenCodeProbeCapability,
		Model:             os.Getenv(liveOpenCodeAgentModelEnv),
		KnownTools:        liveOpenCodeBareToolNames(production),
	}
}

func prepareLiveOpenCodeTrace(spec *openCodeLaunchSpec, enabled bool) (*liveOpenCodeTraceReport, error) {
	if !enabled {
		return nil, nil
	}
	if err := installLiveOpenCodeTrace(spec); err != nil {
		return nil, err
	}
	return wrapLiveOpenCodeTraceCleanup(spec), nil
}

func runLiveOpenCodeImageACP(t *testing.T, trace bool) {
	code, production, mcpExe, markers, catalogMode := setupLiveOpenCodeImageProbe(t)
	ctx, cancel := context.WithTimeout(context.Background(), liveOpenCodeProbeRunTimeout)
	defer cancel()

	opts := liveOpenCodeImageOptions(t, mcpExe, production)
	var initSeen Init
	initCalls := 0
	opts.OnInit = func(in Init) error {
		initCalls++
		initSeen = copyOpenCodeInit(in)
		return nil
	}
	privateRoot := ""
	var traceReport *liveOpenCodeTraceReport
	prepare := func(ctx context.Context, launchOpts Options) (*openCodeLaunchSpec, error) {
		spec, err := prepareLiveOpenCodeImageLaunch(ctx, launchOpts, catalogMode, nil)
		if err != nil {
			return nil, err
		}
		privateRoot = filepath.Dir(spec.cwd)
		traceReport, err = prepareLiveOpenCodeTrace(spec, trace)
		if err != nil {
			cleanupErr := spec.cleanup()
			if cleanupErr != nil {
				return nil, errors.Join(err, fmt.Errorf("clean up OpenCode image probe trace preparation: %w", cleanupErr))
			}
			return nil, err
		}
		return spec, nil
	}
	sess, err := newOpenCodeWithProcessStarter(ctx, opts, prepare, startRPCProcess)
	if err != nil {
		if traceReport != nil && traceReport.captured && traceReport.err != nil {
			t.Fatalf("NewOpenCode image probe failed: %v; trace validation failed: %v", err, traceReport.err)
		}
		t.Fatalf("NewOpenCode image probe failed: %v", err)
	}
	if sess == nil {
		t.Fatal("NewOpenCode image probe returned no session")
	}
	cleaned := false
	cleanup := func() {
		if cleaned {
			return
		}
		cleaned = true
		if err := sess.Close(); err != nil {
			t.Errorf("close image probe session: %v", err)
		}
		select {
		case <-sess.Done():
		case <-time.After(2 * time.Second):
			t.Error("image probe session was not reaped")
		}
		if privateRoot == "" {
			t.Error("image probe private root was not captured")
		} else if _, err := os.Lstat(privateRoot); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("image probe private tree remains after cleanup: %v", err)
		}
	}
	t.Cleanup(cleanup)

	if initCalls != 1 {
		t.Fatalf("OnInit ran %d times, want exactly one", initCalls)
	}
	if !reflect.DeepEqual(initSeen.Tools, liveOpenCodeCanonicalToolNames(production)) {
		t.Fatal("verified MCP tools differ from the exact production inventory")
	}
	if !reflect.DeepEqual(initSeen.Capabilities, []string{mcpServerName}) {
		t.Fatal("verified MCP capabilities differ from exactly fazai")
	}
	if initSeen.Model == "" || sess.Model() == "" {
		t.Fatal("verified effective model is empty")
	}

	var evs turnEvents
	res, turnErr := sess.Turn(ctx, liveOpenCodeImageProbePrompt(), evs.fn)
	events := evs.snapshot()
	cleanup()
	requireLiveOpenCodeTrace(t, "ACP image probe", traceReport)
	state := requireLiveOpenCodeImageMarkers(t, "ACP image probe", markers)
	if err := validateLiveOpenCodeImageToolUses(events, state.calls); err != nil {
		t.Fatalf("ACP image probe canonical ToolUse validation failed: %v", err)
	}
	if turnErr != nil {
		if state.calls == 0 {
			t.Fatalf("ACP image probe completed no validated fake MCP screenshot result; turn failed first: %v", turnErr)
		}
		t.Fatalf("ACP image probe completed %d validated fake MCP screenshot result(s) but the turn failed before a final answer: %v", state.calls, turnErr)
	}
	if res.Cancelled || res.SessionID != sess.sessionID || res.Model != sess.Model() || res.Usage.Turns != 1 {
		t.Fatal("ACP image probe returned an unexpected terminal result")
	}
	requireLiveOpenCodeImageFinalAnswer(t, "ACP image probe", state.calls, liveOpenCodeImageFinalText(events), code)
}

func runLiveOpenCodeImagePlain(t *testing.T, configMode string, trace bool) {
	code, production, mcpExe, markers, catalogMode := setupLiveOpenCodeImageProbe(t)
	ctx, cancel := context.WithTimeout(context.Background(), liveOpenCodeProbeRunTimeout)
	defer cancel()
	opts := liveOpenCodeImageOptions(t, mcpExe, production)

	spec, err := prepareLiveOpenCodeImageLaunch(ctx, opts, catalogMode, nil)
	if err != nil {
		t.Fatalf("plain-run image probe preparation failed: %v", err)
	}
	if spec == nil || spec.cleanup == nil {
		t.Fatal("plain-run image probe preparation returned an incomplete launch specification")
	}
	privateRoot := filepath.Dir(spec.cwd)
	cleaned := false
	cleanup := func() {
		if cleaned {
			return
		}
		cleaned = true
		if err := spec.cleanup(); err != nil {
			t.Errorf("clean up plain-run image probe private tree: %v", err)
		}
		if _, err := os.Lstat(privateRoot); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("plain-run image probe private tree remains after cleanup: %v", err)
		}
	}
	t.Cleanup(cleanup)

	if err := applyLiveOpenCodeConfigMode(spec, configMode); err != nil {
		cleanup()
		t.Fatalf("plain-run image probe config diagnostic setup failed: %v", err)
	}
	traceReport, err := prepareLiveOpenCodeTrace(spec, trace)
	if err != nil {
		cleanup()
		t.Fatalf("plain-run image probe trace setup failed: %v", err)
	}

	stdout, runErr := runLiveOpenCodePlainProbe(ctx, spec, liveOpenCodeImageProbePrompt())
	var obs liveOpenCodeRunObservation
	var parseErr error
	if runErr == nil {
		obs, parseErr = parseLiveOpenCodeRunOutput(stdout)
	}
	zeroBytes(stdout)
	cleanup()
	requireLiveOpenCodeTrace(t, "plain-run image probe", traceReport)

	state := requireLiveOpenCodeImageMarkers(t, "plain-run image probe", markers)
	if runErr != nil {
		if state.calls == 0 {
			t.Fatalf("plain-run image probe completed no validated fake MCP screenshot result; run failed first: %v", runErr)
		}
		t.Fatalf("plain-run image probe completed %d validated fake MCP screenshot result(s) but the run failed before a final answer: %v", state.calls, runErr)
	}
	if parseErr != nil {
		t.Fatalf("plain-run image probe JSON event validation failed: %v", parseErr)
	}
	if obs.sawError {
		t.Fatal("plain-run image probe emitted an error event")
	}
	if obs.failedScreenshot != 0 {
		t.Fatal("plain-run image probe screenshot execution failed before a validated image/png result")
	}
	if obs.successfulScreenshot != state.calls {
		t.Fatalf("plain-run image probe JSON shows %d successful screenshot call(s) for %d validated fake MCP result(s)", obs.successfulScreenshot, state.calls)
	}
	requireLiveOpenCodeImageFinalAnswer(t, "plain-run image probe", state.calls, obs.finalText, code)
}
