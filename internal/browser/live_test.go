//go:build linux

package browser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/ipc"
)

// The live test exercises the real daemon bridge, the real native host wrapper, the unpacked
// MV3 extension, and a real Chromium process against a loopback fixture. It is opt-in because it
// needs an isolated remote Wayland compositor and browser binaries; every process and server is
// bounded and cleaned up even when the test fails.
const (
	liveBrowserFlag         = "FAZAI_LIVE_BROWSER"
	liveAgentBrowserSess    = "p2-web"
	liveFixtureName         = "fazai phase 2"
	liveReconnectName       = "fazai reconnected"
	liveFixtureColor        = "green"
	liveConnectTimeout      = 90 * time.Second
	liveReconnectTimeout    = 45 * time.Second
	liveOpenTimeout         = 90 * time.Second
	liveCloseTimeout        = 20 * time.Second
	liveCallTimeout         = 35 * time.Second
	liveCommandTimeout      = 10 * time.Second
	liveMaxScreenshotBytes  = 5 << 20
	liveMaxScreenshotDim    = 16384
	liveMaxScreenshotPixels = 36_000_000
	liveChromiumLogFilename = "chromium.log"
	liveHostStderrFilename  = "native-host-stderr.log"
	liveDiagnosticTailBytes = 8 << 10
)

type liveTab struct {
	TabID    int    `json:"tab_id"`
	WindowID int    `json:"window_id"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	Active   bool   `json:"active"`
}

type liveTabsResult struct {
	Text  string    `json:"text"`
	Tabs  []liveTab `json:"tabs"`
	Total int       `json:"total"`
}

type liveSnapshotResult struct {
	Text       string `json:"text"`
	SnapshotID string `json:"snapshot_id"`
	TabID      int    `json:"tab_id"`
	URL        string `json:"url"`
}

type livePlainResult struct {
	Text string `json:"text"`
}

type liveTextResult struct {
	Text string `json:"text"`
	URL  string `json:"url"`
}

type liveWaitResult struct {
	Text  string `json:"text"`
	TabID int    `json:"tab_id"`
	URL   string `json:"url"`
}

type liveOpenResult struct {
	Text     string `json:"text"`
	TabID    int    `json:"tab_id"`
	WindowID int    `json:"window_id"`
	URL      string `json:"url"`
}

type liveScreenshotResult struct {
	Text     string `json:"text"`
	TabID    int    `json:"tab_id"`
	URL      string `json:"url"`
	Data     string `json:"data"`
	MimeType string `json:"mimeType"`
}

type liveDaemon struct {
	bridge  *Bridge
	cancel  context.CancelFunc
	done    chan error
	stopped bool
}

type liveCallOutcome struct {
	result json.RawMessage
	err    error
}

// TestLiveBrowserExtensionBridge runs only when FAZAI_LIVE_BROWSER=1 and both executable paths
// are absolute. It requires a preconfigured headless/nested Wayland environment and the
// agent-browser CLI; it never uses a real browser profile or user configuration directory.
func TestLiveBrowserExtensionBridge(t *testing.T) {
	if os.Getenv(liveBrowserFlag) != "1" {
		t.Skip("set FAZAI_LIVE_BROWSER=1 with FAZAI_BROWSER_BINARY, FAZAI_BROWSER_EXECUTABLE and WAYLAND_DISPLAY to run the live browser bridge test")
	}
	testStart := time.Now()
	binary := liveRequireExecutableEnv(t, "FAZAI_BROWSER_BINARY")
	browserExe := liveRequireExecutableEnv(t, "FAZAI_BROWSER_EXECUTABLE")
	if strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) == "" {
		t.Fatal("live browser test needs WAYLAND_DISPLAY from an isolated Wayland compositor")
	}
	agentBrowser, err := exec.LookPath("agent-browser")
	if err != nil {
		t.Fatalf("agent-browser CLI is not in PATH: %v", err)
	}

	fixturePath, err := liveFixturePath()
	if err != nil {
		t.Fatalf("resolve live fixture: %v", err)
	}
	if !filepath.IsAbs(fixturePath) {
		fixturePath, err = filepath.Abs(fixturePath)
		if err != nil {
			t.Fatalf("make fixture path absolute: %v", err)
		}
	}
	fixtureHTML, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read live fixture %s (integrate extension/testdata/fixture.html): %v", fixturePath, err)
	}
	extensionDir := filepath.Dir(filepath.Dir(fixturePath))
	if info, err := os.Stat(filepath.Join(extensionDir, "manifest.json")); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("extension manifest is missing under %s: %v", extensionDir, err)
	}

	fixtureServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "/fixture.html" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(fixtureHTML)
	}))
	t.Cleanup(fixtureServer.Close)
	fixtureURL := fixtureServer.URL + "/fixture.html"

	root := t.TempDir()
	socketPath := filepath.Join(root, "fazai.sock")
	configRoot := filepath.Join(root, "config")
	for _, dir := range []string{
		filepath.Join(root, "home"),
		configRoot,
		filepath.Join(root, "state"),
		filepath.Join(root, "cache"),
		filepath.Join(root, "data"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("create isolated directory %s: %v", dir, err)
		}
	}
	agentBrowserConfig := filepath.Join(root, "agent-browser.json")
	if err := os.WriteFile(agentBrowserConfig, []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write isolated agent-browser config: %v", err)
	}
	agentSocketDir := liveMakeAgentBrowserSocketDir(t)
	namespace := filepath.Base(agentSocketDir)
	env := liveBrowserEnv(os.Environ(), root, socketPath, namespace, agentSocketDir)

	d1 := liveStartDaemon(t, socketPath)
	t.Cleanup(func() { d1.stop(t) })

	installed, err := Install(configRoot, binary, "chromium")
	if err != nil {
		t.Fatalf("browser.Install: %v", err)
	}
	t.Logf("installed native host manifest %s", strings.Join(installed, ", "))
	chromiumLog := filepath.Join(root, liveChromiumLogFilename)
	hostStderrLog := liveCaptureHostStderr(t, configRoot, root)
	// Registered before the browser close defer so it runs after the browser exits, flushing
	// Chromium's log, and still before t.Cleanup removes the test root.
	defer liveLogDiagnosticTails(t, chromiumLog, hostStderrLog)
	profileDir := filepath.Join(configRoot, "chromium")
	chromiumArgs := liveChromiumArgs(chromiumLog)
	t.Logf("Chromium launch args: %s", chromiumArgs)

	liveRequireNoAgentBrowserSession(t, agentBrowser, root, env)
	// Closing the browser session before server/tempdir cleanups also runs on t.Fatal via defer;
	// t.Cleanup handles every process the test starts before this point.
	defer liveCloseAgentBrowser(t, agentBrowser, root, env)
	openStart := time.Now()
	openOutput, err := liveRunAgentBrowser(agentBrowser, root, env, liveOpenTimeout,
		"--session", liveAgentBrowserSess,
		"--headed",
		"--executable-path", browserExe,
		"--profile", profileDir,
		"--extension", extensionDir,
		"--args", chromiumArgs,
		"open", fixtureURL,
	)
	if err != nil {
		t.Fatalf("agent-browser open failed after %s: %v\n%s", time.Since(openStart).Round(time.Millisecond), err, liveClip(openOutput, 2000))
	}
	t.Logf("agent-browser open completed in %s: %s", time.Since(openStart).Round(time.Millisecond), liveClip(strings.TrimSpace(openOutput), 1000))

	firstConn, connectElapsed := liveAwaitConnection(t, d1.bridge, liveConnectTimeout)
	t.Logf("browser extension connected in %s after launch (waited %s after open returned)",
		time.Since(openStart).Round(time.Millisecond), connectElapsed.Round(time.Millisecond))
	if status := d1.bridge.Status(); status != "" {
		t.Fatalf("Status() after connect = %q, want empty", status)
	}

	var tabs liveTabsResult
	liveCall(t, d1.bridge, firstConn, "tabs", nil, &tabs)
	if tabs.Total < 1 || len(tabs.Tabs) == 0 {
		t.Fatalf("tabs returned no active browser tabs: %+v", tabs)
	}
	active := liveActiveTab(t, tabs, fixtureURL)
	originalTab := active.TabID
	t.Logf("active tab id=%d window=%d title=%q url=%s", active.TabID, active.WindowID, active.Title, active.URL)

	var waitRes liveWaitResult
	liveCall(t, d1.bridge, firstConn, "wait", map[string]any{
		"tab_id":     originalTab,
		"url":        fixtureURL,
		"timeout_ms": 10000,
	}, &waitRes)
	liveCheckWait(t, waitRes, originalTab, fixtureURL)

	snap1 := liveSnapshot(t, d1.bridge, firstConn, originalTab, fixtureURL)
	nameRef, _ := liveFindRef(t, snap1.Text, "textbox", "Name")
	selectRef, _ := liveFindRef(t, snap1.Text, "combobox", "")
	checkboxRef, checkboxStates := liveFindRef(t, snap1.Text, "checkbox", "")
	applyRef, _ := liveFindRef(t, snap1.Text, "button", "Apply")
	initialChecked := strings.Contains(checkboxStates, "[checked]")
	t.Logf("snapshot1 id=%s refs name=%s select=%s checkbox=%s(%s) apply=%s",
		snap1.SnapshotID, nameRef, selectRef, checkboxRef, checkboxStates, applyRef)

	var plain livePlainResult
	liveCall(t, d1.bridge, firstConn, "fill", map[string]any{
		"snapshot_id": snap1.SnapshotID,
		"ref":         nameRef,
		"text":        liveFixtureName,
	}, &plain)
	if !strings.Contains(plain.Text, nameRef) {
		t.Fatalf("fill result text = %q, want ref %s", plain.Text, nameRef)
	}
	if got := liveAgentBrowserGet(t, agentBrowser, root, env, "value", "#name"); got != liveFixtureName {
		t.Fatalf("agent-browser get value #name after fill = %q, want %q", got, liveFixtureName)
	}

	liveCall(t, d1.bridge, firstConn, "select", map[string]any{
		"snapshot_id": snap1.SnapshotID,
		"ref":         selectRef,
		"value":       liveFixtureColor,
	}, &plain)
	if !strings.Contains(plain.Text, selectRef) {
		t.Fatalf("select result text = %q, want ref %s", plain.Text, selectRef)
	}
	if got := liveAgentBrowserGet(t, agentBrowser, root, env, "value", "#color"); got != liveFixtureColor {
		t.Fatalf("agent-browser get value #color = %q, want %q", got, liveFixtureColor)
	} else {
		t.Logf("agent-browser independently verified #color=%q", got)
	}

	liveCall(t, d1.bridge, firstConn, "click", map[string]any{
		"snapshot_id": snap1.SnapshotID,
		"ref":         checkboxRef,
	}, &plain)
	snap2 := liveSnapshot(t, d1.bridge, firstConn, originalTab, fixtureURL)
	if snap2.SnapshotID == snap1.SnapshotID {
		t.Fatalf("fresh snapshot reused snapshot id %s", snap2.SnapshotID)
	}
	_, checkboxStates2 := liveFindRef(t, snap2.Text, "checkbox", "")
	gotChecked := strings.Contains(checkboxStates2, "[checked]")
	if gotChecked == initialChecked {
		t.Fatalf("checkbox checked state did not toggle: before=%q after=%q", checkboxStates, checkboxStates2)
	}
	rememberState := "unchecked"
	if gotChecked {
		rememberState = "checked"
	}
	expectedDetails := fmt.Sprintf("Color: %s; Remember: %s", liveFixtureColor, rememberState)
	nameRef2, _ := liveFindRef(t, snap2.Text, "textbox", "Name")
	applyRef2, _ := liveFindRef(t, snap2.Text, "button", "Apply")

	liveCall(t, d1.bridge, firstConn, "click", map[string]any{
		"snapshot_id": snap2.SnapshotID,
		"ref":         applyRef2,
	}, &plain)

	liveCall(t, d1.bridge, firstConn, "wait", map[string]any{
		"tab_id":     originalTab,
		"selector":   "#result",
		"url":        fixtureURL,
		"timeout_ms": 5000,
	}, &waitRes)
	liveCheckWait(t, waitRes, originalTab, fixtureURL)

	expected := "Hello, " + liveFixtureName
	var textRes liveTextResult
	liveCall(t, d1.bridge, firstConn, "text", nil, &textRes)
	if textRes.URL != fixtureURL {
		t.Fatalf("text url = %q, want %q", textRes.URL, fixtureURL)
	}
	if !strings.Contains(textRes.Text, expected) {
		t.Fatalf("page text does not contain %q: %.1000s", expected, textRes.Text)
	}
	if got := liveAgentBrowserGet(t, agentBrowser, root, env, "text", "#result"); got != expected {
		t.Fatalf("agent-browser get text #result = %q, want %q", got, expected)
	}
	details := liveAgentBrowserGet(t, agentBrowser, root, env, "text", "#details")
	if details != expectedDetails {
		t.Fatalf("agent-browser get text #details = %q, want %q", details, expectedDetails)
	}
	t.Logf("agent-browser independently verified #result=%q details=%q", expected, details)

	var shot liveScreenshotResult
	liveCall(t, d1.bridge, firstConn, "screenshot", nil, &shot)
	liveCheckScreenshot(t, shot, originalTab, fixtureURL)

	nameBeforeStale := liveAgentBrowserGet(t, agentBrowser, root, env, "value", "#name")
	if nameBeforeStale != liveFixtureName {
		t.Fatalf("agent-browser get value #name before stale fill = %q, want %q", nameBeforeStale, liveFixtureName)
	}
	staleErr, _ := liveCallError(t, d1.bridge, firstConn, "fill", map[string]any{
		"snapshot_id": snap1.SnapshotID,
		"ref":         nameRef,
		"text":        "must not apply",
	}, liveCommandTimeout)
	if msg := strings.ToLower(staleErr.Error()); !strings.Contains(msg, "snapshot") && !strings.Contains(msg, "stale") {
		t.Fatalf("stale snapshot error = %v, want snapshot/stale rejection", staleErr)
	}
	liveCall(t, d1.bridge, firstConn, "text", nil, &textRes)
	if !strings.Contains(textRes.Text, expected) {
		t.Fatalf("stale fill changed the page: %.1000s", textRes.Text)
	}
	if got := liveAgentBrowserGet(t, agentBrowser, root, env, "value", "#name"); got != nameBeforeStale {
		t.Fatalf("stale fill changed #name to %q, want unchanged %q", got, nameBeforeStale)
	}

	cancelCtx, cancelWait := context.WithCancel(context.Background())
	defer cancelWait()
	waitRaw := liveMarshalArgs(t, "wait", map[string]any{
		"tab_id":     originalTab,
		"selector":   "#fazai-live-missing",
		"timeout_ms": 5000,
	})
	waitOutcome := make(chan liveCallOutcome, 1)
	go func() {
		result, err := d1.bridge.Call(cancelCtx, firstConn, "wait", waitRaw)
		waitOutcome <- liveCallOutcome{result: result, err: err}
	}()
	liveAwaitActiveCall(t, d1.bridge, 5*time.Second)
	time.Sleep(150 * time.Millisecond)
	cancelStart := time.Now()
	cancelWait()
	select {
	case outcome := <-waitOutcome:
		cancelElapsed := time.Since(cancelStart)
		if outcome.err == nil {
			t.Fatalf("canceled wait succeeded after %s: %.300s", cancelElapsed.Round(time.Millisecond), string(outcome.result))
		}
		if !errors.Is(outcome.err, context.Canceled) {
			t.Fatalf("canceled wait error = %v, want context.Canceled", outcome.err)
		}
		if cancelElapsed > 3*time.Second {
			t.Fatalf("canceled wait took %s, want under 3s", cancelElapsed.Round(time.Millisecond))
		}
		t.Logf("bridge wait canceled in %s: %v", cancelElapsed.Round(time.Millisecond), outcome.err)
	case <-time.After(5 * time.Second):
		t.Fatal("canceled wait did not return within 5s")
	}
	recoveryStart := time.Now()
	liveCall(t, d1.bridge, firstConn, "tabs", nil, &tabs)
	t.Logf("bridge recovered after cancellation in %s", time.Since(recoveryStart).Round(time.Millisecond))
	liveActiveTab(t, tabs, fixtureURL)

	var openRes liveOpenResult
	liveCall(t, d1.bridge, firstConn, "open", map[string]any{"url": fixtureURL}, &openRes)
	if openRes.TabID < 0 || openRes.TabID == originalTab {
		t.Fatalf("open returned tab_id=%d, original=%d", openRes.TabID, originalTab)
	}
	newTabID := openRes.TabID
	liveCall(t, d1.bridge, firstConn, "wait", map[string]any{
		"tab_id":     newTabID,
		"url":        fixtureURL,
		"timeout_ms": 10000,
	}, &waitRes)
	liveCheckWait(t, waitRes, newTabID, fixtureURL)
	liveCall(t, d1.bridge, firstConn, "tabs", nil, &tabs)
	active = liveActiveTab(t, tabs, fixtureURL)
	if active.TabID != newTabID {
		t.Fatalf("active tab after open = %d, want %d", active.TabID, newTabID)
	}
	liveRequireTab(t, tabs, originalTab, true, false)
	liveRequireTab(t, tabs, newTabID, true, true)

	liveCall(t, d1.bridge, firstConn, "close", map[string]any{"tab_id": newTabID}, &plain)
	if !strings.Contains(plain.Text, fmt.Sprintf("%d", newTabID)) {
		t.Fatalf("close result text = %q, want tab id %d", plain.Text, newTabID)
	}
	closeDeadline := time.Now().Add(5 * time.Second)
	for {
		liveCall(t, d1.bridge, firstConn, "tabs", nil, &tabs)
		newPresent := false
		originalActive := false
		for _, tab := range tabs.Tabs {
			if tab.TabID == newTabID {
				newPresent = true
			}
			if tab.TabID == originalTab && tab.Active {
				originalActive = true
			}
		}
		if !newPresent && originalActive {
			break
		}
		if time.Now().After(closeDeadline) {
			t.Fatalf("tab %d did not close or original tab did not reactivate: %+v", newTabID, tabs)
		}
		time.Sleep(100 * time.Millisecond)
	}
	liveCall(t, d1.bridge, firstConn, "text", nil, &textRes)
	if !strings.Contains(textRes.Text, expected) {
		t.Fatalf("abandoned tab lost page state: %.1000s", textRes.Text)
	}

	// Restarting the daemon must make the native host exit and the extension reconnect with a
	// fresh capability token; the old token and old snapshot must not work on the new session.
	d1.stop(t)
	if _, err := d1.bridge.Connection(); err == nil {
		t.Fatal("closed bridge still reports a connection")
	}
	d2 := liveStartDaemon(t, socketPath)
	t.Cleanup(func() { d2.stop(t) })
	reconnectStart := time.Now()
	secondConn, reconnectWait := liveAwaitConnection(t, d2.bridge, liveReconnectTimeout)
	t.Logf("browser extension reconnected in %s (wait %s)", time.Since(reconnectStart).Round(time.Millisecond), reconnectWait.Round(time.Millisecond))
	if secondConn == firstConn {
		t.Fatal("reconnected session reused the old capability token")
	}
	if status := d2.bridge.Status(); status != "" {
		t.Fatalf("Status() after reconnect = %q, want empty", status)
	}
	oldTokenErr, _ := liveCallError(t, d2.bridge, firstConn, "tabs", nil, liveCommandTimeout)
	if msg := strings.ToLower(oldTokenErr.Error()); !strings.Contains(msg, "stale") && !strings.Contains(msg, "unknown") {
		t.Fatalf("old token rejection = %v, want stale/unknown token error", oldTokenErr)
	}

	liveCall(t, d2.bridge, secondConn, "tabs", nil, &tabs)
	active = liveActiveTab(t, tabs, fixtureURL)
	if active.TabID != originalTab {
		t.Fatalf("active tab after reconnect = %d, want %d", active.TabID, originalTab)
	}
	liveCall(t, d2.bridge, secondConn, "text", nil, &textRes)
	if !strings.Contains(textRes.Text, expected) {
		t.Fatalf("page state lost across reconnect: %.1000s", textRes.Text)
	}
	nameBeforeRejected := liveAgentBrowserGet(t, agentBrowser, root, env, "value", "#name")
	if nameBeforeRejected != liveFixtureName {
		t.Fatalf("agent-browser get value #name after reconnect = %q, want %q", nameBeforeRejected, liveFixtureName)
	}
	oldSnapshotErr, _ := liveCallError(t, d2.bridge, secondConn, "fill", map[string]any{
		"snapshot_id": snap2.SnapshotID,
		"ref":         nameRef2,
		"text":        "must not apply",
	}, liveCommandTimeout)
	if msg := strings.ToLower(oldSnapshotErr.Error()); !strings.Contains(msg, "snapshot") && !strings.Contains(msg, "stale") {
		t.Fatalf("old snapshot rejection = %v, want snapshot/stale error", oldSnapshotErr)
	}
	if got := liveAgentBrowserGet(t, agentBrowser, root, env, "value", "#name"); got != nameBeforeRejected {
		t.Fatalf("old snapshot fill changed #name to %q, want unchanged %q", got, nameBeforeRejected)
	}

	snap3 := liveSnapshot(t, d2.bridge, secondConn, originalTab, fixtureURL)
	if snap3.SnapshotID == snap2.SnapshotID {
		t.Fatalf("reconnected snapshot reused old snapshot id %s", snap3.SnapshotID)
	}
	nameRef3, _ := liveFindRef(t, snap3.Text, "textbox", "Name")
	applyRef3, _ := liveFindRef(t, snap3.Text, "button", "Apply")
	liveCall(t, d2.bridge, secondConn, "fill", map[string]any{
		"snapshot_id": snap3.SnapshotID,
		"ref":         nameRef3,
		"text":        liveReconnectName,
	}, &plain)
	if got := liveAgentBrowserGet(t, agentBrowser, root, env, "value", "#name"); got != liveReconnectName {
		t.Fatalf("agent-browser get value #name after reconnect fill = %q, want %q", got, liveReconnectName)
	}
	liveCall(t, d2.bridge, secondConn, "click", map[string]any{
		"snapshot_id": snap3.SnapshotID,
		"ref":         applyRef3,
	}, &plain)
	liveCall(t, d2.bridge, secondConn, "wait", map[string]any{
		"tab_id":     originalTab,
		"selector":   "#result",
		"url":        fixtureURL,
		"timeout_ms": 5000,
	}, &waitRes)
	liveCheckWait(t, waitRes, originalTab, fixtureURL)
	expectedReconnect := "Hello, " + liveReconnectName
	if expectedReconnect == expected {
		t.Fatalf("reconnect fixture name did not change the expected result: %q", expected)
	}
	liveCall(t, d2.bridge, secondConn, "text", nil, &textRes)
	if !strings.Contains(textRes.Text, expectedReconnect) {
		t.Fatalf("page text after reconnect action does not contain %q: %.1000s", expectedReconnect, textRes.Text)
	}
	if got := liveAgentBrowserGet(t, agentBrowser, root, env, "text", "#result"); got != expectedReconnect {
		t.Fatalf("agent-browser get text #result after reconnect = %q, want %q", got, expectedReconnect)
	}
	if got := liveAgentBrowserGet(t, agentBrowser, root, env, "text", "#details"); got != expectedDetails {
		t.Fatalf("agent-browser get text #details after reconnect = %q, want %q", got, expectedDetails)
	}
	t.Logf("live browser bridge test completed in %s", time.Since(testStart).Round(time.Millisecond))
}

func TestLiveBrowserEnvSocketDirIsolation(t *testing.T) {
	socketDir := "/tmp/fab-1234567890"
	namespace := filepath.Base(socketDir)
	env := liveBrowserEnv([]string{
		"PATH=/usr/bin",
		"HOME=/inherited/home",
		"FAZAI_SOCKET=/inherited/fazai.sock",
		"AGENT_BROWSER_CONFIG=/inherited/agent-browser.json",
		"AGENT_BROWSER_NAMESPACE=inherited-namespace",
		"AGENT_BROWSER_NO_XVFB=0",
		"AGENT_BROWSER_SOCKET_DIR=/inherited/socket-dir",
	}, "/isolated", "/isolated/fazai.sock", namespace, socketDir)

	values := make(map[string][]string)
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = append(values[key], value)
		if strings.Contains(value, "/inherited") || strings.Contains(value, "inherited-namespace") {
			t.Fatalf("inherited environment value leaked into isolated environment: %q", entry)
		}
	}
	want := map[string]string{
		"HOME":                     "/isolated/home",
		"FAZAI_SOCKET":             "/isolated/fazai.sock",
		"AGENT_BROWSER_CONFIG":     "/isolated/agent-browser.json",
		"AGENT_BROWSER_NAMESPACE":  namespace,
		"AGENT_BROWSER_NO_XVFB":    "1",
		"AGENT_BROWSER_SOCKET_DIR": socketDir,
	}
	for key, wantValue := range want {
		gotValues := values[key]
		if len(gotValues) != 1 || gotValues[0] != wantValue {
			t.Fatalf("%s values = %v, want exactly %q", key, gotValues, wantValue)
		}
	}
}

func TestLiveBrowserDiagnosticArgs(t *testing.T) {
	logPath := "/tmp/live-root/chromium.log"
	args := strings.Split(liveChromiumArgs(logPath), ",")
	for _, want := range []string{
		"--ozone-platform=wayland",
		"--enable-logging",
		"--log-file=" + logPath,
		"--v=1",
	} {
		found := false
		for _, arg := range args {
			if arg == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("liveChromiumArgs(%q) = %q, missing %q", logPath, strings.Join(args, ","), want)
		}
	}

	t.Setenv("FAZAI_LIVE_CONTAINER", "1")
	args = strings.Split(liveChromiumArgs(logPath), ",")
	for _, want := range []string{"--no-sandbox", "--disable-dev-shm-usage", "--disable-gpu", "--log-file=" + logPath} {
		found := false
		for _, arg := range args {
			if arg == want {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("liveChromiumArgs container = %q, missing %q", strings.Join(args, ","), want)
		}
	}
}

func TestLiveHostWrapperWithStderr(t *testing.T) {
	script := []byte("#!/bin/sh\nexec '/opt/fazai' browser-host \"$@\"\n")
	logPath := "/tmp/it's a root/native-host-stderr.log"
	got, err := liveHostWrapperWithStderr(script, logPath)
	if err != nil {
		t.Fatalf("liveHostWrapperWithStderr: %v", err)
	}
	want := "#!/bin/sh\nexec '/opt/fazai' browser-host \"$@\" 2>>" + installShellQuote(logPath) + "\n"
	if string(got) != want {
		t.Fatalf("instrumented wrapper = %q, want %q", got, want)
	}
	if _, err := liveHostWrapperWithStderr([]byte("#!/bin/sh\nexec fazai browser-host\n"), logPath); err == nil {
		t.Fatal("liveHostWrapperWithStderr accepted an unexpected wrapper format")
	}
}

func TestLiveReadTailBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), liveChromiumLogFilename)
	if err := os.WriteFile(path, []byte("0123456789"), 0o600); err != nil {
		t.Fatalf("write log: %v", err)
	}
	got, err := liveReadTail(path, 4)
	if err != nil {
		t.Fatalf("liveReadTail bounded: %v", err)
	}
	if got != "6789" {
		t.Fatalf("liveReadTail bounded = %q, want %q", got, "6789")
	}
	got, err = liveReadTail(path, 100)
	if err != nil {
		t.Fatalf("liveReadTail full: %v", err)
	}
	if got != "0123456789" {
		t.Fatalf("liveReadTail full = %q, want %q", got, "0123456789")
	}
	if _, err := liveReadTail(filepath.Join(filepath.Dir(path), "missing.log"), 4); err == nil {
		t.Fatal("liveReadTail succeeded for a missing file")
	}
}

func liveRequireExecutableEnv(t *testing.T, key string) string {
	t.Helper()
	path := os.Getenv(key)
	if path == "" || !filepath.IsAbs(path) {
		t.Fatalf("%s must be an absolute path to an executable, got %q", key, path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("%s %q: %v", key, path, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("%s %q is not a regular file", key, path)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("%s %q is not executable", key, path)
	}
	return path
}

func liveFixturePath() (string, error) {
	var candidates []string
	if _, file, _, ok := runtime.Caller(0); ok {
		if abs, err := filepath.Abs(file); err == nil {
			candidates = append(candidates, filepath.Join(filepath.Dir(abs), "..", "..", "extension", "testdata", "fixture.html"))
		}
	}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(wd, "..", "..", "extension", "testdata", "fixture.html"))
	}
	for _, candidate := range candidates {
		candidate = filepath.Clean(candidate)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("fixture not found; tried %s", strings.Join(candidates, ", "))
}

// liveMakeAgentBrowserSocketDir keeps the agent-browser control socket well inside the
// 103-byte Unix socket path limit reported by agent-browser 0.37.1. The cleanup is registered
// before anything else can fail or spawn work that uses the directory.
func liveMakeAgentBrowserSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "fab-")
	if err != nil {
		t.Fatalf("create short private agent-browser socket dir: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove agent-browser socket dir %s: %v", dir, err)
		}
	})
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("make agent-browser socket dir %s private: %v", dir, err)
	}
	return dir
}

func liveBrowserEnv(base []string, root, socketPath, namespace, agentSocketDir string) []string {
	drop := map[string]bool{
		"HOME":            true,
		"XDG_CONFIG_HOME": true,
		"XDG_STATE_HOME":  true,
		"XDG_CACHE_HOME":  true,
		"XDG_DATA_HOME":   true,
		"FAZAI_SOCKET":    true,
	}
	env := make([]string, 0, len(base)+12)
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if drop[key] || strings.HasPrefix(key, "AGENT_BROWSER_") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env,
		"HOME="+filepath.Join(root, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(root, "config"),
		"XDG_STATE_HOME="+filepath.Join(root, "state"),
		"XDG_CACHE_HOME="+filepath.Join(root, "cache"),
		"XDG_DATA_HOME="+filepath.Join(root, "data"),
		"FAZAI_SOCKET="+socketPath,
		"AGENT_BROWSER_NO_XVFB=1",
		"AGENT_BROWSER_NAMESPACE="+namespace,
		"AGENT_BROWSER_CONFIG="+filepath.Join(root, "agent-browser.json"),
		"AGENT_BROWSER_SOCKET_DIR="+agentSocketDir,
	)
	return env
}

func liveChromiumArgs(logPath string) string {
	args := "--ozone-platform=wayland"
	if os.Getenv("FAZAI_LIVE_CONTAINER") == "1" {
		args += ",--no-sandbox,--disable-dev-shm-usage,--disable-gpu"
	}
	// Keep Chromium's file log at info level so extension console messages and native messaging
	// launch errors are recorded in the private test root.
	args += ",--enable-logging,--log-file=" + logPath + ",--v=1"
	return args
}

// liveCaptureHostStderr appends a stderr-only redirect for the test's own native host to the
// freshly installed throwaway wrapper. The wrapper command, arguments and stdout stay unchanged.
func liveCaptureHostStderr(t *testing.T, configRoot, root string) string {
	t.Helper()
	wrapper := filepath.Join(configRoot, "fazai", "browser-host")
	logPath := filepath.Join(root, liveHostStderrFilename)
	script, err := os.ReadFile(wrapper)
	if err != nil {
		t.Fatalf("read installed browser host wrapper %s: %v", wrapper, err)
	}
	updated, err := liveHostWrapperWithStderr(script, logPath)
	if err != nil {
		t.Fatalf("instrument browser host wrapper %s: %v", wrapper, err)
	}
	if err := os.WriteFile(wrapper, updated, 0o700); err != nil {
		t.Fatalf("write instrumented browser host wrapper %s: %v", wrapper, err)
	}
	return logPath
}

func liveHostWrapperWithStderr(script []byte, logPath string) ([]byte, error) {
	const suffix = " \"$@\"\n"
	text := string(script)
	if !strings.HasSuffix(text, suffix) || strings.Count(text, suffix) != 1 {
		return nil, fmt.Errorf("unexpected wrapper format: %q", liveClip(text, 200))
	}
	instrumented := strings.TrimSuffix(text, suffix) + " \"$@\" 2>>" + installShellQuote(logPath) + "\n"
	return []byte(instrumented), nil
}

func liveLogDiagnosticTails(t *testing.T, paths ...string) {
	t.Helper()
	if !t.Failed() {
		return
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		tail, err := liveReadTail(path, liveDiagnosticTailBytes)
		if err != nil {
			t.Logf("diagnostic tail %s unavailable: %v", filepath.Base(path), err)
			continue
		}
		if strings.TrimSpace(tail) == "" {
			t.Logf("diagnostic tail %s is empty", filepath.Base(path))
			continue
		}
		t.Logf("diagnostic tail %s (last %d bytes):\n%s",
			filepath.Base(path), len(tail), strings.TrimRight(tail, "\n"))
	}
}

func liveReadTail(path string, maxBytes int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	start := int64(0)
	if info.Size() > int64(maxBytes) {
		start = info.Size() - int64(maxBytes)
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func liveStartDaemon(t *testing.T, socketPath string) *liveDaemon {
	t.Helper()
	bridge := New()
	srv := &ipc.Server{}
	bridge.Register(srv)
	if err := srv.Listen(socketPath); err != nil {
		_ = bridge.Close()
		t.Fatalf("listen on %s: %v", socketPath, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(ctx)
	}()
	return &liveDaemon{bridge: bridge, cancel: cancel, done: done}
}

func (d *liveDaemon) stop(t *testing.T) {
	t.Helper()
	if d.stopped {
		return
	}
	d.stopped = true
	d.cancel()
	_ = d.bridge.Close()
	select {
	case err := <-d.done:
		if err != nil {
			t.Errorf("ipc server stopped with error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Errorf("ipc server did not stop within 5s")
	}
}

func liveAwaitConnection(t *testing.T, bridge *Bridge, timeout time.Duration) (string, time.Duration) {
	t.Helper()
	start := time.Now()
	deadline := start.Add(timeout)
	for {
		connection, err := bridge.Connection()
		if err == nil && connection != "" {
			return connection, time.Since(start)
		}
		if time.Now().After(deadline) {
			t.Fatalf("browser extension did not connect within %s: %v (status %q)", timeout, err, bridge.Status())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func liveRunAgentBrowser(bin, dir string, env []string, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		if err == nil {
			err = ctx.Err()
		} else {
			err = fmt.Errorf("%w: %v", ctx.Err(), err)
		}
	}
	return string(out), err
}

type liveSessionState uint8

const (
	liveSessionUnknown liveSessionState = iota
	liveSessionActive
	liveSessionInactive
)

// liveAgentBrowserSessionState queries session p2-web with the same typed JSON shape used by
// extension/testdata/live-agent.sh, so JSON is parsed instead of display text.
func liveAgentBrowserSessionState(bin, dir string, env []string) (liveSessionState, string) {
	out, err := liveRunAgentBrowser(bin, dir, env, liveCommandTimeout, "--session", liveAgentBrowserSess, "session", "info", "--json")
	if err != nil {
		return liveSessionUnknown, fmt.Sprintf("agent-browser session info failed: %v: %s", err, liveClip(strings.TrimSpace(out), 1000))
	}
	var info struct {
		Data *struct {
			Active *bool `json:"active"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		return liveSessionUnknown, fmt.Sprintf("decode session info JSON: %v: %.500s", err, strings.TrimSpace(out))
	}
	if info.Data == nil || info.Data.Active == nil {
		return liveSessionUnknown, fmt.Sprintf("session info JSON has no boolean data.active: %.500s", strings.TrimSpace(out))
	}
	if *info.Data.Active {
		return liveSessionActive, out
	}
	return liveSessionInactive, out
}

func liveRequireNoAgentBrowserSession(t *testing.T, bin, dir string, env []string) {
	t.Helper()
	state, raw := liveAgentBrowserSessionState(bin, dir, env)
	switch state {
	case liveSessionInactive:
		return
	case liveSessionActive:
		t.Fatalf("preexisting agent-browser session %q is active; refusing to launch: %s", liveAgentBrowserSess, liveClip(raw, 1000))
	default:
		t.Fatalf("could not inspect agent-browser session %q before launch: %s", liveAgentBrowserSess, raw)
	}
}

func liveCloseAgentBrowser(t *testing.T, bin, dir string, env []string) {
	t.Helper()
	state, raw := liveAgentBrowserSessionState(bin, dir, env)
	if state != liveSessionInactive {
		if state == liveSessionUnknown {
			t.Errorf("could not inspect agent-browser session %q before close: %s", liveAgentBrowserSess, raw)
		}
		closeOut, closeErr := liveRunAgentBrowser(bin, dir, env, liveCloseTimeout, "--session", liveAgentBrowserSess, "close")
		if closeErr != nil {
			t.Errorf("agent-browser close failed: %v: %s", closeErr, liveClip(strings.TrimSpace(closeOut), 1000))
		} else {
			t.Logf("agent-browser close: %s", liveClip(strings.TrimSpace(closeOut), 500))
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		state, raw = liveAgentBrowserSessionState(bin, dir, env)
		switch state {
		case liveSessionInactive:
			return
		case liveSessionActive:
			if time.Now().After(deadline) {
				t.Errorf("agent-browser session %q is still active after close: %s", liveAgentBrowserSess, liveClip(raw, 1000))
				return
			}
			time.Sleep(250 * time.Millisecond)
		default:
			t.Errorf("could not confirm agent-browser session %q closed after close: %s", liveAgentBrowserSess, raw)
			return
		}
	}
}

func liveAgentBrowserGet(t *testing.T, bin, dir string, env []string, what, selector string) string {
	t.Helper()
	out, err := liveRunAgentBrowser(bin, dir, env, liveCommandTimeout, "--session", liveAgentBrowserSess, "get", what, selector)
	if err != nil {
		t.Fatalf("agent-browser get %s %s failed: %v: %s", what, selector, err, liveClip(strings.TrimSpace(out), 1000))
	}
	return strings.TrimSpace(out)
}

func liveAwaitActiveCall(t *testing.T, bridge *Bridge, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		bridge.mu.Lock()
		active := bridge.session != nil && bridge.session.active != nil
		bridge.mu.Unlock()
		if active {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("wait command was not delivered to the browser session")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func liveMarshalArgs(t *testing.T, method string, args any) json.RawMessage {
	t.Helper()
	if args == nil {
		return nil
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal %s args: %v", method, err)
	}
	return raw
}

func liveCall(t *testing.T, bridge *Bridge, connection, method string, args any, out any) time.Duration {
	t.Helper()
	raw := liveMarshalArgs(t, method, args)
	ctx, cancel := context.WithTimeout(context.Background(), liveCallTimeout)
	defer cancel()
	start := time.Now()
	result, err := bridge.Call(ctx, connection, method, raw)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("bridge %s failed after %s: %v", method, elapsed.Round(time.Millisecond), err)
	}
	if out != nil {
		if err := json.Unmarshal(result, out); err != nil {
			t.Fatalf("decode %s result: %v (result %.300s)", method, err, string(result))
		}
	}
	t.Logf("bridge %-10s %8s", method, elapsed.Round(time.Millisecond))
	return elapsed
}

func liveCallError(t *testing.T, bridge *Bridge, connection, method string, args any, timeout time.Duration) (error, time.Duration) {
	t.Helper()
	raw := liveMarshalArgs(t, method, args)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	start := time.Now()
	result, err := bridge.Call(ctx, connection, method, raw)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatalf("bridge %s unexpectedly succeeded after %s: %.300s", method, elapsed.Round(time.Millisecond), string(result))
	}
	t.Logf("bridge %-10s %8s expected error: %v", method, elapsed.Round(time.Millisecond), err)
	return err, elapsed
}

func liveActiveTab(t *testing.T, result liveTabsResult, fixtureURL string) liveTab {
	t.Helper()
	var active liveTab
	activeCount := 0
	for _, tab := range result.Tabs {
		if tab.TabID < 0 || tab.WindowID < 0 {
			t.Fatalf("tab has invalid ids: %+v", tab)
		}
		if tab.Active {
			activeCount++
			active = tab
		}
	}
	if activeCount != 1 {
		t.Fatalf("tabs have %d active entries, want 1: %+v", activeCount, result)
	}
	if active.URL != fixtureURL {
		t.Fatalf("active tab url = %q, want %q", active.URL, fixtureURL)
	}
	return active
}

func liveRequireTab(t *testing.T, result liveTabsResult, tabID int, wantPresent, wantActive bool) {
	t.Helper()
	for _, tab := range result.Tabs {
		if tab.TabID != tabID {
			continue
		}
		if !wantPresent {
			t.Fatalf("tab %d is still present: %+v", tabID, result)
		}
		if tab.Active != wantActive {
			t.Fatalf("tab %d active=%v, want %v: %+v", tabID, tab.Active, wantActive, result)
		}
		return
	}
	if wantPresent {
		t.Fatalf("tab %d is missing: %+v", tabID, result)
	}
}

func liveCheckWait(t *testing.T, result liveWaitResult, tabID int, fixtureURL string) {
	t.Helper()
	if result.TabID != tabID {
		t.Fatalf("wait tab_id = %d, want %d", result.TabID, tabID)
	}
	if result.URL != fixtureURL {
		t.Fatalf("wait url = %q, want %q", result.URL, fixtureURL)
	}
	if result.Text == "" {
		t.Fatal("wait returned empty text")
	}
}

func liveSnapshot(t *testing.T, bridge *Bridge, connection string, tabID int, fixtureURL string) liveSnapshotResult {
	t.Helper()
	var snap liveSnapshotResult
	liveCall(t, bridge, connection, "snapshot", nil, &snap)
	if snap.SnapshotID == "" {
		t.Fatal("snapshot returned an empty snapshot_id")
	}
	if snap.TabID != tabID {
		t.Fatalf("snapshot tab_id = %d, want %d", snap.TabID, tabID)
	}
	if snap.URL != fixtureURL {
		t.Fatalf("snapshot url = %q, want %q", snap.URL, fixtureURL)
	}
	if snap.Text == "" || !strings.Contains(snap.Text, snap.SnapshotID) {
		t.Fatalf("snapshot text is missing id %s: %.1000s", snap.SnapshotID, snap.Text)
	}
	return snap
}

func liveFindRef(t *testing.T, snapshotText, role, name string) (string, string) {
	t.Helper()
	for _, line := range strings.Split(snapshotText, "\n") {
		ref, lineRole, lineName, states, ok := liveParseInteractiveLine(line)
		if !ok || lineRole != role {
			continue
		}
		if name != "" && lineName != name {
			continue
		}
		return ref, states
	}
	t.Fatalf("snapshot has no %s %q:\n%s", role, name, liveClip(snapshotText, 2000))
	return "", ""
}

func liveParseInteractiveLine(line string) (ref, role, name, states string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "@e") {
		return "", "", "", "", false
	}
	index := strings.IndexAny(trimmed, " \t")
	if index < 0 {
		return "", "", "", "", false
	}
	ref = trimmed[:index]
	rest := strings.TrimLeft(trimmed[index:], " \t")
	index = strings.IndexAny(rest, " \t")
	if index < 0 {
		return "", "", "", "", false
	}
	role = rest[:index]
	rest = strings.TrimLeft(rest[index:], " \t")
	if !strings.HasPrefix(rest, `"`) {
		return "", "", "", "", false
	}
	decoder := json.NewDecoder(strings.NewReader(rest))
	if err := decoder.Decode(&name); err != nil {
		return "", "", "", "", false
	}
	states = strings.TrimSpace(rest[decoder.InputOffset():])
	return ref, role, name, states, true
}

func liveCheckScreenshot(t *testing.T, shot liveScreenshotResult, tabID int, fixtureURL string) {
	t.Helper()
	if shot.TabID != tabID {
		t.Fatalf("screenshot tab_id = %d, want %d", shot.TabID, tabID)
	}
	if shot.URL != fixtureURL {
		t.Fatalf("screenshot url = %q, want %q", shot.URL, fixtureURL)
	}
	if shot.Data == "" {
		t.Fatal("screenshot returned no image data")
	}
	if len(shot.Data) > base64.StdEncoding.EncodedLen(liveMaxScreenshotBytes) {
		t.Fatalf("screenshot base64 data is larger than %d decoded bytes: %d chars", liveMaxScreenshotBytes, len(shot.Data))
	}
	var wantFormat string
	switch shot.MimeType {
	case "image/png":
		wantFormat = "png"
	case "image/jpeg":
		wantFormat = "jpeg"
	default:
		t.Fatalf("screenshot mimeType = %q, want image/png or image/jpeg", shot.MimeType)
	}
	raw, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		t.Fatalf("decode screenshot base64 (encoded %d chars): %v", len(shot.Data), err)
	}
	if len(raw) == 0 || len(raw) > liveMaxScreenshotBytes {
		t.Fatalf("screenshot raw size = %d bytes, want 1..%d", len(raw), liveMaxScreenshotBytes)
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode screenshot image header in memory (%d bytes): %v", len(raw), err)
	}
	if format != wantFormat {
		t.Fatalf("screenshot header format = %q, mimeType = %q", format, shot.MimeType)
	}
	if config.Width <= 0 || config.Height <= 0 {
		t.Fatalf("screenshot image has invalid dimensions %dx%d", config.Width, config.Height)
	}
	if config.Width > liveMaxScreenshotDim || config.Height > liveMaxScreenshotDim {
		t.Fatalf("screenshot dimensions %dx%d exceed %d pixels per edge", config.Width, config.Height, liveMaxScreenshotDim)
	}
	if int64(config.Width) > int64(liveMaxScreenshotPixels)/int64(config.Height) {
		t.Fatalf("screenshot %dx%d exceeds %d pixels", config.Width, config.Height, liveMaxScreenshotPixels)
	}
	img, decodedFormat, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode screenshot image in memory (%d bytes): %v", len(raw), err)
	}
	if decodedFormat != wantFormat {
		t.Fatalf("screenshot decoded format = %q, mimeType = %q", decodedFormat, shot.MimeType)
	}
	bounds := img.Bounds()
	if bounds.Dx() != config.Width || bounds.Dy() != config.Height {
		t.Fatalf("screenshot dimensions changed while decoding: header %dx%d, decoded %dx%d",
			config.Width, config.Height, bounds.Dx(), bounds.Dy())
	}
	t.Logf("screenshot decoded in memory: %s %dx%d, %d raw bytes", shot.MimeType, bounds.Dx(), bounds.Dy(), len(raw))
}

func liveClip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
