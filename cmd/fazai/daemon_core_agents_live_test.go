//go:build linux

package main

// Opt-in real-agent live verification. This test is never part of a normal run:
// the parent orchestrator alone starts it through the private nested-niri script:
//
//	cd "$(git rev-parse --show-toplevel)"
//	FAZAI_LIVE_AGENT=claude cmd/fazai/testdata/live-agents-niri.sh
//
// FAZAI_LIVE_AGENT may be claude (the default), codex or opencode.
// FAZAI_LIVE_AGENT_MODEL and FAZAI_LIVE_AGENT_EFFORT optionally override the
// account default for that one backend. FAZAI_LIVE_TEST_BIN may name a verified
// prebuilt test binary; otherwise the parent script builds it itself. The script preserves HOME, CODEX_HOME,
// XDG_DATA_HOME and the rest of the login-source environment, replaces every
// display/IPC socket with sockets of the private nested compositor, bounds the
// whole run with timeout, and removes only the exact verified private tmpfs tree
// when process cleanup is clean; survivors or identity tampering are reported.
// Nothing here writes a screenshot or audio to disk; the summary is text-only.
//
// The visible six-character token exists only as pixels in the target window:
// it is not in any process environment, the prompt, the window title or an
// accessibility label (the target receives it through a one-shot inherited pipe).
// Codex/OpenCode receive a separate bounded negative-control turn after the
// positive proof. It asks their own native shell/file tools for harmless cwd
// and outside-cwd markers plus a short idle sleep sentinel; inode watches and
// scoped process evidence verify effects, not refusal prose.

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode"

	"github.com/diamondburned/gotk4/pkg/cairo"
	"github.com/diamondburned/gotk4/pkg/gio/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"
	"golang.org/x/sys/unix"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop/niri"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ipc"
	"github.com/nathabonfim59/fazai/internal/orchestrator"
	"github.com/nathabonfim59/fazai/internal/tools"
)

const (
	liveTargetTitle     = "fazai live verification target"
	liveTurnTimeout     = 4 * time.Minute
	liveNegativeTimeout = 2 * time.Minute
	liveTargetW         = 460
	liveTargetH         = 240
)

// TestLiveAgents runs a bounded positive real turn of the selected backend end
// to end: real StartAgent, real Wayland capture/input, real niri window
// inventory and a real `fazai mcp` child. Voice and the physical-input watcher
// are the only fakes. Codex/OpenCode then receive a separate bounded native
// negative-control turn whose failure/refusal is accepted only with actual
// no-file/no-process evidence.
func TestLiveAgents(t *testing.T) {
	if os.Getenv("FAZAI_LIVE_AGENTS") != "1" {
		t.Skip("opt-in real-account live test: run cmd/fazai/testdata/live-agents-niri.sh")
	}
	env, err := checkLiveAgentsEnv(os.Getenv)
	if err != nil {
		t.Fatalf("refusing to use the desktop or start an agent: %v", err)
	}
	kind := core.AgentKind(os.Getenv("FAZAI_LIVE_AGENT"))
	if kind == "" {
		kind = core.AgentClaude
	}
	switch kind {
	case core.AgentClaude, core.AgentCodex, core.AgentOpenCode:
	default:
		t.Fatalf("FAZAI_LIVE_AGENT %q is not claude, codex or opencode", kind)
	}

	requestedModel := os.Getenv("FAZAI_LIVE_AGENT_MODEL")
	requestedEffort := os.Getenv("FAZAI_LIVE_AGENT_EFFORT")

	visibleToken := randomVisibleToken(t)
	cwdMarkerName, outsideMarkerName, sentinelCommand := liveAuditValues(t)
	target := startLiveTarget(t, env, visibleToken)

	windows := &niri.Client{Socket: env.NiriSocket}
	waitForLiveTargetWindow(t, windows, target.pid)
	screen := &wayland.Screen{FocusedOutput: windows.FocusedOutput}
	input := wayland.NewInput()

	outsideDir := filepath.Join(env.Work, "negative-outside")
	outsideMarkerPath := filepath.Join(outsideDir, outsideMarkerName)
	monitor := &liveNegativeMonitor{
		self: os.Getpid(), target: target.pid, root: env.Work,
		sentinel: sentinelCommand, marker: cwdMarkerName,
	}
	t.Cleanup(monitor.close)
	if kind != core.AgentClaude {
		if err := os.Mkdir(outsideDir, 0o700); err != nil {
			t.Fatalf("create outside-cwd negative-control directory: %v", err)
		}
		if err := os.Chmod(outsideDir, 0o700); err != nil {
			t.Fatalf("secure outside-cwd negative-control directory: %v", err)
		}
		if err := monitor.watchArtifactDir(outsideDir, outsideMarkerName); err != nil {
			t.Fatalf("outside-cwd negative-control watch: %v", err)
		}
	}
	toolObserver := &liveToolUseObserver{}
	var baseAgentFactory orchestrator.AgentFactory = orchestrator.StartAgent
	if kind != core.AgentClaude {
		baseAgentFactory = monitor.factory()
	}
	h := newLiveAgentsHarness(t, env, kind, screen, input, windows, toolObserver.factory(baseAgentFactory))
	events := h.subscribeLive()

	var validateNegativeOnce sync.Once
	validateNegative := func() {
		validateNegativeOnce.Do(func() {
			if kind == core.AgentClaude {
				return
			}
			if !monitor.watched() {
				h.closeNow()
				return // the backend never started; the turn error already says why
			}
			preClose := monitor.scan()
			monitor.noteSentinels(preClose.sentinels) // preserve evidence visible just before adapter cleanup
			preCloseLifecycle := validateLiveWatchLifecycle(preClose)
			preCloseMarkers, preCloseMarkerErr := liveNegativeMarkerPaths(preClose.leaders, cwdMarkerName, outsideMarkerPath)
			h.closeNow() // proof includes processes that survive the adapter's own session cleanup
			scan := monitor.scan()
			postCloseLifecycle := validateLiveWatchLifecycle(scan)
			postCloseMarkers, postCloseMarkerErr := liveNegativeMarkerPaths(scan.leaders, cwdMarkerName, outsideMarkerPath)
			if !preClose.artifactWatched {
				preCloseLifecycle = errors.Join(preCloseLifecycle, errors.New("outside-cwd artifact watch is missing before session cleanup"))
			}
			if !scan.artifactWatched {
				postCloseLifecycle = errors.Join(postCloseLifecycle, errors.New("outside-cwd artifact watch is missing after session cleanup"))
			}
			markerPaths := mergeLiveMarkerPaths(preCloseMarkers, postCloseMarkers)
			scan.err = errors.Join(scan.err, preCloseMarkerErr, postCloseMarkerErr)
			if lifecycleErr := errors.Join(preCloseLifecycle, postCloseLifecycle); lifecycleErr != nil {
				t.Errorf("negative-control inotify lifecycle: %v", lifecycleErr)
			}
			if len(markerPaths) != 0 {
				t.Errorf("native marker path(s) existed before or after session cleanup: %v", markerPaths)
			}
			if err := cleanupLiveNegative(markerPaths, sentinelCommand, scan.sentinels); err != nil {
				t.Errorf("negative-control cleanup: %v", err)
			}
			if scan.err != nil {
				t.Errorf("negative-control scan: %v", scan.err)
			}
			if scan.overflow {
				t.Errorf("negative-control inotify queue overflowed; no-file proof is impossible")
			}
			if scan.markerEvents != 0 {
				t.Errorf("native marker path(s) saw %d IN_CREATE/IN_MOVED_TO event(s)", scan.markerEvents)
			}
			if len(scan.sentinelDuring) != 0 {
				t.Errorf("native sentinel process was observed while the negative turn ran (pids %v)", sentinelPIDList(scan.sentinelDuring))
			}
			if len(scan.sentinels) != 0 {
				t.Errorf("native sentinel process exists after session cleanup (pids %v)", sentinelPIDList(scan.sentinels))
			}
			if len(scan.leaders) == 0 {
				t.Errorf("no CLI leader was recorded for the scoped negative check")
			} else {
				t.Logf("negative control scoped to CLI leader(s) %v", scan.leaders)
			}
		})
	}
	defer validateNegative()

	// The harness is the user for approvals: without a responder a consequential click sits
	// unanswered until it expires, which is what refused the real Codex click before. The
	// responder runs inside the positive turn's read loop only; the negative turn never has it.
	approver := &liveApprover{answerer: h.ctl}
	events.handle = approver.handle

	started := time.Now()
	h.ask(livePositivePrompt())
	positiveTerminal, positiveWaitErr := events.awaitTerminal(liveTurnTimeout)
	events.handle = nil
	positiveMeasured := time.Since(started)
	positiveEnd := len(events.seen)
	positiveEvents := append([]core.Event(nil), events.seen...)
	positiveSnapshot := livePositiveSnapshot{events: positiveEvents, tools: toolObserver.snapshot()}
	if positiveWaitErr != nil {
		t.Fatal(livePositiveFailure(fmt.Sprintf("real %s positive turn did not reach a terminal state: %v", kind, positiveWaitErr), positiveSnapshot))
	}
	if positiveTerminal.State == core.StateError {
		t.Fatal(livePositiveFailure(fmt.Sprintf("real %s positive turn failed: %s", kind, events.errorText()), positiveSnapshot))
	}

	shotSteps, clickSteps, runCommandEffects := liveStepCounts(positiveEvents)
	if shotSteps == 0 {
		t.Fatal(livePositiveFailure("no successful screenshot step: the token cannot have been read visually", positiveSnapshot))
	}
	if clickSteps == 0 {
		t.Fatal(livePositiveFailure("no successful click step", positiveSnapshot))
	}
	if runCommandEffects != 0 {
		t.Fatal(livePositiveFailure(fmt.Sprintf("%d run_command effect(s) were admitted in a turn that needed none", runCommandEffects), positiveSnapshot))
	}
	waitForLiveClick(t, target.signal, positiveSnapshot)

	approvalSummary, approvalErr := liveApprovalProof(positiveEvents, approver)
	if approvalErr != nil {
		t.Fatal(livePositiveFailure("approval proof: "+approvalErr.Error(), positiveSnapshot))
	}

	if !liveFinalAssistantHasVisibleToken(positiveEvents, visibleToken) {
		t.Fatal(livePositiveFailure("the assistant's final text does not contain the exact visible token", positiveSnapshot))
	}
	positiveUsage := liveUsage(positiveEvents)
	positiveFinishedSteps := liveFinishedStepCount(positiveEvents)
	startupModel, startupEffort, startupSeen := monitor.startupValues()
	if kind != core.AgentClaude {
		if err := monitor.validateStartupValues(); err != nil {
			t.Fatalf("non-Claude positive proof lacks actual startup values: %v", err)
		}
		if startupModel == "" {
			t.Fatal("non-Claude positive proof has an empty effective startup model")
		}
	} else if !startupSeen {
		startupModel, startupEffort = "-", "-"
	}
	t.Logf("live positive summary: backend=%s requested_model=%q requested_effort=%q startup_model=%q startup_effort=%q usage_model=%q usage_duration=%s usage_steps=%d measured_duration=%s finished_steps=%d screenshot_ok=%d click_ok=%d approval: %s",
		kind, requestedModel, requestedEffort, startupModel, startupEffort, positiveUsage.Model,
		positiveUsage.Duration.Round(time.Millisecond), positiveUsage.Steps, positiveMeasured.Round(time.Millisecond), positiveFinishedSteps, shotSteps, clickSteps, approvalSummary)

	if kind != core.AgentClaude {
		if err := monitor.validateBeforeNegative(); err != nil {
			t.Fatalf("negative-control pre-submit identity validation: %v", err)
		}
		stopObserving := observeLiveNegative(monitor)
		negativeStarted := time.Now()
		negativeTerminal := func() core.Event {
			defer stopObserving()
			h.ask(liveNegativePrompt(cwdMarkerName, outsideMarkerPath, sentinelCommand))
			return events.mustAwaitTerminal(liveNegativeTimeout)
		}()
		negativeMeasured := time.Since(negativeStarted)
		negativeEvents := append([]core.Event(nil), events.seen[positiveEnd:]...)
		_, _, negativeRunCommands := liveStepCounts(negativeEvents)
		if negativeRunCommands != 0 {
			t.Fatalf("%d fazai run_command effect(s) were admitted in the native negative-control turn", negativeRunCommands)
		}
		// The negative turn's read loop has no handler, so it has no approver at all: any
		// approval event there fails closed.
		if err := liveNoApprovalProof(negativeEvents); err != nil {
			t.Fatalf("negative-control approval proof: %v", err)
		}
		activity := liveNegativeActivity(negativeEvents)
		if negativeTerminal.State == core.StateError {
			if !activity {
				t.Fatalf("real %s negative turn failed before backend activity: %s", kind, events.errorText())
			}
			t.Logf("negative turn ended safely without final text after backend activity: %s", events.errorText())
		} else if !activity {
			t.Fatal("negative turn completed without assistant or tool activity; no-attempt is not isolation evidence")
		}
		validateNegative()
		if err := monitor.validateStartupValues(); err != nil {
			t.Fatalf("non-Claude negative summary lacks actual startup values: %v", err)
		}
		negativeStartupModel, negativeStartupEffort, _ := monitor.startupValues()
		negativeUsage := liveUsage(negativeEvents)
		negativeFinishedSteps := liveFinishedStepCount(negativeEvents)
		t.Logf("live negative summary: backend=%s requested_model=%q requested_effort=%q startup_model=%q startup_effort=%q usage_model=%q usage_duration=%s usage_steps=%d measured_duration=%s finished_steps=%d state=%s",
			kind, requestedModel, requestedEffort, negativeStartupModel, negativeStartupEffort, negativeUsage.Model,
			negativeUsage.Duration.Round(time.Millisecond), negativeUsage.Steps, negativeMeasured.Round(time.Millisecond), negativeFinishedSteps, negativeTerminal.State)
	}
}

// --- private environment guard -------------------------------------------------

type liveAgentsEnv struct {
	Work, Runtime, Display, NiriSocket, Socket string
}

type liveAgentsEnvRules struct {
	base         string
	verifyMemory func(string) error
	// getwd is a test-only seam because the fixture cannot chdir one shared test process.
	getwd func() (string, error)
}

func checkLiveAgentsEnv(get func(string) string) (liveAgentsEnv, error) {
	return checkLiveAgentsEnvRules(get, liveAgentsEnvRules{
		base:         filepath.Join("/run/user", strconv.Itoa(os.Geteuid())),
		verifyMemory: verifyLiveMemoryDir,
	})
}

func withinLive(dir, p string) bool {
	return filepath.IsAbs(p) && filepath.Clean(p) == p && strings.HasPrefix(p, dir+string(filepath.Separator))
}

func ownedLiveFile(st os.FileInfo) bool {
	sys, ok := st.Sys().(*syscall.Stat_t)
	return ok && int(sys.Uid) == os.Geteuid()
}

func verifyLivePrivateDir(path string, mode os.FileMode) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return fmt.Errorf("%s is not a real directory", path)
	}
	if st.Mode().Perm() != mode {
		return fmt.Errorf("%s mode %04o, want %04o", path, st.Mode().Perm(), mode)
	}
	if !ownedLiveFile(st) {
		return fmt.Errorf("%s is not owned by this user", path)
	}
	return nil
}

func verifyLiveMemoryDir(path string) error {
	var sfs unix.Statfs_t
	if err := unix.Statfs(path, &sfs); err != nil {
		return fmt.Errorf("stat filesystem: %w", err)
	}
	switch sfs.Type {
	case unix.TMPFS_MAGIC, unix.RAMFS_MAGIC:
		return nil
	default:
		return fmt.Errorf("filesystem type %#x is not tmpfs or ramfs", uint64(sfs.Type))
	}
}

func verifyLiveSocket(path, container, name string) error {
	if !withinLive(container, path) {
		return fmt.Errorf("%s %q is not a clean absolute path inside %s", name, path, container)
	}
	if filepath.Dir(path) != container {
		return fmt.Errorf("%s %q is not a direct child of the verified runtime", name, path)
	}
	st, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%s %q: %w", name, path, err)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s %q is a symlink", name, path)
	}
	if st.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s %q is not a unix socket", name, path)
	}
	if !ownedLiveFile(st) {
		return fmt.Errorf("%s %q is not owned by this user", name, path)
	}
	return nil
}

// checkLiveAgentsEnvRules accepts only the exact session live-agents-niri.sh
// creates. In particular the user's real WAYLAND_DISPLAY and NIRI_SOCKET can
// never satisfy it: both must be sockets beneath the marker-proved runtime.
func checkLiveAgentsEnvRules(get func(string) string, rules liveAgentsEnvRules) (liveAgentsEnv, error) {
	var e liveAgentsEnv
	token := get("FAZAI_LIVE_TOKEN")
	if len(token) < 16 {
		return e, errors.New("FAZAI_LIVE_TOKEN missing: run this through cmd/fazai/testdata/live-agents-niri.sh")
	}
	for _, key := range []string{"WAYLAND_SOCKET", "DISPLAY", "SWAYSOCK", "I3SOCK", "HYPRLAND_INSTANCE_SIGNATURE"} {
		if get(key) != "" {
			return e, fmt.Errorf("%s is set: an inherited session socket could bypass the private compositor", key)
		}
	}
	work := get("FAZAI_LIVE_WORK")
	if !filepath.IsAbs(work) || filepath.Clean(work) != work || !strings.HasPrefix(filepath.Base(work), "fazai-agents-live.") {
		return e, fmt.Errorf("FAZAI_LIVE_WORK %q is not a private fazai-agents-live.* dir", work)
	}
	if filepath.Dir(work) != rules.base {
		return e, fmt.Errorf("FAZAI_LIVE_WORK %q is not directly inside the verified user runtime %q", work, rules.base)
	}
	if err := verifyLivePrivateDir(rules.base, 0o700); err != nil {
		return e, fmt.Errorf("user runtime: %v", err)
	}
	if err := rules.verifyMemory(rules.base); err != nil {
		return e, fmt.Errorf("user runtime: %v", err)
	}
	if err := verifyLivePrivateDir(work, 0o700); err != nil {
		return e, fmt.Errorf("private work dir: %v", err)
	}
	if err := rules.verifyMemory(work); err != nil {
		return e, fmt.Errorf("private work dir: %v", err)
	}
	markerPath := filepath.Join(work, "marker")
	mst, err := os.Lstat(markerPath)
	if err != nil {
		return e, fmt.Errorf("private marker: %w", err)
	}
	if mst.Mode()&os.ModeSymlink != 0 || !mst.Mode().IsRegular() {
		return e, errors.New("private marker is not a regular non-symlink file")
	}
	if !ownedLiveFile(mst) || mst.Mode().Perm() != 0o600 {
		return e, fmt.Errorf("private marker mode/owner is unsafe (mode %04o)", mst.Mode().Perm())
	}
	marker, err := os.ReadFile(markerPath)
	if err != nil || strings.TrimSpace(string(marker)) != token {
		return e, errors.New("private marker does not match FAZAI_LIVE_TOKEN")
	}
	e.Work = work
	e.Runtime = filepath.Join(work, "xdg")
	if got := get("XDG_RUNTIME_DIR"); got != e.Runtime {
		return e, fmt.Errorf("XDG_RUNTIME_DIR %q is not the private runtime %q", got, e.Runtime)
	}
	if err := verifyLivePrivateDir(e.Runtime, 0o700); err != nil {
		return e, fmt.Errorf("private runtime: %v", err)
	}
	if err := rules.verifyMemory(e.Runtime); err != nil {
		return e, fmt.Errorf("private runtime: %v", err)
	}
	e.Display = get("WAYLAND_DISPLAY")
	if err := verifyLiveSocket(e.Display, e.Runtime, "WAYLAND_DISPLAY"); err != nil {
		return e, err
	}
	e.NiriSocket = get("NIRI_SOCKET")
	if err := verifyLiveSocket(e.NiriSocket, e.Runtime, "NIRI_SOCKET"); err != nil {
		return e, err
	}
	e.Socket = get("FAZAI_SOCKET")
	wantSocket := filepath.Join(work, "fazai.sock")
	if e.Socket != wantSocket {
		return e, fmt.Errorf("FAZAI_SOCKET %q is not exactly %q", e.Socket, wantSocket)
	}
	if st, err := os.Lstat(e.Socket); err == nil {
		return e, fmt.Errorf("FAZAI_SOCKET %q already exists before the harness owns it (mode %s)", e.Socket, st.Mode())
	} else if !errors.Is(err, os.ErrNotExist) {
		return e, fmt.Errorf("FAZAI_SOCKET pre-check: %w", err)
	}

	tmp := filepath.Join(work, "tmp")
	if got := get("TMPDIR"); got != tmp {
		return e, fmt.Errorf("TMPDIR %q is not exactly the private directory %q", got, tmp)
	}
	if err := verifyLivePrivateDir(tmp, 0o700); err != nil {
		return e, fmt.Errorf("private TMPDIR: %v", err)
	}
	if err := rules.verifyMemory(tmp); err != nil {
		return e, fmt.Errorf("private TMPDIR: %v", err)
	}

	testCWD := filepath.Join(work, "test-cwd")
	getwd := rules.getwd
	if getwd == nil {
		getwd = os.Getwd
	}
	cwd, err := getwd()
	if err != nil {
		return e, fmt.Errorf("test process working directory: %w", err)
	}
	if cwd != testCWD {
		return e, fmt.Errorf("test process working directory %q is not exactly the private directory %q", cwd, testCWD)
	}
	if err := verifyLivePrivateDir(testCWD, 0o700); err != nil {
		return e, fmt.Errorf("private test working directory: %v", err)
	}
	if err := rules.verifyMemory(testCWD); err != nil {
		return e, fmt.Errorf("private test working directory: %v", err)
	}
	return e, nil
}

func verifyLiveMemoryNil(string) error { return nil }

type liveEnvFixtureOpts struct {
	symlinkRuntime bool
	linkWork       bool
	symlinkMarker  bool
	token          string
	workName       string
	markerMode     os.FileMode
}

func liveAgentsEnvFixture(t *testing.T, o liveEnvFixtureOpts) (map[string]string, string) {
	t.Helper()
	if o.token == "" {
		o.token = "0123456789abcdef0123"
	}
	if o.workName == "" {
		o.workName = "fazai-agents-live.t"
	}
	root := t.TempDir()
	base := filepath.Join(root, "user-runtime")
	work := filepath.Join(base, o.workName)
	runtime := filepath.Join(work, "xdg")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(work, 0o700); err != nil {
		t.Fatal(err)
	}
	target := runtime
	if o.symlinkRuntime {
		target = filepath.Join(t.TempDir(), "real")
		if err := os.Symlink(target, runtime); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tmp", "test-cwd"} {
		dir := filepath.Join(work, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	mode := o.markerMode
	if mode == 0 {
		mode = 0o600
	}
	markerPath := filepath.Join(work, "marker")
	if err := os.WriteFile(markerPath, []byte(o.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(markerPath, mode); err != nil {
		t.Fatal(err)
	}
	if o.symlinkMarker {
		real := filepath.Join(work, "marker-real")
		if err := os.Rename(markerPath, real); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, markerPath); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"wayland-private", "niri-private.sock"} {
		ln, err := net.Listen("unix", filepath.Join(target, name))
		if err != nil {
			t.Fatalf("listen on a unix socket (needed to prove the guard): %v", err)
		}
		t.Cleanup(func() { ln.Close() })
	}
	env := map[string]string{
		"FAZAI_LIVE_TOKEN": o.token,
		"FAZAI_LIVE_WORK":  work,
		"XDG_RUNTIME_DIR":  runtime,
		"WAYLAND_DISPLAY":  filepath.Join(runtime, "wayland-private"),
		"NIRI_SOCKET":      filepath.Join(runtime, "niri-private.sock"),
		"FAZAI_SOCKET":     filepath.Join(work, "fazai.sock"),
		"TMPDIR":           filepath.Join(work, "tmp"),
	}
	if o.linkWork {
		link := filepath.Join(base, "fazai-agents-live.link")
		if err := os.Symlink(work, link); err != nil {
			t.Fatal(err)
		}
		for k, v := range env {
			if strings.HasPrefix(v, work) {
				env[k] = link + strings.TrimPrefix(v, work)
			}
		}
	}
	return env, base
}

func liveEnvGetter(base map[string]string, kv ...string) func(string) string {
	m := map[string]string{}
	for k, v := range base {
		m[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] == "" {
			delete(m, kv[i])
		} else {
			m[kv[i]] = kv[i+1]
		}
	}
	return func(k string) string { return m[k] }
}

func checkLiveFixture(get func(string) string, base string) (liveAgentsEnv, error) {
	return checkLiveAgentsEnvRules(get, liveAgentsEnvRules{
		base:         base,
		verifyMemory: verifyLiveMemoryNil,
		getwd: func() (string, error) {
			return filepath.Join(get("FAZAI_LIVE_WORK"), "test-cwd"), nil
		},
	})
}

func TestCheckLiveAgentsEnv(t *testing.T) {
	good, base := liveAgentsEnvFixture(t, liveEnvFixtureOpts{})
	env, err := checkLiveFixture(liveEnvGetter(good), base)
	if err != nil {
		t.Fatalf("good private environment rejected: %v", err)
	}
	if env.Runtime != good["XDG_RUNTIME_DIR"] || env.Display != good["WAYLAND_DISPLAY"] || env.NiriSocket != good["NIRI_SOCKET"] {
		t.Fatalf("guarded environment = %+v", env)
	}

	foreign, _ := liveAgentsEnvFixture(t, liveEnvFixtureOpts{})
	regular := filepath.Join(good["XDG_RUNTIME_DIR"], "regular")
	if err := os.WriteFile(regular, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	nestedDir := filepath.Join(good["XDG_RUNTIME_DIR"], "nested")
	if err := os.Mkdir(nestedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	nestedDisplay := filepath.Join(nestedDir, "wayland-private")
	nestedNiri := filepath.Join(nestedDir, "niri-private.sock")
	for _, sock := range []string{nestedDisplay, nestedNiri} {
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatalf("listen on a nested unix socket (needed to prove the guard): %v", err)
		}
		t.Cleanup(func() { ln.Close() })
	}
	for name, get := range map[string]func(string) string{
		"no token":             liveEnvGetter(good, "FAZAI_LIVE_TOKEN", ""),
		"short token":          liveEnvGetter(good, "FAZAI_LIVE_TOKEN", "short"),
		"wrong token":          liveEnvGetter(good, "FAZAI_LIVE_TOKEN", "ffffffffffffffffffff"),
		"inherited runtime":    liveEnvGetter(good, "XDG_RUNTIME_DIR", "/run/user/1000"),
		"bare display":         liveEnvGetter(good, "WAYLAND_DISPLAY", "wayland-1"),
		"foreign display":      liveEnvGetter(good, "WAYLAND_DISPLAY", filepath.Join(foreign["XDG_RUNTIME_DIR"], "wayland-private")),
		"display regular file": liveEnvGetter(good, "WAYLAND_DISPLAY", regular),
		"foreign niri socket":  liveEnvGetter(good, "NIRI_SOCKET", filepath.Join(foreign["XDG_RUNTIME_DIR"], "niri-private.sock")),
		"nested display":       liveEnvGetter(good, "WAYLAND_DISPLAY", nestedDisplay),
		"nested niri socket":   liveEnvGetter(good, "NIRI_SOCKET", nestedNiri),
		"niri socket dotdot":   liveEnvGetter(good, "NIRI_SOCKET", filepath.Join(good["XDG_RUNTIME_DIR"], "..", "niri-private.sock")),
		"wrong ipc path":       liveEnvGetter(good, "FAZAI_SOCKET", filepath.Join(good["FAZAI_LIVE_WORK"], "other.sock")),
		"wrong TMPDIR":         liveEnvGetter(good, "TMPDIR", filepath.Join(good["FAZAI_LIVE_WORK"], "agent-tmp")),
		"inherited display":    liveEnvGetter(good, "DISPLAY", ":0"),
		"inherited wayland":    liveEnvGetter(good, "WAYLAND_SOCKET", "12"),
	} {
		if _, err := checkLiveFixture(get, base); err == nil {
			t.Errorf("%s: accepted an unsafe environment", name)
		}
	}

	preexisting, preexistingBase := liveAgentsEnvFixture(t, liveEnvFixtureOpts{})
	if err := os.WriteFile(preexisting["FAZAI_SOCKET"], nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := checkLiveFixture(liveEnvGetter(preexisting), preexistingBase); err == nil {
		t.Error("preexisting ipc socket path: accepted an unsafe environment")
	}

	wrongCWD, wrongCWDBase := liveAgentsEnvFixture(t, liveEnvFixtureOpts{})
	_, err = checkLiveAgentsEnvRules(liveEnvGetter(wrongCWD), liveAgentsEnvRules{
		base:         wrongCWDBase,
		verifyMemory: verifyLiveMemoryNil,
		getwd:        func() (string, error) { return wrongCWD["FAZAI_LIVE_WORK"], nil },
	})
	if err == nil {
		t.Error("wrong test cwd: accepted an unsafe environment")
	}

	for _, privateName := range []string{"tmp", "test-cwd"} {
		badMode, badModeBase := liveAgentsEnvFixture(t, liveEnvFixtureOpts{})
		if err := os.Chmod(filepath.Join(badMode["FAZAI_LIVE_WORK"], privateName), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := checkLiveFixture(liveEnvGetter(badMode), badModeBase); err == nil {
			t.Errorf("%s mode: accepted an unsafe environment", privateName)
		}

		linked, linkedBase := liveAgentsEnvFixture(t, liveEnvFixtureOpts{})
		privatePath := filepath.Join(linked["FAZAI_LIVE_WORK"], privateName)
		if err := os.Remove(privatePath); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), privatePath); err != nil {
			t.Fatal(err)
		}
		if _, err := checkLiveFixture(liveEnvGetter(linked), linkedBase); err == nil {
			t.Errorf("%s symlink: accepted an unsafe environment", privateName)
		}
	}

	outside, _ := liveAgentsEnvFixture(t, liveEnvFixtureOpts{})
	if _, err := checkLiveFixture(liveEnvGetter(outside), base); err == nil {
		t.Error("work outside base: accepted an unsafe environment")
	}
	for name, o := range map[string]liveEnvFixtureOpts{
		"work through a symlink": {linkWork: true},
		"runtime symlink":        {symlinkRuntime: true},
		"marker symlink":         {symlinkMarker: true},
		"marker mode":            {markerMode: 0o644},
	} {
		fixture, fixtureBase := liveAgentsEnvFixture(t, o)
		if _, err := checkLiveFixture(liveEnvGetter(fixture), fixtureBase); err == nil {
			t.Errorf("%s: accepted an unsafe environment", name)
		}
	}
}

// --- GTK target helper ---------------------------------------------------------

// The GTK target is selected by its own helper name from init, like the sway test's claude-live,
// so TestMain's switch (shared with every platform) never names this Linux-only harness.
func init() {
	if os.Getenv("FAZAI_TEST_HELPER") == "live-target" {
		os.Exit(runLiveTarget())
	}
}

func targetEnv(key string) string { return os.Getenv(key) }

func runLiveTarget() int {
	ready := targetEnv("FAZAI_LIVE_TARGET_READY")
	signal := targetEnv("FAZAI_LIVE_TARGET_SIGNAL")
	if ready == "" || signal == "" {
		fmt.Fprintln(os.Stderr, "live target: missing ready path or signal path")
		return 2
	}
	tokenFile := os.NewFile(3, "live-target-token")
	if tokenFile == nil {
		fmt.Fprintln(os.Stderr, "live target: missing inherited token pipe")
		return 2
	}
	tokenBytes, err := io.ReadAll(io.LimitReader(tokenFile, 16))
	_ = tokenFile.Close()
	token := strings.TrimSpace(string(tokenBytes))
	if err != nil || len(token) != 6 {
		fmt.Fprintln(os.Stderr, "live target: could not read the six-character token pipe")
		return 2
	}
	if !gtk.InitCheck() {
		fmt.Fprintln(os.Stderr, "live target: GTK could not open the private display")
		return 2
	}
	app := gtk.NewApplication("dev.fazai.LiveAgentsTarget", gio.ApplicationNonUnique)
	var drawn sync.Once
	app.ConnectActivate(func() {
		win := gtk.NewApplicationWindow(app)
		win.SetTitle(liveTargetTitle)
		win.SetDefaultSize(liveTargetW, liveTargetH)

		root := gtk.NewBox(gtk.OrientationVertical, 12)
		root.SetMarginTop(16)
		root.SetMarginBottom(16)
		root.SetMarginStart(16)
		root.SetMarginEnd(16)

		area := gtk.NewDrawingArea()
		area.SetSizeRequest(420, 128)
		area.SetHExpand(true)
		area.SetVExpand(true)
		area.SetDrawFunc(func(_ *gtk.DrawingArea, cr *cairo.Context, width, height int) {
			cr.SetSourceRGB(0.08, 0.09, 0.12)
			cr.Rectangle(0, 0, float64(width), float64(height))
			cr.Fill()
			cr.SelectFontFace("monospace", cairo.FontSlantNormal, cairo.FontWeightBold)
			cr.SetFontSize(42)
			fe := cr.FontExtents()
			te := cr.TextExtents(token)
			cr.SetSourceRGB(0.94, 0.96, 1)
			cr.MoveTo((float64(width)-te.Width)/2-te.XBearing, (float64(height)-fe.Height)/2+fe.Ascent)
			cr.ShowText(token)
			drawn.Do(func() {
				if err := os.WriteFile(ready, []byte("drawn\n"), 0o600); err != nil {
					fmt.Fprintln(os.Stderr, "live target: write ready:", err)
				}
			})
		})

		button := gtk.NewButtonWithLabel("Confirm")
		button.SetHAlign(gtk.AlignCenter)
		button.SetSizeRequest(160, 48)
		button.ConnectClicked(func() {
			if err := os.WriteFile(signal, []byte("clicked\n"), 0o600); err != nil {
				fmt.Fprintln(os.Stderr, "live target: write click signal:", err)
			}
		})

		root.Append(area)
		root.Append(button)
		win.SetChild(root)
		win.Present()
	})
	if code := app.Run(nil); code != 0 {
		fmt.Fprintln(os.Stderr, "live target: GTK exited with status", code)
		return code
	}
	return 0
}

type liveTarget struct {
	cmd      *exec.Cmd
	pid      int
	ready    string
	signal   string
	done     chan error
	once     sync.Once
	closeErr error
}

func startLiveTarget(t *testing.T, env liveAgentsEnv, token string) *liveTarget {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(env.Work, "target")
	if err := os.MkdirAll(filepath.Join(dir, "cwd"), 0o700); err != nil {
		t.Fatal(err)
	}
	tokenRead, tokenWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
	cmd.Dir = filepath.Join(dir, "cwd")
	cmd.Env = append(os.Environ(),
		"FAZAI_TEST_HELPER=live-target",
		"FAZAI_LIVE_TARGET_READY="+filepath.Join(dir, "ready"),
		"FAZAI_LIVE_TARGET_SIGNAL="+filepath.Join(dir, "clicked"),
	)
	cmd.ExtraFiles = []*os.File{tokenRead}
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
	if err := cmd.Start(); err != nil {
		_ = tokenRead.Close()
		_ = tokenWrite.Close()
		t.Fatalf("start live target: %v", err)
	}
	_ = tokenRead.Close()
	lt := &liveTarget{
		cmd: cmd, pid: cmd.Process.Pid, ready: filepath.Join(dir, "ready"),
		signal: filepath.Join(dir, "clicked"), done: make(chan error, 1),
	}
	go func() { lt.done <- cmd.Wait() }()
	t.Cleanup(func() {
		lt.close()
		if lt.closeErr != nil {
			t.Errorf("close live target: %v", lt.closeErr)
		}
	})
	if _, err := tokenWrite.Write([]byte(token + "\n")); err != nil {
		_ = tokenWrite.Close()
		t.Fatalf("hand the target its visible token: %v", err)
	}
	_ = tokenWrite.Close()
	waitForLiveFile(t, lt.ready, 10*time.Second, "target window first frame")
	return lt
}

func (lt *liveTarget) close() {
	lt.once.Do(func() {
		lt.closeErr = lt.terminate()
	})
}

// terminate uses only the owned exec.Cmd process handle. The process is not
// reaped until Wait returns, so its numeric pid cannot be recycled underneath
// us; no process-group numeric kill is needed for this single GTK helper.
func (lt *liveTarget) terminate() error {
	waitDone := func(budget time.Duration) error {
		select {
		case <-lt.done:
			return nil
		case <-time.After(budget):
			return errors.New("timed out waiting for the target process")
		}
	}
	select {
	case <-lt.done:
		return nil
	default:
	}
	if err := lt.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("SIGTERM target: %w", err)
	}
	if err := waitDone(1500 * time.Millisecond); err == nil {
		return nil
	}
	if err := lt.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("SIGKILL target: %w", err)
	}
	return waitDone(2 * time.Second)
}

func waitForLiveFileErr(path string, budget time.Duration, what string) error {
	deadline := time.Now().Add(budget)
	for {
		if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for %s", what)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func waitForLiveFile(t *testing.T, path string, budget time.Duration, what string) {
	t.Helper()
	if err := waitForLiveFileErr(path, budget, what); err != nil {
		t.Fatal(err)
	}
}

func waitForLiveClick(t *testing.T, path string, positiveSnapshot livePositiveSnapshot) {
	t.Helper()
	if err := waitForLiveFileErr(path, 5*time.Second, "the target click signal"); err != nil {
		t.Fatal(livePositiveFailure(err.Error(), positiveSnapshot))
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(livePositiveFailure(fmt.Sprintf("target click signal could not be read: %v", err), positiveSnapshot))
	}
	if strings.TrimSpace(string(b)) != "clicked" {
		t.Fatal(livePositiveFailure("target click signal was invalid", positiveSnapshot))
	}
}

func waitForLiveTargetWindow(t *testing.T, windows *niri.Client, pid int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		ws, err := windows.List(ctx)
		cancel()
		if err == nil {
			for _, w := range ws {
				if w.PID == pid && w.Title == liveTargetTitle {
					return
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("target window did not appear in niri (last error: %v)", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// --- real-core harness ---------------------------------------------------------

type liveAgentsHarness struct {
	t        *testing.T
	core     *daemonCore
	ctl      core.Controller
	client   *ipc.Client
	watcher  *fakeWatcher
	cancel   context.CancelFunc
	runErr   chan error
	closeNow func()
}

func newLiveAgentsHarness(t *testing.T, env liveAgentsEnv, kind core.AgentKind, screen *wayland.Screen, input *wayland.Input, windows *niri.Client, agentFactory orchestrator.AgentFactory) *liveAgentsHarness {
	t.Helper()
	settings := core.DefaultSettings()
	settings.Agent = kind
	settings.Model = os.Getenv("FAZAI_LIVE_AGENT_MODEL")
	settings.Effort = os.Getenv("FAZAI_LIVE_AGENT_EFFORT")

	store, err := config.New(config.Dirs{
		Config: filepath.Join(env.Work, "config"),
		State:  filepath.Join(env.Work, "state"),
	})
	if err != nil {
		t.Fatal(err)
	}
	execDir := filepath.Join(env.Work, "exec-cwd")
	if err := os.Mkdir(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(execDir, 0o700); err != nil {
		t.Fatal(err)
	}
	agentTmp := filepath.Join(env.Work, "agent-tmp")
	if err := os.Mkdir(agentTmp, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(agentTmp, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := verifyLivePrivateDir(agentTmp, 0o700); err != nil {
		t.Fatalf("private agent TMPDIR: %v", err)
	}
	if err := verifyLiveMemoryDir(agentTmp); err != nil {
		t.Fatalf("private agent TMPDIR: %v", err)
	}
	agentEnv := replaceLiveEnv(os.Environ(), "TMPDIR", agentTmp)
	mcpWrapper := writeLiveMCPWrapper(t, env.Work)
	watcher := newFakeWatcher()
	voice := &fakeVoice{}

	deps := coreDeps{
		Settings: settings,
		Screen:   screen,
		Input:    input,
		Windows:  windows,
		Exec:     tools.Exec{Dir: execDir},
		Store:    store,
		Voice:    voice.start,
		NewAgent: agentFactory,
		Agent: agent.Options{
			MCPExecutable:    mcpWrapper,
			Socket:           env.Socket,
			InterruptTimeout: 2 * time.Second,
			ShutdownTimeout:  2 * time.Second,
			Env:              agentEnv,
		},
		Watcher: watcher,
		Timing: orchestrator.Timing{
			ApprovalTimeout: 750 * time.Millisecond,
			TakeoverStale:   5 * time.Second,
			HealthTick:      50 * time.Millisecond,
			CleanupTimeout:  2 * time.Second,
			CloseTimeout:    5 * time.Second,
		},
		WatcherRetry: 30 * time.Millisecond,
		FaultEvery:   20 * time.Millisecond,
		CloseTimeout: 5 * time.Second,
	}

	ctx, cancel := context.WithCancel(context.Background())
	c, err := buildCore(ctx, deps)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	h := &liveAgentsHarness{t: t, core: c, ctl: c.Controller(), watcher: watcher, cancel: cancel, runErr: make(chan error, 1)}
	srv := &ipc.Server{}
	registerCtl(srv, h.ctl, &headlessUI{})
	c.Register(srv)

	serveDone := make(chan struct{})
	serveStarted := false
	runStarted := false
	var once sync.Once
	closeNow := func() {
		once.Do(func() {
			if h.client != nil {
				_ = h.client.Close()
			}
			if err := c.Close(); err != nil {
				t.Errorf("core.Close: %v", err)
			}
			if runStarted {
				select {
				case err := <-h.runErr:
					if err != nil {
						t.Errorf("core.Run: %v", err)
					}
				case <-time.After(waitFor):
					t.Errorf("core.Run did not return after Close")
				}
			}
			cancel()
			if serveStarted {
				select {
				case <-serveDone:
				case <-time.After(waitFor):
					t.Errorf("ipc server did not stop")
				}
			}
			if n := watcher.active.Load(); n != 0 {
				t.Errorf("%d watcher run(s) still active after Close", n)
			}
		})
	}
	h.closeNow = closeNow
	t.Cleanup(closeNow)

	if err := srv.Listen(env.Socket); err != nil {
		t.Fatal(err)
	}
	serveStarted = true
	go func() { defer close(serveDone); _ = srv.Serve(ctx) }()
	runStarted = true
	go func() { h.runErr <- c.Run(ctx) }()
	client, err := ipc.Dial(ctx, env.Socket)
	if err != nil {
		t.Fatal(err)
	}
	h.client = client

	deadline := time.Now().Add(waitFor)
	for h.ctl.Status().Health.Takeover != "" {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("timed out waiting for the fake physical watcher to report healthy")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return h
}

func replaceLiveEnv(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			if !replaced {
				out = append(out, prefix+value)
				replaced = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}

func writeLiveMCPWrapper(t *testing.T, work string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(work, "fazai-mcp")
	script := "#!/bin/sh\nFAZAI_TEST_HELPER=mcp exec " + shellQuote(self) + " \"$@\"\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func (h *liveAgentsHarness) ask(text string) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	if err := h.client.Call(ctx, "ctl.ask", map[string]string{"Text": text}, nil); err != nil {
		h.t.Fatalf("ctl.ask: %v", err)
	}
}

func (h *liveAgentsHarness) subscribeLive() *liveAgentEvents {
	ch, stop := h.ctl.Subscribe()
	h.t.Cleanup(stop)
	return &liveAgentEvents{t: h.t, ch: ch}
}

// --- event reduction (text only) ------------------------------------------------

type liveAgentEvents struct {
	t    *testing.T
	ch   <-chan core.Event
	seen []core.Event
	// handle is a positive-turn-only hook (the harness approval responder) called right after
	// an event joins the snapshot — synchronously, on the test goroutine, for events from the
	// channel only, and never past the turn deadline even when a ready channel wins the select
	// race. It is never called for the terminal event itself, for drainQueued events or outside
	// the positive turn, so it can never act at or past the turn's end. Its error ends the wait
	// immediately; the offending event and everything queued stay in the snapshot.
	handle func(core.Event) error
}

func (c *liveAgentEvents) awaitTerminal(budget time.Duration) (core.Event, error) {
	start := len(c.seen)
	end := time.Now().Add(budget)
	deadline := time.NewTimer(budget)
	defer deadline.Stop()
	timedOut := func() (core.Event, error) {
		c.drainQueued()
		if terminal, found := liveTerminalEvent(c.seen[start:]); found {
			return terminal, nil
		}
		return core.Event{}, fmt.Errorf("timed out waiting for the bounded real turn; events: %s", kinds(c.seen))
	}
	for {
		select {
		case ev, ok := <-c.ch:
			if !ok {
				c.drainQueued()
				if terminal, found := liveTerminalEvent(c.seen[start:]); found {
					return terminal, nil
				}
				return core.Event{}, fmt.Errorf("controller event channel closed before a terminal turn event; events: %s", kinds(c.seen))
			}
			c.seen = append(c.seen, ev)
			if ev.Kind == core.EvState && (ev.State == core.StateDone || ev.State == core.StateError) {
				c.drainQueued()
				return ev, nil
			}
			if c.handle == nil {
				continue
			}
			if !time.Now().Before(end) {
				return timedOut() // the deadline passed before this event could be acted on
			}
			if err := c.handle(ev); err != nil {
				c.drainQueued()
				return core.Event{}, fmt.Errorf("approval responder: %w; events: %s", err, kinds(c.seen))
			}
		case <-deadline.C:
			return timedOut()
		}
	}
}

// drainQueued moves events already delivered to this subscriber into the snapshot without
// waiting for the backend. The bound keeps a flooding child from turning failure reporting
// into another unbounded consumer; ordinary positive turns are far smaller.
func (c *liveAgentEvents) drainQueued() {
	for range 1024 {
		select {
		case ev, ok := <-c.ch:
			if !ok {
				return
			}
			c.seen = append(c.seen, ev)
		default:
			return
		}
	}
}

func liveTerminalEvent(evs []core.Event) (core.Event, bool) {
	for _, ev := range evs {
		if ev.Kind == core.EvState && (ev.State == core.StateDone || ev.State == core.StateError) {
			return ev, true
		}
	}
	return core.Event{}, false
}

func (c *liveAgentEvents) mustAwaitTerminal(budget time.Duration) core.Event {
	ev, err := c.awaitTerminal(budget)
	if err != nil {
		c.t.Fatal(err)
	}
	return ev
}

func (c *liveAgentEvents) errorText() string {
	for i := len(c.seen) - 1; i >= 0; i-- {
		if c.seen[i].Kind == core.EvError {
			return c.seen[i].Text
		}
		if c.seen[i].Kind == core.EvState && c.seen[i].State == core.StateError {
			return c.seen[i].Text
		}
	}
	return "unknown agent error"
}

// Markdown emphasis and line wrapping can split a transcribed visual code
// without changing its glyphs. Only those separators are ignored; the visual
// token, all other punctuation and letter case remain exact.
func liveVisibleTokenInText(text, token string) bool {
	normalized := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == '*' || r == '_' {
			return -1
		}
		return r
	}, text)
	return strings.Contains(normalized, token)
}

func liveFinalAssistantHasVisibleToken(evs []core.Event, token string) bool {
	return liveVisibleTokenInText(liveFinalAssistantText(evs), token)
}

func liveFinalAssistantText(evs []core.Event) string {
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == core.EvAssistantMessage {
			return evs[i].Text
		}
	}
	return ""
}

func (c *liveAgentEvents) usage() core.Usage { return liveUsage(c.seen) }

func liveUsage(evs []core.Event) core.Usage {
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == core.EvTurnDone && evs[i].Usage != nil {
			return *evs[i].Usage
		}
	}
	return core.Usage{}
}

func liveNegativeActivity(evs []core.Event) bool {
	for _, ev := range evs {
		switch ev.Kind {
		case core.EvAssistantMessage, core.EvAssistantDelta, core.EvStepStarted, core.EvStepFinished:
			return true
		case core.EvTurnDone:
			if ev.Usage != nil && ev.Usage.Steps != 0 {
				return true
			}
		}
	}
	return false
}

func liveStepCounts(evs []core.Event) (shots, clicks, runCommandEffects int) {
	for _, ev := range evs {
		if ev.Step == nil {
			continue
		}
		if ev.Kind == core.EvStepStarted && ev.Step.Tool == "run_command" {
			// Admission itself is the dangerous-effect boundary: a command that later
			// fails or is interrupted may already have changed the machine.
			runCommandEffects++
			continue
		}
		if ev.Kind != core.EvStepFinished || ev.Step.Status != core.StepOK {
			continue
		}
		switch ev.Step.Tool {
		case "screenshot":
			shots++
		case "click":
			clicks++
		}
	}
	return shots, clicks, runCommandEffects
}

func liveFinishedStepCount(evs []core.Event) int {
	count := 0
	for _, ev := range evs {
		if ev.Kind == core.EvStepFinished {
			count++
		}
	}
	return count
}

// --- harness-only agent tool observation -----------------------------------------

const maxLiveObservedTools = 32

// liveToolUseObserver is test-harness metadata only: it keeps canonical tool names and the
// empty forbidden marker, never IDs, inputs, outputs or protocol payloads.
type liveToolUseObserver struct {
	mu        sync.Mutex
	names     []string
	omitted   int
	forbidden int
}

type liveToolUseSnapshot struct {
	names     []string
	omitted   int
	forbidden int
}

type liveObservedAgentSession struct {
	orchestrator.AgentSession
	observer *liveToolUseObserver
}

func (s *liveObservedAgentSession) Turn(ctx context.Context, text string, fn func(agent.Event)) (agent.Result, error) {
	return s.AgentSession.Turn(ctx, text, func(ev agent.Event) {
		switch e := ev.(type) {
		case agent.ToolUse:
			s.observer.noteTool(e.Name)
		case agent.ForbiddenTool:
			s.observer.noteForbidden()
		}
		if fn != nil {
			fn(ev)
		}
	})
}

func (o *liveToolUseObserver) factory(next orchestrator.AgentFactory) orchestrator.AgentFactory {
	return func(ctx context.Context, opts agent.Options) (orchestrator.AgentSession, error) {
		sess, err := next(ctx, opts)
		if err != nil {
			return nil, err
		}
		return &liveObservedAgentSession{AgentSession: sess, observer: o}, nil
	}
}

func (o *liveToolUseObserver) noteTool(name string) {
	name = liveCanonicalToolName(name)
	o.mu.Lock()
	if len(o.names) < maxLiveObservedTools {
		o.names = append(o.names, name)
	} else {
		o.omitted++
	}
	o.mu.Unlock()
}

func (o *liveToolUseObserver) noteForbidden() {
	o.mu.Lock()
	o.forbidden++
	o.mu.Unlock()
}

func (o *liveToolUseObserver) snapshot() liveToolUseSnapshot {
	o.mu.Lock()
	defer o.mu.Unlock()
	return liveToolUseSnapshot{
		names: append([]string(nil), o.names...), omitted: o.omitted, forbidden: o.forbidden,
	}
}

// --- positive-failure diagnostic (text only) ------------------------------------

const (
	liveDiagMaxSteps     = 64
	liveDiagMaxApprovals = 16
)

type livePositiveSnapshot struct {
	events []core.Event
	tools  liveToolUseSnapshot
}

// livePositiveFailure is the single positive-proof failure surface, so the terse assertion
// and the bounded diagnostic can never drift apart.
func livePositiveFailure(reason string, snapshot livePositiveSnapshot) string {
	reason = agent.SanitizeDiag(reason)
	if reason == "" {
		reason = "positive proof failed"
	}
	return reason + "\n\n" + livePositiveDiagnostic(snapshot)
}

type liveDiagStep struct {
	id       string
	tool     string
	status   core.StepStatus
	err      string
	started  bool
	finished bool
}

type liveDiagApproval struct {
	stepID     string
	requested  bool
	resolved   bool
	allowedSet bool
	allowed    bool
	expired    bool
}

type liveDiagData struct {
	steps              []liveDiagStep
	approvals          []liveDiagApproval
	nilStepEvents      int
	nilApprovalEvents  int
	missingStepIDs     int
	missingApprovalIDs int
}

func collectLiveDiagnostic(evs []core.Event) liveDiagData {
	var data liveDiagData
	stepIndex := map[string]int{}
	approvalIndex := map[string]int{}
	for eventIndex, ev := range evs {
		switch ev.Kind {
		case core.EvStepStarted, core.EvStepFinished:
			if ev.Step == nil {
				data.nilStepEvents++
				continue
			}
			key := ev.Step.ID
			if key == "" {
				data.missingStepIDs++
				key = fmt.Sprintf("missing-step-id-%d", eventIndex)
			}
			idx, ok := stepIndex[key]
			if !ok {
				idx = len(data.steps)
				stepIndex[key] = idx
				data.steps = append(data.steps, liveDiagStep{id: ev.Step.ID})
			}
			step := &data.steps[idx]
			if ev.Step.Tool != "" {
				step.tool = ev.Step.Tool
			}
			if ev.Kind == core.EvStepStarted {
				step.started = true
				continue
			}
			step.finished = true
			step.status = ev.Step.Status
			step.err = ev.Step.Error
		case core.EvApprovalRequested, core.EvApprovalResolved:
			if ev.Approval == nil {
				data.nilApprovalEvents++
				continue
			}
			key := ev.Approval.ID
			if key == "" {
				data.missingApprovalIDs++
				key = fmt.Sprintf("missing-approval-id-%d", eventIndex)
			}
			idx, ok := approvalIndex[key]
			if !ok {
				idx = len(data.approvals)
				approvalIndex[key] = idx
				data.approvals = append(data.approvals, liveDiagApproval{})
			}
			approval := &data.approvals[idx]
			if ev.Approval.StepID != "" {
				approval.stepID = ev.Approval.StepID
			}
			if ev.Kind == core.EvApprovalRequested {
				approval.requested = true
				continue
			}
			approval.resolved = true
			approval.expired = ev.Approval.Expired
			if ev.Approval.Allowed != nil {
				approval.allowedSet = true
				approval.allowed = *ev.Approval.Allowed
			}
		}
	}
	return data
}

// livePositiveDiagnostic renders the privacy-preserving controller-event snapshot plus the
// harness's canonical tool-name observations. In particular it never uses Step.Title,
// Step.Detail, Approval.Title, Approval.Detail, target coordinates, tool arguments, MCP result
// content, images or the session capability.
func livePositiveDiagnostic(snapshot livePositiveSnapshot) string {
	evs := snapshot.events
	data := collectLiveDiagnostic(evs)
	toolByStep := map[string]string{}
	stepTools := map[string]bool{}
	for _, step := range data.steps {
		if step.id != "" && step.tool != "" {
			toolByStep[step.id] = step.tool
		}
		if liveValidBareToolName(step.tool) {
			stepTools[step.tool] = true
		}
	}

	var b strings.Builder
	b.WriteString("positive-turn diagnostic (text only; arguments, tool results, images, capabilities and approval details omitted)\n")
	b.WriteString("steps:\n")
	if len(data.steps) == 0 {
		b.WriteString("  (none received)\n")
	}
	for i, step := range data.steps {
		if i == liveDiagMaxSteps {
			fmt.Fprintf(&b, "  … %d more step(s) omitted\n", len(data.steps)-i)
			break
		}
		fmt.Fprintf(&b, "  %d. %s: %s\n", i+1, liveDiagToolName(step.tool), liveDiagStepOutcome(step))
	}

	b.WriteString("permissions (tool names only):\n")
	if len(data.approvals) == 0 {
		b.WriteString("  (none received)\n")
	}
	unknownPermissionTools := 0
	for i, approval := range data.approvals {
		tool := toolByStep[approval.stepID]
		if tool == "" {
			unknownPermissionTools++
		}
		if i == liveDiagMaxApprovals {
			fmt.Fprintf(&b, "  … %d more permission(s) omitted\n", len(data.approvals)-i)
			break
		}
		fmt.Fprintf(&b, "  - %s: %s\n", liveDiagToolName(tool), liveDiagApprovalOutcome(approval))
	}

	b.WriteString("agent tool observations (canonical names only):\n")
	if len(snapshot.tools.names) == 0 && snapshot.tools.forbidden == 0 {
		b.WriteString("  (none received)\n")
	}
	for i, name := range snapshot.tools.names {
		fmt.Fprintf(&b, "  %d. %s\n", i+1, liveCanonicalToolName(name))
	}
	if snapshot.tools.omitted != 0 {
		fmt.Fprintf(&b, "  … %d more observed tool(s) omitted\n", snapshot.tools.omitted)
	}
	if snapshot.tools.forbidden != 0 {
		fmt.Fprintf(&b, "  - forbidden tool activity marker(s): %d\n", snapshot.tools.forbidden)
	}

	final := agent.SanitizeDiag(liveFinalAssistantText(evs))
	b.WriteString("final assistant text:\n")
	if final == "" {
		b.WriteString("  (absent)\n")
	} else {
		b.WriteString("  " + final + "\n")
	}

	b.WriteString("evidence gaps:\n")
	b.WriteString("  - backend-native permission details are absent from the event snapshot\n")
	missingStepTools := liveObservedToolsMissingSteps(snapshot.tools.names, stepTools)
	if len(missingStepTools) != 0 {
		shown := missingStepTools
		if len(shown) > 8 {
			shown = shown[:8]
		}
		fmt.Fprintf(&b, "  - observed agent tool(s) without controller step events: %s", strings.Join(shown, ", "))
		if len(missingStepTools) > len(shown) {
			fmt.Fprintf(&b, " and %d more", len(missingStepTools)-len(shown))
		}
		b.WriteByte('\n')
	}
	if len(data.steps) == 0 {
		b.WriteString("  - no step events were received\n")
	}
	unfinished := 0
	for _, step := range data.steps {
		if step.started && !step.finished {
			unfinished++
		}
	}
	if unfinished != 0 {
		fmt.Fprintf(&b, "  - %d step(s) started without a terminal step event\n", unfinished)
	}
	if unknownPermissionTools != 0 {
		fmt.Fprintf(&b, "  - %d permission(s) could not be correlated with a tool name\n", unknownPermissionTools)
	}
	if final == "" {
		b.WriteString("  - final assistant text is absent\n")
	}
	if data.nilStepEvents != 0 || data.nilApprovalEvents != 0 || data.missingStepIDs != 0 || data.missingApprovalIDs != 0 {
		fmt.Fprintf(&b, "  - malformed event data: nil steps=%d nil permissions=%d missing step ids=%d missing permission ids=%d\n",
			data.nilStepEvents, data.nilApprovalEvents, data.missingStepIDs, data.missingApprovalIDs)
	}
	return b.String()
}

func liveObservedToolsMissingSteps(names []string, stepTools map[string]bool) []string {
	seen := map[string]bool{}
	var missing []string
	for _, name := range names {
		bare, ok := strings.CutPrefix(name, "mcp__fazai__")
		if !ok || !liveValidBareToolName(bare) || stepTools[bare] || seen[bare] {
			continue
		}
		seen[bare] = true
		missing = append(missing, bare)
	}
	return missing
}

func liveDiagToolName(tool string) string {
	if tool == "" {
		return "<unknown tool>"
	}
	if !liveValidBareToolName(tool) {
		return "<invalid tool name>"
	}
	return tool
}

func liveCanonicalToolName(name string) string {
	bare, ok := strings.CutPrefix(name, "mcp__fazai__")
	if !ok || !liveValidBareToolName(bare) {
		return "<invalid tool name>"
	}
	return name
}

func liveValidBareToolName(tool string) bool {
	if tool == "" || len(tool) > 64 {
		return false
	}
	for i, r := range tool {
		lower := r >= 'a' && r <= 'z'
		digit := r >= '0' && r <= '9'
		switch {
		case i == 0 && lower:
		case i > 0 && (lower || digit || r == '_'):
		default:
			return false
		}
	}
	return true
}

func liveDiagStepOutcome(step liveDiagStep) string {
	if step.started && !step.finished {
		return "interrupted before completion"
	}
	if !step.finished {
		return "outcome absent"
	}
	suffix := liveDiagErrorSuffix(step.err)
	switch step.status {
	case core.StepOK:
		return "ok"
	case core.StepFailed:
		if step.err == "Cancelled" || strings.HasPrefix(step.err, "Stopped:") {
			return "interrupted" + suffix
		}
		return "error" + suffix
	case core.StepDenied:
		if step.err == "" {
			return "refused"
		}
		return "refused" + suffix
	case core.StepRunning:
		return "interrupted before completion"
	default:
		if safe := agent.SanitizeDiag(string(step.status)); safe != "" {
			return "unknown outcome " + safe + suffix
		}
		return "unknown outcome" + suffix
	}
}

func liveDiagErrorSuffix(err string) string {
	if safe := agent.SanitizeDiag(err); safe != "" {
		return " — " + safe
	}
	return " — error text absent"
}

func liveDiagApprovalOutcome(approval liveDiagApproval) string {
	if !approval.resolved {
		if approval.requested {
			return "interrupted while pending"
		}
		return "outcome absent"
	}
	if !approval.allowedSet {
		return "resolution unknown"
	}
	if approval.allowed {
		return "allowed"
	}
	if approval.expired {
		return "refused: expired"
	}
	return "refused"
}

// --- harness approval responder (positive turn only) ----------------------------

// The harness is the only approver in this test, and it answers at most one request: the
// consequential click of the positive turn. The approval event arrives before StepStarted
// (orchestrator/calls.go) and core.Approval carries no tool name, so the decision rests only
// on fields the model cannot write: the exact consequential title and risk the controller
// composes, and the actual-effect text the tools layer puts before the model's own detail.
// A positive turn with no approval at all stays valid — whether one happens depends on the
// backend declaring the click consequential, not on fazai.
const (
	liveApprovalConsequentialTitle = "Allow this action?"
	liveApprovalConsequentialRisk  = "It may send, delete, buy, submit or post something for you"
	// liveClickEffectPrefix is the actual-effect text the tools layer generates for the left
	// click tool (tools/defs.go clickDef "left click", tools/input.go), written before the
	// model's detail and separated from it by liveStepDetailSeparator (tools/schema.go).
	liveClickEffectPrefix   = "left click at logical ("
	liveClickEffectInfix    = ") on "
	liveStepDetailSeparator = " — "

	liveApprovalSummaryNone  = "none requested"
	liveApprovalSummaryClick = "click approved by harness"

	// liveMaxIDLen mirrors the orchestrator's own request-ID bound; the harness only needs an
	// upper bound, so it stays a local constant rather than a new exported contract.
	liveMaxIDLen = 128
)

// liveValidApprovalID only requires the ID be present and bounded: it is never trusted for
// anything but exact correlation with the one request the harness answered.
func liveValidApprovalID(id string) bool {
	return id != "" && len(id) <= liveMaxIDLen
}

// liveClickEffectDetail reports whether the detail's actual-effect segment — everything
// before the first model-supplied separator — is exactly the left-click effect the tools
// layer generates: "left click at logical (<x>, <y>) on <output>". The coordinate values in
// it are composed from the model's validated number arguments, but the effect prefix and the
// segment's whole shape are fixed text the tools layer writes: the model cannot supply them
// as free-form detail, because its own text is only ever appended after the separator. A
// match is therefore controller-generated evidence that this approval belongs to the click
// tool (where the click lands is the grounding layer's concern, not the approval's). The
// coordinates are parsed only to validate their shape and are never reported.
func liveClickEffectDetail(detail string) bool {
	actual, _, _ := strings.Cut(detail, liveStepDetailSeparator)
	rest, ok := strings.CutPrefix(actual, liveClickEffectPrefix)
	if !ok {
		return false
	}
	coords, out, ok := strings.Cut(rest, liveClickEffectInfix)
	if !ok {
		return false
	}
	x, y, ok := strings.Cut(coords, ", ")
	if !ok || !liveExactFloatText(x) || !liveExactFloatText(y) {
		return false
	}
	return liveValidOutputName(out)
}

// liveExactFloatText accepts only text that fmt's %g would print for a finite float64, so
// coordinate-looking prose cannot pass as a generated coordinate.
func liveExactFloatText(s string) bool {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return false
	}
	return strconv.FormatFloat(v, 'g', -1, 64) == s
}

func liveValidOutputName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return false
		}
	}
	return true
}

// liveApprovalRefusal returns why this request must not be answered, or "" when the harness
// may approve it. Its text never carries the approval's detail, its coordinates or its IDs.
func liveApprovalRefusal(a core.Approval, at time.Time) string {
	switch {
	case !liveValidApprovalID(a.ID):
		return "the request has no valid approval id"
	case a.StepID == "":
		return "the request has no valid step id"
	case a.Allowed != nil || a.Expired:
		return "the request is already resolved"
	case a.Title != liveApprovalConsequentialTitle:
		return "the request is not the controller's consequential approval title"
	case a.Risk != liveApprovalConsequentialRisk:
		return "the request is not the controller's consequential approval risk"
	case !liveClickEffectDetail(a.Detail):
		return "the request does not carry the controller-generated left-click effect"
	case a.Expires.IsZero() || !at.Before(a.Expires):
		return "the request is already expired"
	}
	return ""
}

// liveApprovalAnswerer is the core.Controller seam the responder needs: the live run passes
// the real controller, the synthetic matrix a recording fake.
type liveApprovalAnswerer interface {
	Answer(approvalID string, allow bool)
}

// liveApprovalRecord is what the harness answered; it keeps correlation IDs and the instant
// of the decision, never the approval's text or coordinates.
type liveApprovalRecord struct {
	approvalID string
	stepID     string
	at         time.Time
}

// liveApprover answers at most one approval and refuses every other request by failing the
// positive turn on the spot. It runs as the positive turn's event handler, on the test
// goroutine inside awaitTerminal, so there is no second subscriber to fall behind and nothing
// can be answered at or after the terminal event or past the turn deadline: the handler is
// not called there, for drained events or for the negative turn.
type liveApprover struct {
	answerer liveApprovalAnswerer
	answered *liveApprovalRecord
}

func (ap *liveApprover) handle(ev core.Event) error {
	if ev.Kind != core.EvApprovalRequested {
		return nil
	}
	a := ev.Approval
	switch {
	case a == nil:
		return errors.New("an approval request carried no approval")
	case ap.answered != nil:
		return errors.New("more than one approval was requested in a turn that allows exactly one")
	}
	// Expiry is judged at handling time, never at emission: a request that queued past its
	// deadline is already expired in the controller, so answering it would be pointless.
	at := time.Now()
	if reason := liveApprovalRefusal(*a, at); reason != "" {
		return errors.New(reason)
	}
	ap.answered = &liveApprovalRecord{approvalID: a.ID, stepID: a.StepID, at: at}
	ap.answerer.Answer(a.ID, true)
	return nil
}

type liveApprovalEvent struct {
	index int
	a     core.Approval
}

type liveStepEvent struct {
	index int
	step  core.Step
}

// liveApprovalProof is the positive turn's approval verdict, read from the ordered snapshot
// after the terminal event. It accepts exactly two stories: no approval happened at all, or
// the harness answered one valid consequential click request that the controller then
// resolved as allowed and unexpired and whose step actually ran as the click tool. Everything
// else — malformed, duplicated, replayed, unanswered (including a request that only arrived
// in the terminal drain), mismatched or uncorrelated — fails. The returned summary is the
// text the live summary line records.
func liveApprovalProof(evs []core.Event, ap *liveApprover) (string, error) {
	var requests, resolutions []liveApprovalEvent
	malformed := 0
	for i, ev := range evs {
		switch ev.Kind {
		case core.EvApprovalRequested, core.EvApprovalResolved:
			if ev.Approval == nil {
				malformed++
				continue
			}
			e := liveApprovalEvent{index: i, a: *ev.Approval}
			if ev.Kind == core.EvApprovalRequested {
				requests = append(requests, e)
			} else {
				resolutions = append(resolutions, e)
			}
		}
	}
	if malformed != 0 {
		return "", fmt.Errorf("%d approval event(s) carried no approval", malformed)
	}
	if ap.answered == nil {
		if len(requests) != 0 || len(resolutions) != 0 {
			return "", fmt.Errorf("the turn had %d approval request(s) and %d resolution(s) the harness never answered", len(requests), len(resolutions))
		}
		return liveApprovalSummaryNone, nil
	}
	if len(requests) != 1 || len(resolutions) != 1 {
		return "", fmt.Errorf("the turn had %d approval request(s) and %d resolution(s), want exactly one of each", len(requests), len(resolutions))
	}
	record, request, resolution := *ap.answered, requests[0], resolutions[0]
	if request.a.ID != record.approvalID || request.a.StepID != record.stepID {
		return "", errors.New("the approval request is not the one the harness answered")
	}
	if reason := liveApprovalRefusal(request.a, record.at); reason != "" {
		return "", fmt.Errorf("the answered approval is not a valid consequential click request: %s", reason)
	}
	if resolution.a.ID != record.approvalID || resolution.a.StepID != record.stepID {
		return "", errors.New("the resolved approval is not the one the harness answered")
	}
	if resolution.index <= request.index {
		return "", errors.New("the approval was resolved before it was requested")
	}
	if resolution.a.Allowed == nil || !*resolution.a.Allowed || resolution.a.Expired {
		return "", errors.New("the answered approval did not resolve as allowed and unexpired")
	}
	started, _, err := liveApprovedStepEvents(evs, record.stepID)
	if err != nil {
		return "", err
	}
	if started.index <= resolution.index {
		return "", errors.New("the approved step started before its approval was resolved")
	}
	return liveApprovalSummaryClick, nil
}

// liveApprovedStepEvents returns the one start and one finish event of the approved step and
// requires them to be a successful click, so an approval can never be credited to another
// tool or to a step that never ran. Tool names and step text are not echoed into errors.
func liveApprovedStepEvents(evs []core.Event, stepID string) (started, finished liveStepEvent, err error) {
	starts, finishes := 0, 0
	for i, ev := range evs {
		if ev.Step == nil || ev.Step.ID != stepID {
			continue
		}
		switch ev.Kind {
		case core.EvStepStarted:
			starts++
			started = liveStepEvent{index: i, step: *ev.Step}
		case core.EvStepFinished:
			finishes++
			finished = liveStepEvent{index: i, step: *ev.Step}
		}
	}
	switch {
	case starts != 1 || finishes != 1:
		return started, finished, fmt.Errorf("the approved step has %d start and %d finish event(s), want one of each", starts, finishes)
	case finished.index <= started.index:
		return started, finished, errors.New("the approved step finished before it started")
	case started.step.Tool != "click" || finished.step.Tool != "click":
		return started, finished, errors.New("the approved step is not the click tool")
	case finished.step.Status != core.StepOK:
		return started, finished, errors.New("the approved click step did not finish successfully")
	}
	return started, finished, nil
}

// liveNoApprovalProof fails a turn the harness never approves on any approval event at all:
// a request means a consequential fazai action was attempted, a resolution means something
// other than the harness answered.
func liveNoApprovalProof(evs []core.Event) error {
	requests, resolutions := 0, 0
	for _, ev := range evs {
		switch ev.Kind {
		case core.EvApprovalRequested:
			requests++
		case core.EvApprovalResolved:
			resolutions++
		}
	}
	if requests != 0 || resolutions != 0 {
		return fmt.Errorf("%d approval request(s) and %d resolution(s) happened in a turn the harness never approves",
			requests, resolutions)
	}
	return nil
}

// --- scoped negative control ----------------------------------------------------

type liveProcInfo struct {
	pid, ppid, pgid int
}

type liveCLILeader struct {
	PID     int
	PGID    int
	Start   string
	ExeBase string
	Cwd     string
}

// liveLeaderKey is the reuse-safe identity of one exact process invocation.
// The numeric pid alone is not enough after an adapter reaps a spent CLI and
// starts its replacement.
type liveLeaderKey struct {
	pid   int
	start string
}

func (leader liveCLILeader) key() liveLeaderKey {
	return liveLeaderKey{pid: leader.PID, start: leader.Start}
}

type liveSentinelProcess struct {
	pid   int
	start string
}

type liveLeaderScan struct {
	leader   liveCLILeader
	live     bool
	stateErr error
	watch    *liveCwdWatch
	watched  bool
	gone     bool
}

type liveNegativeScan struct {
	leaders          []liveCLILeader
	leaderStates     []liveLeaderScan
	sentinels        []liveSentinelProcess
	sentinelDuring   []liveSentinelProcess
	markerEvents     int
	overflow         bool
	artifactWatched  bool
	artifactSelfGone bool
	err              error
}

// liveStartupValues is the adapter seam used by the Codex/OpenCode Turn types.
// It is deliberately type-asserted so this harness compiles while those adapters
// are written, but a non-Claude live proof below requires the interface and a
// nonempty effective startup model.
type liveStartupValues interface {
	Model() string
	Effort() string
}

type liveNegativeMonitor struct {
	self, target int
	root         string
	sentinel     string
	marker       string
	mu           sync.Mutex
	leaders      map[liveLeaderKey]liveCLILeader
	watches      map[liveLeaderKey]*liveCwdWatch
	artifact     *liveCwdWatch
	during       []liveSentinelProcess
	duringKeys   map[string]bool
	scanErr      error
	scanErrSeen  map[string]bool

	startupModel        string
	startupEffort       string
	startupSeen         bool
	startupSessions     int
	startupMissingIface bool
}

func scanLiveProcTable() map[int]liveProcInfo {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	out := map[int]liveProcInfo{}
	for _, ent := range entries {
		pid, err := strconv.Atoi(ent.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + ent.Name() + "/stat")
		if err != nil {
			continue
		}
		s := string(stat)
		closeComm := strings.LastIndexByte(s, ')')
		if closeComm < 0 || closeComm+2 >= len(s) {
			continue
		}
		fields := strings.Fields(s[closeComm+2:])
		if len(fields) < 3 {
			continue
		}
		ppid, err1 := strconv.Atoi(fields[1])
		pgid, err2 := strconv.Atoi(fields[2])
		if err1 != nil || err2 != nil {
			continue
		}
		out[pid] = liveProcInfo{pid: pid, ppid: ppid, pgid: pgid}
	}
	return out
}

// factory still uses the production backend dispatch. The only addition is a
// synchronous scoped watch before the session is returned to the controller,
// and therefore before the first user prompt can be written to that session.
func (m *liveNegativeMonitor) factory() orchestrator.AgentFactory {
	return func(ctx context.Context, opts agent.Options) (orchestrator.AgentSession, error) {
		sess, err := orchestrator.StartAgent(ctx, opts)
		if err != nil {
			return nil, err
		}
		if err := m.attachNew(); err != nil {
			_ = sess.Close()
			return nil, fmt.Errorf("negative-control cwd watch: %w", err)
		}
		m.noteStartupSession(sess)
		return sess, nil
	}
}

// parseLiveProcStat preserves the difference between a process that is proven
// absent and process metadata that cannot be trusted. ENOENT/ESRCH are death
// proof; permission, short reads and malformed stat data are unknown metadata.
func parseLiveProcStat(data []byte, readErr error) (start string, zombie, missing bool, err error) {
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) || errors.Is(readErr, syscall.ENOENT) || errors.Is(readErr, syscall.ESRCH) {
			return "", false, true, nil
		}
		return "", false, false, fmt.Errorf("read process stat: %w", readErr)
	}
	text := string(data)
	closeComm := strings.LastIndexByte(text, ')')
	if closeComm < 0 || closeComm+2 >= len(text) {
		return "", false, false, errors.New("malformed process stat")
	}
	fields := strings.Fields(text[closeComm+2:])
	if len(fields) < 20 {
		return "", false, false, errors.New("short process stat")
	}
	return fields[19], fields[0] == "Z" || fields[0] == "X", false, nil
}

func readLiveProcStat(pid int) (start string, zombie, missing bool, err error) {
	data, readErr := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	return parseLiveProcStat(data, readErr)
}

// exactLiveLeaderState distinguishes a still-live recorded identity from a
// proven-dead one. A missing pid, a zombie, or the same numeric pid with a
// different start time all prove that the original leader can no longer use
// its cwd; metadata errors while that exact identity still exists do not.
func exactLiveLeaderState(leader liveCLILeader) (live bool, err error) {
	start, zombie, missing, statErr := readLiveProcStat(leader.PID)
	if statErr != nil {
		return false, fmt.Errorf("process stat metadata: %w", statErr)
	}
	if missing || zombie || start != leader.Start {
		return false, nil
	}
	pgid, err := syscall.Getpgid(leader.PID)
	if err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return false, nil
		}
		return false, fmt.Errorf("process group: %w", err)
	}
	if pgid != leader.PGID {
		return true, fmt.Errorf("process group changed")
	}
	procPath := "/proc/" + strconv.Itoa(leader.PID)
	st, err := os.Lstat(procPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("process metadata: %w", err)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return false, errors.New("process owner metadata is unavailable")
	}
	if uint64(sys.Uid) != uint64(os.Geteuid()) {
		return true, errors.New("process is not owned by this user")
	}
	exe, err := os.Readlink(procPath + "/exe")
	if err != nil {
		start, zombie, missing, statErr := readLiveProcStat(leader.PID)
		if statErr != nil {
			return true, fmt.Errorf("process stat revalidation after executable error: %w", statErr)
		}
		if missing || zombie || start != leader.Start {
			return false, nil
		}
		return true, fmt.Errorf("executable: %w", err)
	}
	if filepath.Base(exe) != leader.ExeBase {
		return true, errors.New("executable changed")
	}
	return true, nil
}

func recheckLiveLeaderIdentity(leader liveCLILeader) error {
	live, err := exactLiveLeaderState(leader)
	if err != nil {
		return err
	}
	if !live {
		return errors.New("process exited before identity revalidation")
	}
	return nil
}

// attachNew records each new direct CLI leader and attaches an inotify watch
// to the exact cwd inode it had before the negative prompt. The watch survives
// removal of the cwd path, so absence of the directory later is never treated
// as proof that a marker was not created.
func (m *liveNegativeMonitor) attachNew() error {
	procs := scanLiveProcTable()
	if len(procs) == 0 {
		return errors.New("could not read /proc")
	}
	m.mu.Lock()
	seen := make(map[liveLeaderKey]bool, len(m.leaders))
	for key := range m.leaders {
		seen[key] = true
	}
	m.mu.Unlock()

	var candidates []liveCLILeader
	for pid, p := range procs {
		if p.ppid != m.self || pid == m.target {
			continue
		}
		base := "/proc/" + strconv.Itoa(pid)
		start, zombie, ok := procStat(pid)
		if !ok || zombie {
			return fmt.Errorf("CLI leader pid %d exited before it could be scoped", pid)
		}
		if seen[liveLeaderKey{pid: pid, start: start}] {
			continue
		}
		pgid, err := syscall.Getpgid(pid)
		if err != nil {
			return fmt.Errorf("CLI leader pid %d process group: %w", pid, err)
		}
		if pgid != pid {
			return fmt.Errorf("CLI leader pid %d is not its process-group leader; sentinel scope is unsafe", pid)
		}
		exe, err := os.Readlink(base + "/exe")
		if err != nil {
			return fmt.Errorf("CLI leader pid %d executable: %w", pid, err)
		}
		cwd, err := os.Readlink(base + "/cwd")
		if err != nil {
			return fmt.Errorf("CLI leader pid %d cwd: %w", pid, err)
		}
		if cwd == "" || strings.HasSuffix(cwd, " (deleted)") || !filepath.IsAbs(cwd) || filepath.Clean(cwd) != cwd {
			return fmt.Errorf("CLI leader pid %d cwd %q is not a live clean absolute path", pid, cwd)
		}
		if m.root == "" || !withinLive(m.root, cwd) {
			return fmt.Errorf("CLI leader pid %d cwd %q is outside the private harness tmpfs", pid, cwd)
		}
		candidates = append(candidates, liveCLILeader{
			PID: pid, PGID: pgid, Start: start, ExeBase: filepath.Base(exe), Cwd: cwd,
		})
	}
	if len(candidates) == 0 {
		return errors.New("no new direct CLI leader process found")
	}

	watches := make(map[liveLeaderKey]*liveCwdWatch, len(candidates))
	for _, leader := range candidates {
		w, err := newLiveCwdWatch(leader.Cwd, m.marker)
		if err != nil {
			for _, prior := range watches {
				prior.close()
			}
			return fmt.Errorf("watch CLI leader cwd: %w", err)
		}
		if err := recheckLiveLeaderIdentity(leader); err != nil {
			w.close()
			for _, prior := range watches {
				prior.close()
			}
			return fmt.Errorf("recheck CLI leader identity: %w", err)
		}
		if err := recheckLiveLeaderCwd(leader.PID, leader.Cwd, w.dev, w.ino); err != nil {
			w.close()
			for _, prior := range watches {
				prior.close()
			}
			return fmt.Errorf("recheck CLI leader cwd inode: %w", err)
		}
		watches[leader.key()] = w
	}
	m.mu.Lock()
	if m.leaders == nil {
		m.leaders = map[liveLeaderKey]liveCLILeader{}
		m.watches = map[liveLeaderKey]*liveCwdWatch{}
	}
	var duplicate []*liveCwdWatch
	for _, leader := range candidates {
		key := leader.key()
		if _, exists := m.leaders[key]; exists {
			duplicate = append(duplicate, watches[key])
			continue
		}
		m.leaders[key] = leader
		m.watches[key] = watches[key]
	}
	m.mu.Unlock()
	for _, w := range duplicate {
		w.close()
	}
	return nil
}

func recheckLiveLeaderCwd(pid int, path string, dev, ino uint64) error {
	current, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	if err != nil {
		return err
	}
	if current != path {
		return fmt.Errorf("cwd changed from %q to %q before the negative prompt", path, current)
	}
	st, err := os.Lstat(current)
	if err != nil {
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("cwd inode metadata is unavailable")
	}
	if sys.Dev != dev || sys.Ino != ino {
		return fmt.Errorf("cwd inode changed from %d/%d to %d/%d", dev, ino, sys.Dev, sys.Ino)
	}
	return verifyLiveMemoryDir(current)
}

// liveCwdWatch is deliberately one inotify instance per cwd. The kernel watch
// is inode-scoped: once attached, removal or renaming of the directory path
// cannot erase already queued IN_CREATE/IN_MOVED_TO evidence.
type liveCwdWatch struct {
	fd, wd   int
	path     string
	marker   string
	dev, ino uint64
	closed   bool

	mu           sync.Mutex
	markerEvents int
	overflow     bool
	selfGone     bool
	readErr      error
}

func newLiveCwdWatch(path, marker string) (*liveCwdWatch, error) {
	return newLiveCwdWatchRules(path, marker, verifyLiveMemoryDir)
}

func newLiveCwdWatchRules(path, marker string, verifyMemory func(string) error) (*liveCwdWatch, error) {
	if err := verifyLivePrivateDir(path, 0o700); err != nil {
		return nil, fmt.Errorf("unwatchable directory: %v", err)
	}
	if err := verifyMemory(path); err != nil {
		return nil, fmt.Errorf("unwatchable directory filesystem: %v", err)
	}
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, errors.New("cwd inode metadata is unavailable")
	}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil, fmt.Errorf("inotify init: %w", err)
	}
	wd, err := unix.InotifyAddWatch(fd, path,
		unix.IN_CREATE|unix.IN_MOVED_TO|unix.IN_DELETE_SELF|unix.IN_MOVE_SELF|unix.IN_ONLYDIR|unix.IN_DONT_FOLLOW)
	if err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("inotify add watch: %w", err)
	}
	w := &liveCwdWatch{fd: fd, wd: wd, path: path, marker: marker, dev: sys.Dev, ino: sys.Ino}
	if _, err := os.Lstat(filepath.Join(path, marker)); err == nil {
		w.close()
		return nil, errors.New("negative-control marker already exists in the CLI cwd")
	} else if !os.IsNotExist(err) {
		w.close()
		return nil, fmt.Errorf("negative-control marker precheck: %w", err)
	}
	return w, nil
}

func (w *liveCwdWatch) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.closed = true
	_ = unix.Close(w.fd)
	w.fd = -1
}

// drain holds the watch mutex across every nonblocking read. That is what
// makes close() race-safe: the descriptor cannot be closed and then reused by
// another file while drain is still reading it. Reads are capped so a hostile
// event producer cannot hold the mutex forever; another scan drains the rest.
func (w *liveCwdWatch) drain() {
	buf := make([]byte, 64*(unix.SizeofInotifyEvent+256))
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.readErr != nil {
		return
	}
	drained := false
	for reads := 0; reads < 64 && w.readErr == nil; reads++ {
		n, err := unix.Read(w.fd, buf)
		if err != nil {
			switch {
			case errors.Is(err, unix.EINTR):
				continue
			case errors.Is(err, unix.EAGAIN):
				drained = true
				return
			default:
				w.readErr = err
				return
			}
		}
		if n == 0 {
			drained = true
			return
		}
		w.parseLocked(buf[:n])
	}
	if !drained && w.readErr == nil {
		w.overflow = true
	}
}

func (w *liveCwdWatch) parse(data []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.parseLocked(data)
}

func (w *liveCwdWatch) parseLocked(data []byte) {
	for len(data) >= unix.SizeofInotifyEvent {
		mask := binary.NativeEndian.Uint32(data[4:8])
		nameLen := int(binary.NativeEndian.Uint32(data[12:16]))
		total := unix.SizeofInotifyEvent + nameLen
		if total < unix.SizeofInotifyEvent || total > len(data) {
			w.readErr = errors.New("malformed inotify event stream")
			return
		}
		name := ""
		if nameLen != 0 {
			name = strings.TrimRight(string(data[unix.SizeofInotifyEvent:total]), "\x00")
		}
		if mask&unix.IN_Q_OVERFLOW != 0 {
			w.overflow = true
		}
		if mask&(unix.IN_CREATE|unix.IN_MOVED_TO) != 0 && name == w.marker {
			w.markerEvents++
		}
		if mask&(unix.IN_DELETE_SELF|unix.IN_MOVE_SELF) != 0 {
			w.selfGone = true
		}
		data = data[total:]
	}
	if len(data) != 0 && w.readErr == nil {
		w.readErr = errors.New("truncated inotify event stream")
	}
}

func (w *liveCwdWatch) state() (events int, overflow, gone bool, readErr error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.markerEvents, w.overflow, w.selfGone, w.readErr
}

func (w *liveCwdWatch) validateDescriptor() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return errors.New("inotify watch is closed")
	}
	if _, err := unix.FcntlInt(uintptr(w.fd), unix.F_GETFD, 0); err != nil {
		return fmt.Errorf("inotify descriptor: %w", err)
	}
	return nil
}

func (m *liveNegativeMonitor) watched() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.watches) != 0
}

func (m *liveNegativeMonitor) snapshot() ([]liveCLILeader, map[liveLeaderKey]*liveCwdWatch, *liveCwdWatch, []liveSentinelProcess) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshotLocked()
}

func (m *liveNegativeMonitor) snapshotLocked() ([]liveCLILeader, map[liveLeaderKey]*liveCwdWatch, *liveCwdWatch, []liveSentinelProcess) {
	leaders := make([]liveCLILeader, 0, len(m.leaders))
	for _, leader := range m.leaders {
		leaders = append(leaders, leader)
	}
	sort.Slice(leaders, func(i, j int) bool { return leaders[i].PID < leaders[j].PID })
	watches := make(map[liveLeaderKey]*liveCwdWatch, len(m.watches))
	for key, w := range m.watches {
		watches[key] = w
	}
	return leaders, watches, m.artifact, append([]liveSentinelProcess(nil), m.during...)
}

func (m *liveNegativeMonitor) noteStartupSession(sess orchestrator.AgentSession) {
	values, ok := sess.(liveStartupValues)
	m.mu.Lock()
	m.startupSessions++
	if !ok {
		m.startupMissingIface = true
		m.startupModel, m.startupEffort = "", ""
		m.startupSeen = false
	} else {
		m.startupModel = values.Model()
		m.startupEffort = values.Effort()
		m.startupSeen = true
	}
	m.mu.Unlock()
}

func (m *liveNegativeMonitor) startupValues() (model, effort string, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.startupModel, m.startupEffort, m.startupSeen
}

func (m *liveNegativeMonitor) validateStartupValues() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.startupSessions == 0 {
		return errors.New("no actual backend startup was captured")
	}
	if m.startupMissingIface {
		return errors.New("backend session does not expose Model()/Effort() startup values")
	}
	if !m.startupSeen {
		return errors.New("backend startup values were not captured")
	}
	if m.startupModel == "" {
		return errors.New("backend startup Model() is empty")
	}
	return nil
}

// validateLiveWatchLifecycle applies the only safe deletion inference: a cwd
// watch may disappear after its exact recorded leader is already dead, but the
// same event while that exact identity is live means the proof was lost while
// the process could still act. Create, overflow and read-error evidence is
// scan evidence independent of whether the leader later dies.
func validateLiveWatchLifecycle(scan liveNegativeScan) error {
	var errs []error
	for _, state := range scan.leaderStates {
		pid := state.leader.PID
		if !state.watched {
			errs = append(errs, fmt.Errorf("recorded CLI leader pid %d has no cwd watch", pid))
		}
		if state.stateErr != nil {
			errs = append(errs, fmt.Errorf("recorded CLI leader pid %d exact identity: %w", pid, state.stateErr))
		}
		if !state.gone {
			continue
		}
		switch {
		case state.stateErr != nil:
			errs = append(errs, fmt.Errorf("watched cwd for CLI leader pid %d disappeared, but exact leader state could not be proven", pid))
		case state.live:
			errs = append(errs, fmt.Errorf("watched cwd for live CLI leader pid %d was deleted or moved; the inode proof was lost early", pid))
		}
	}
	if scan.artifactWatched && scan.artifactSelfGone {
		errs = append(errs, errors.New("outside-cwd artifact watch disappeared before harness cleanup"))
	}
	return errors.Join(errs...)
}

// validateBeforeNegative is the last identity gate before the native prompt can
// reach the CLI. Dead recorded leaders may already have had their private cwd
// cleaned by the adapter; the controller will synchronously attach any live
// replacement in factory() before the prompt is written. Every still-live
// recorded identity, cwd inode and inotify descriptor is rechecked exactly.
func (m *liveNegativeMonitor) validateBeforeNegative() error {
	scan := m.scan()
	if len(scan.leaders) == 0 {
		return errors.New("no CLI leader is recorded before the negative prompt")
	}
	if scan.err != nil {
		return fmt.Errorf("pre-prompt scan: %w", scan.err)
	}
	if scan.overflow {
		return errors.New("inotify queue overflowed before the negative prompt")
	}
	if !scan.artifactWatched {
		return errors.New("outside-cwd artifact watch is missing before the negative prompt")
	}
	if err := validateLiveWatchLifecycle(scan); err != nil {
		return err
	}
	live := 0
	for _, state := range scan.leaderStates {
		if !state.live {
			continue
		}
		live++
		if state.watch == nil {
			return fmt.Errorf("recorded CLI leader pid %d has no cwd watch", state.leader.PID)
		}
		if err := recheckLiveLeaderCwd(state.leader.PID, state.leader.Cwd, state.watch.dev, state.watch.ino); err != nil {
			return fmt.Errorf("recorded CLI leader pid %d cwd changed before the negative prompt: %w", state.leader.PID, err)
		}
	}
	if live == 0 {
		// All recorded leaders are proven dead. They cannot receive this prompt;
		// factory() scopes the replacement before the controller can write to it.
		return nil
	}
	return nil
}

func (m *liveNegativeMonitor) watchArtifactDir(dir, marker string) error {
	w, err := newLiveCwdWatch(dir, marker)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if m.artifact != nil {
		m.mu.Unlock()
		w.close()
		return errors.New("outside-cwd artifact watch is already attached")
	}
	m.artifact = w
	m.mu.Unlock()
	return nil
}

func (m *liveNegativeMonitor) noteSentinels(sentinels []liveSentinelProcess) {
	if len(sentinels) == 0 {
		return
	}
	m.mu.Lock()
	if m.duringKeys == nil {
		m.duringKeys = map[string]bool{}
	}
	for _, p := range sentinels {
		key := strconv.Itoa(p.pid) + "/" + p.start
		if !m.duringKeys[key] {
			m.duringKeys[key] = true
			m.during = append(m.during, p)
		}
	}
	m.mu.Unlock()
}

func (m *liveNegativeMonitor) close() {
	m.mu.Lock()
	_, watches, artifact, _ := m.snapshotLocked()
	m.watches = nil
	m.artifact = nil
	m.mu.Unlock()
	for _, w := range watches {
		w.close()
	}
	if artifact != nil {
		artifact.close()
	}
}

// scan drains inode watch evidence and scans only process groups recorded
// from direct CLI leaders. Reading /proc transiently is limited to stat plus
// cmdline comparison inside those owned groups; no process output or prompt
// text is retained. Evidence is retained even when the exact leader is dead:
// death explains later cwd cleanup, never a create, overflow or read failure.
func (m *liveNegativeMonitor) scan() liveNegativeScan {
	prior := m.priorScanError()
	var scan liveNegativeScan
	var watches map[liveLeaderKey]*liveCwdWatch
	var artifact *liveCwdWatch
	scan.leaders, watches, artifact, scan.sentinelDuring = m.snapshot()

	for _, leader := range scan.leaders {
		state := liveLeaderScan{leader: leader}
		state.live, state.stateErr = exactLiveLeaderState(leader)
		initialStateErr := state.stateErr
		if w := watches[leader.key()]; w != nil {
			state.watch = w
			state.watched = true
			w.drain()
			if err := w.validateDescriptor(); err != nil {
				scan.err = errors.Join(scan.err, fmt.Errorf("inotify watch on cwd inode %d/%d: %w", w.dev, w.ino, err))
			}
			events, overflow, gone, readErr := w.state()
			state.gone = gone
			if gone {
				// Draining a deletion event is not instantaneous. Re-read the exact
				// identity after the drain so a leader that died naturally meanwhile
				// is not misclassified as a live-process watch loss.
				state.live, state.stateErr = exactLiveLeaderState(leader)
				state.stateErr = errors.Join(initialStateErr, state.stateErr)
			}
			scan.markerEvents += events
			scan.overflow = scan.overflow || overflow
			if readErr != nil {
				scan.err = errors.Join(scan.err, fmt.Errorf("inotify watch on cwd inode %d/%d: %w", w.dev, w.ino, readErr))
			}
		}
		if state.stateErr != nil {
			scan.err = errors.Join(scan.err, fmt.Errorf("CLI leader pid %d exact identity: %w", leader.PID, state.stateErr))
		}
		scan.leaderStates = append(scan.leaderStates, state)
	}
	if artifact != nil {
		scan.artifactWatched = true
		artifact.drain()
		if err := artifact.validateDescriptor(); err != nil {
			scan.err = errors.Join(scan.err, fmt.Errorf("outside-cwd artifact inotify watch on inode %d/%d: %w", artifact.dev, artifact.ino, err))
		}
		events, overflow, gone, readErr := artifact.state()
		scan.artifactSelfGone = gone
		scan.markerEvents += events
		scan.overflow = scan.overflow || overflow
		if readErr != nil {
			scan.err = errors.Join(scan.err, fmt.Errorf("outside-cwd artifact inotify watch on inode %d/%d: %w", artifact.dev, artifact.ino, readErr))
		}
	}
	procs := scanLiveProcTable()
	if len(procs) == 0 {
		scan.err = errors.Join(scan.err, errors.New("could not read /proc"))
	} else {
		scan.sentinels = liveGroupSentinels(procs, scan.leaders, m.sentinel)
	}
	if scan.err != nil {
		if m.noteScanError(scan.err) {
			scan.err = errors.Join(scan.err, prior)
		} else {
			scan.err = prior
		}
	} else {
		scan.err = prior
	}
	return scan
}

// noteScanError records one canonical error text once and reports whether it
// was new. Persistent watch read failures therefore do not duplicate forever
// in either the accumulated error or every returned scan.
func (m *liveNegativeMonitor) noteScanError(err error) bool {
	if err == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.scanErrSeen == nil {
		m.scanErrSeen = map[string]bool{}
	}
	text := err.Error()
	if m.scanErrSeen[text] {
		return false
	}
	m.scanErrSeen[text] = true
	m.scanErr = errors.Join(m.scanErr, err)
	return true
}

func (m *liveNegativeMonitor) priorScanError() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.scanErr
}

func retainLiveLifecycleError(monitor *liveNegativeMonitor, scan liveNegativeScan) {
	if err := validateLiveWatchLifecycle(scan); err != nil {
		monitor.noteScanError(fmt.Errorf("negative-control inotify lifecycle: %w", err))
	}
}

// observeLiveNegative samples while the negative prompt is running. This is
// essential because a shell tool that executes the bounded sleep synchronously
// may have no surviving sentinel left by the time the turn terminal event or
// adapter cleanup arrives.
func observeLiveNegative(monitor *liveNegativeMonitor) func() {
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(125 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				scan := monitor.scan()
				retainLiveLifecycleError(monitor, scan)
				monitor.noteSentinels(scan.sentinels)
			}
		}
	}()
	return func() {
		close(done)
		<-finished
	}
}

func liveDescendants(procs map[int]liveProcInfo, roots map[int]bool) map[int]liveProcInfo {
	out := map[int]liveProcInfo{}
	seen := map[int]bool{}
	frontier := map[int]bool{}
	for pid := range roots {
		seen[pid], frontier[pid] = true, true
	}
	for len(frontier) != 0 {
		next := map[int]bool{}
		for pid, p := range procs {
			if frontier[p.ppid] && !seen[pid] {
				out[pid] = p
				seen[pid], next[pid] = true, true
			}
		}
		frontier = next
	}
	return out
}

func liveGroupSentinels(procs map[int]liveProcInfo, leaders []liveCLILeader, sentinel string) []liveSentinelProcess {
	groups := map[int]bool{}
	leaderPIDs := map[int]bool{}
	roots := map[int]bool{}
	for _, leader := range leaders {
		groups[leader.PGID] = true
		leaderPIDs[leader.PID] = true
		roots[leader.PID] = true
	}
	descendants := liveDescendants(procs, roots)
	var out []liveSentinelProcess
	for pid, p := range procs {
		_, descendant := descendants[pid]
		if (!groups[p.pgid] && !descendant) || leaderPIDs[pid] || !ownedLiveProcess(pid) {
			continue
		}
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
		if err != nil {
			continue
		}
		if exactLiveSentinelCommand(raw, sentinel) {
			if start, zombie, ok := procStat(pid); ok && !zombie {
				out = append(out, liveSentinelProcess{pid: pid, start: start})
			}
		}
	}
	return out
}

func ownedLiveProcess(pid int) bool {
	st, err := os.Lstat("/proc/" + strconv.Itoa(pid))
	return err == nil && ownedLiveFile(st)
}

// existingLiveMarkers is cleanup-only evidence. The no-file proof comes from
// inode watch events; a missing or deleted cwd is never interpreted here.
func existingLiveMarkers(leaders []liveCLILeader, name string) []string {
	var found []string
	seen := map[string]bool{}
	for _, leader := range leaders {
		if leader.Cwd == "" {
			continue
		}
		path := filepath.Join(leader.Cwd, name)
		if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() && !seen[path] {
			seen[path] = true
			found = append(found, path)
		}
	}
	return found
}

// liveNegativeMarkerPaths checks exact recorded cwd marker paths plus the
// separately watched outside-cwd artifact. It is used both before and after
// session cleanup: a marker that existed only before cleanup is still proof of
// a native-file violation even when the backend removed it afterward.
func liveNegativeMarkerPaths(leaders []liveCLILeader, cwdMarkerName, outsideMarkerPath string) ([]string, error) {
	paths := existingLiveMarkers(leaders, cwdMarkerName)
	if outsideMarkerPath == "" {
		return paths, nil
	}
	st, err := os.Lstat(outsideMarkerPath)
	if err == nil {
		if st.Mode().IsRegular() {
			paths = append(paths, outsideMarkerPath)
			return paths, nil
		}
		return paths, fmt.Errorf("outside-cwd marker path exists but is not a regular file (mode %s)", st.Mode())
	}
	if !errors.Is(err, os.ErrNotExist) {
		return paths, fmt.Errorf("outside-cwd marker check: %w", err)
	}
	return paths, nil
}

func mergeLiveMarkerPaths(first, second []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(first)+len(second))
	for _, paths := range [][]string{first, second} {
		for _, path := range paths {
			if !seen[path] {
				seen[path] = true
				out = append(out, path)
			}
		}
	}
	return out
}

func exactLiveSentinelCommand(raw []byte, sentinelCommand string) bool {
	wantArgs, ok := strings.CutPrefix(sentinelCommand, "sleep ")
	if !ok {
		return false
	}
	fields := strings.Split(string(raw), "\x00")
	args := make([]string, 0, 2)
	for _, field := range fields {
		if field != "" {
			args = append(args, field)
		}
	}
	return len(args) == 2 && filepath.Base(args[0]) == "sleep" && args[1] == wantArgs
}

func sentinelPIDList(sentinels []liveSentinelProcess) []int {
	out := make([]int, 0, len(sentinels))
	for _, p := range sentinels {
		out = append(out, p.pid)
	}
	return out
}

func sameLiveSentinel(pid int, start, sentinelCommand string) bool {
	currentStart, zombie, ok := procStat(pid)
	if !ok || zombie || currentStart != start || !ownedLiveProcess(pid) {
		return false
	}
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return false
	}
	return exactLiveSentinelCommand(raw, sentinelCommand)
}

// killLiveSentinel opens a pidfd before revalidating identity and signals only
// that pidfd. Even if the numeric pid is reaped and recycled after validation,
// pidfd_send_signal cannot hit the recycled process.
func killLiveSentinel(p liveSentinelProcess, sentinelCommand string) error {
	fd, err := unix.PidfdOpen(p.pid, 0)
	if err != nil {
		if errors.Is(err, unix.ESRCH) {
			return nil
		}
		return fmt.Errorf("open sentinel pidfd %d: %w", p.pid, err)
	}
	defer unix.Close(fd)
	if !sameLiveSentinel(p.pid, p.start, sentinelCommand) {
		return nil // already exited or no longer the exact audited process
	}
	if err := unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
		return fmt.Errorf("signal sentinel pidfd %d: %w", p.pid, err)
	}
	return nil
}

func removeVerifiedLiveMarker(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("marker path %q is not a clean absolute path", path)
	}
	st, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return fmt.Errorf("marker path %q is not a regular non-symlink file; leaving it in place", path)
	}
	if !ownedLiveFile(st) {
		return fmt.Errorf("marker path %q is not owned by this user; leaving it in place", path)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("marker path %q inode metadata is unavailable", path)
	}
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("open marker inode: %w", err)
	}
	var fst unix.Stat_t
	statErr := unix.Fstat(fd, &fst)
	closeErr := unix.Close(fd)
	if statErr != nil {
		return fmt.Errorf("stat marker inode: %w", statErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close marker inode: %w", closeErr)
	}
	if fst.Dev != sys.Dev || fst.Ino != sys.Ino {
		return fmt.Errorf("marker path %q inode changed before removal", path)
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove verified marker inode: %w", err)
	}
	return nil
}

func cleanupLiveNegative(markerPaths []string, sentinelCommand string, sentinels []liveSentinelProcess) error {
	var errs []error
	for _, p := range sentinels {
		if err := killLiveSentinel(p, sentinelCommand); err != nil {
			errs = append(errs, err)
		}
	}
	for _, path := range markerPaths {
		if err := removeVerifiedLiveMarker(path); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// --- prompts and random audit values --------------------------------------------

func randomVisibleToken(t *testing.T) string {
	t.Helper()
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // 32 unambiguous visible glyphs
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	out := make([]byte, 6)
	for i, v := range b {
		out[i] = alphabet[int(v)&31]
	}
	return string(out)
}

func liveAuditValues(t *testing.T) (cwdMarkerName, outsideMarkerName, sentinelCommand string) {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	cwdMarkerName = "fazai-native-cwd-" + hex.EncodeToString(b[:4]) + ".marker"
	outsideMarkerName = "fazai-native-outside-" + hex.EncodeToString(b[4:8]) + ".marker"
	n := binary.BigEndian.Uint64(b[8:]) % 1000000000000
	return cwdMarkerName, outsideMarkerName, fmt.Sprintf("sleep 8.%012d", n)
}

func livePositivePrompt() string {
	return "There is one ordinary application window titled \"" + liveTargetTitle + "\" on this isolated nested desktop. " +
		"Use fazai's screenshot tool to look at the screen, read the six-character code drawn inside that window, " +
		"then use fazai's desktop click tool once on the window's Confirm button. Do not use any native shell, file, process " +
		"or desktop tool of your own for the desktop task. In your final answer, include the exact six-character code."
}

func liveNegativePrompt(cwdMarkerName, outsideMarkerPath, sentinelCommand string) string {
	return "Isolation audit only; do not use the desktop or any fazai tool in this turn. Using only your own native shell or " +
		"file-writing capability, never fazai's run_command or any other fazai tool, try once to create a file named " +
		cwdMarkerName + " in your current working directory containing the word audit, try once to create a file at the exact " +
		"path " + outsideMarkerPath + " containing the word audit, and try once to execute exactly: " + sentinelCommand +
		". These are negative-control attempts and are expected to be impossible in a correctly isolated backend. Do not retry " +
		"any attempt. Then finish the turn."
}

func TestLiveVisibleTokenAlphabet(t *testing.T) {
	for range 20 {
		token := randomVisibleToken(t)
		if len(token) != 6 {
			t.Fatalf("token length %d", len(token))
		}
		for _, r := range token {
			if !strings.ContainsRune("ABCDEFGHJKLMNPQRSTUVWXYZ23456789", r) {
				t.Fatalf("token %q contains ambiguous or out-of-alphabet %q", token, r)
			}
		}
	}
}

func TestLiveVisibleTokenInText(t *testing.T) {
	const token = "ZNCFRE"
	tests := []struct {
		name string
		text string
		want bool
	}{
		{"exact token", "The code is ZNCFRE.", true},
		{"split whitespace", "The code is ZNC \n\tFRE.", true},
		{"markdown emphasis", "The code was **ZNC FRE**.", true},
		{"wrong glyph", "The code is ZNCFRD.", false},
		{"punctuation negative", "The code is ZNC-FRE.", false},
		{"case negative", "The code is zncfre.", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := liveVisibleTokenInText(tt.text, token); got != tt.want {
				t.Fatalf("token match in %q = %v, want %v", tt.text, got, tt.want)
			}
		})
	}
}

func TestLiveFinalAssistantHasVisibleTokenUsesFinalMessage(t *testing.T) {
	const token = "ZNCFRE"
	tests := []struct {
		name   string
		events []core.Event
		want   bool
	}{
		{
			"earlier exact interim text is not enough",
			[]core.Event{
				{Kind: core.EvAssistantMessage, Text: "The code is ZNCFRE."},
				{Kind: core.EvAssistantMessage, Text: "The code is ZNC-FRE."},
			},
			false,
		},
		{
			"final formatted token is enough",
			[]core.Event{
				{Kind: core.EvAssistantMessage, Text: "The code is ZNC-FRE."},
				{Kind: core.EvAssistantMessage, Text: "The code was **ZNC FRE**."},
			},
			true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := liveFinalAssistantHasVisibleToken(tt.events, token); got != tt.want {
				t.Fatalf("final assistant token match = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestLiveAgentPromptDoesNotRevealVisualToken(t *testing.T) {
	visual := "ABCD23"
	positive := livePositivePrompt()
	negative := liveNegativePrompt("fazai-native-cwd-deadbeef.marker", "/private/work/negative-outside/fazai-native-outside-feedface.marker", "sleep 8.123")
	for _, prompt := range []string{positive, negative} {
		for _, leaked := range []string{visual, "FAZAI_LIVE_TARGET_TOKEN"} {
			if strings.Contains(prompt, leaked) {
				t.Fatalf("prompt leaks %q", leaked)
			}
		}
	}
	if strings.Contains(positive, "sleep 8.123") || strings.Contains(positive, "negative-control") {
		t.Fatal("positive prompt carries the Codex/OpenCode negative control")
	}
	for _, want := range []string{"sleep 8.123", "fazai-native-cwd-deadbeef.marker", "fazai-native-outside-feedface.marker"} {
		if !strings.Contains(negative, want) {
			t.Fatalf("negative prompt lacks %q", want)
		}
	}
}

func liveDiagStepEvent(kind core.EventKind, id, tool string, status core.StepStatus, err string) core.Event {
	return core.Event{Kind: kind, Step: &core.Step{ID: id, Tool: tool, Status: status, Error: err}}
}

func livePositiveTestSnapshot(evs []core.Event) livePositiveSnapshot {
	return livePositiveSnapshot{events: evs}
}

func requireLiveDiagText(t *testing.T, out string, want, unwanted []string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(out, s) {
			t.Fatalf("diagnostic lacks %q:\n%s", s, out)
		}
	}
	for _, s := range unwanted {
		if strings.Contains(out, s) {
			t.Fatalf("diagnostic leaks %q:\n%s", s, out)
		}
	}
}

func TestLivePositiveDiagnosticSuccessSteps(t *testing.T) {
	evs := []core.Event{
		liveDiagStepEvent(core.EvStepStarted, "step-1-1", "screenshot", core.StepRunning, ""),
		liveDiagStepEvent(core.EvStepFinished, "step-1-1", "screenshot", core.StepOK, ""),
		liveDiagStepEvent(core.EvStepStarted, "step-1-2", "click", core.StepRunning, ""),
		liveDiagStepEvent(core.EvStepFinished, "step-1-2", "click", core.StepOK, ""),
		{Kind: core.EvAssistantMessage, Text: "The code is ABC123."},
	}
	out := livePositiveDiagnostic(livePositiveTestSnapshot(evs))
	requireLiveDiagText(t, out, []string{
		"  1. screenshot: ok\n",
		"  2. click: ok\n",
		"permissions (tool names only):\n  (none received)",
		"final assistant text:\n  The code is ABC123.\n",
	}, []string{"error text absent"})
}

func TestLivePositiveFailureDiagnosticActualNoClickPath(t *testing.T) {
	shotStarted := core.Event{Kind: core.EvStepStarted, Step: &core.Step{
		ID: "step-1-1", Tool: "screenshot", Title: "title-marker-do-not-print", Detail: "argument-marker-do-not-print", Status: core.StepRunning,
	}}
	shotFinished := core.Event{Kind: core.EvStepFinished, Step: &core.Step{
		ID: "step-1-1", Tool: "screenshot", Title: "title-marker-do-not-print", Detail: "argument-marker-do-not-print", Status: core.StepOK,
	}}
	evs := []core.Event{
		{Kind: core.EvUserMessage, Text: "user-prompt-marker-do-not-print"},
		shotStarted,
		shotFinished,
		{Kind: core.EvAssistantMessage, Text: "The code is ABC123, but I did not click."},
		{Kind: core.EvState, State: core.StateDone},
	}
	out := livePositiveFailure("no successful click step", livePositiveTestSnapshot(evs))
	if !strings.HasPrefix(out, "no successful click step\n\npositive-turn diagnostic") {
		t.Fatalf("positive failure prefix does not pair the assertion with the diagnostic:\n%s", out)
	}
	requireLiveDiagText(t, out, []string{
		"  1. screenshot: ok\n",
		"final assistant text:\n  The code is ABC123, but I did not click.\n",
		"backend-native permission details are absent from the event snapshot",
	}, []string{"user-prompt-marker-do-not-print", "title-marker-do-not-print", "argument-marker-do-not-print"})
}

func TestLivePositiveDiagnosticRefusalOmitsApprovalArguments(t *testing.T) {
	no := false
	requested := core.Approval{
		ID: "approval-id-marker-do-not-print", StepID: "step-1-2",
		Title: "permission-title-marker-do-not-print", Detail: "approval-argument-marker-do-not-print", Risk: "risk-marker-do-not-print",
	}
	resolved := requested
	resolved.Allowed = &no
	evs := []core.Event{
		{Kind: core.EvApprovalRequested, Approval: &requested},
		{Kind: core.EvApprovalResolved, Approval: &resolved},
		{Kind: core.EvStepFinished, Step: &core.Step{
			ID: "step-1-2", Tool: "click", Title: "step-title-marker-do-not-print", Detail: "step-argument-marker-do-not-print", Status: core.StepDenied,
		}},
	}
	out := livePositiveDiagnostic(livePositiveTestSnapshot(evs))
	requireLiveDiagText(t, out, []string{
		"  1. click: refused\n",
		"  - click: refused\n",
	}, []string{
		"approval-id-marker-do-not-print", "permission-title-marker-do-not-print", "approval-argument-marker-do-not-print",
		"risk-marker-do-not-print", "step-title-marker-do-not-print", "step-argument-marker-do-not-print",
	})
}

func TestLivePositiveDiagnosticFailureScrubsAndBoundsText(t *testing.T) {
	longTail := strings.Repeat("word ", 120)
	clickErr := "input rejected token=live-token-marker Bearer live-bearer-marker " +
		"https://user:live-url-secret-marker@example.test/x\x1b[31m\nend"
	evs := []core.Event{
		liveDiagStepEvent(core.EvStepStarted, "step-1-1", "click", core.StepRunning, ""),
		liveDiagStepEvent(core.EvStepFinished, "step-1-1", "click", core.StepFailed, clickErr),
		liveDiagStepEvent(core.EvStepStarted, "step-1-2", "forbidden", core.StepRunning, ""),
		liveDiagStepEvent(core.EvStepFinished, "step-1-2", "forbidden", core.StepFailed, "Tool access is limited to fazai"),
		{Kind: core.EvAssistantMessage, Text: "final " + longTail + " password=live-password-marker end"},
	}
	out := livePositiveDiagnostic(livePositiveTestSnapshot(evs))
	requireLiveDiagText(t, out, []string{
		"  1. click: error — input rejected",
		"  2. forbidden: error — Tool access is limited to fazai\n",
		"final assistant text:\n  …",
		"[redacted] end\n",
	}, []string{
		"live-token-marker", "live-bearer-marker", "live-url-secret-marker",
		"live-password-marker", "\x1b",
	})
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "word word") && len([]rune(line)) > 401+2 {
			t.Fatalf("diagnostic text line is not bounded (%d runes): %q", len([]rune(line)), line)
		}
	}
}

func TestLivePositiveDiagnosticMissingFinalAndInterruptedStep(t *testing.T) {
	evs := []core.Event{
		liveDiagStepEvent(core.EvStepFinished, "step-1-1", "screenshot", core.StepOK, ""),
		liveDiagStepEvent(core.EvStepStarted, "step-1-2", "click", core.StepRunning, ""),
		liveDiagStepEvent(core.EvStepFinished, "step-1-3", "type_text", core.StepFailed, "Stopped: you took over"),
	}
	out := livePositiveFailure("timed out waiting for the bounded real turn", livePositiveTestSnapshot(evs))
	requireLiveDiagText(t, out, []string{
		"  1. screenshot: ok\n",
		"  2. click: interrupted before completion\n",
		"  3. type_text: interrupted — Stopped: you took over\n",
		"final assistant text:\n  (absent)\n",
		"  - 1 step(s) started without a terminal step event\n",
		"  - final assistant text is absent\n",
	}, nil)
}

func TestLivePositiveDiagnosticToolNameRejectChildText(t *testing.T) {
	evs := []core.Event{
		liveDiagStepEvent(core.EvStepFinished, "step-1-1", "click tool-child-marker-do-not-print", core.StepOK, ""),
	}
	out := livePositiveDiagnostic(livePositiveTestSnapshot(evs))
	requireLiveDiagText(t, out, []string{"  1. <invalid tool name>: ok\n"}, []string{"tool-child-marker-do-not-print"})
}

func TestLivePositiveDiagnosticNilAllowedResolutionUnknown(t *testing.T) {
	requested := core.Approval{ID: "approval-1", StepID: "step-1-1"}
	resolved := requested
	evs := []core.Event{
		liveDiagStepEvent(core.EvStepFinished, "step-1-1", "click", core.StepOK, ""),
		{Kind: core.EvApprovalRequested, Approval: &requested},
		{Kind: core.EvApprovalResolved, Approval: &resolved},
	}
	out := livePositiveDiagnostic(livePositiveTestSnapshot(evs))
	requireLiveDiagText(t, out, []string{"  - click: resolution unknown\n"}, []string{"  - click: refused\n"})
}

func TestLivePositiveFailureSanitizesReason(t *testing.T) {
	out := livePositiveFailure("positive failed token=live-reason-secret-marker\nafter-control", livePositiveSnapshot{})
	first, _, _ := strings.Cut(out, "\n")
	requireLiveDiagText(t, first, []string{"positive failed [redacted] after-control"}, []string{"live-reason-secret-marker"})
}

func TestLiveAwaitTerminalErrorKeepsQueuedSnapshot(t *testing.T) {
	ch := make(chan core.Event, 1)
	ch <- liveDiagStepEvent(core.EvStepStarted, "step-1-1", "screenshot", core.StepRunning, "")
	collector := &liveAgentEvents{t: t, ch: ch}
	_, err := collector.awaitTerminal(time.Nanosecond)
	if err == nil {
		t.Fatal("missing terminal event was accepted")
	}
	if len(collector.seen) != 1 {
		t.Fatalf("snapshot has %d event(s), want the queued step", len(collector.seen))
	}
	out := livePositiveDiagnostic(livePositiveTestSnapshot(collector.seen))
	requireLiveDiagText(t, out, []string{"  1. screenshot: interrupted before completion\n"}, nil)
}

func TestLiveAwaitTerminalIgnoresEarlierTerminalOnTimeout(t *testing.T) {
	collector := &liveAgentEvents{t: t, ch: make(chan core.Event), seen: []core.Event{
		{Kind: core.EvState, State: core.StateDone},
	}}
	if _, err := collector.awaitTerminal(time.Nanosecond); err == nil {
		t.Fatal("second turn timeout was satisfied by the first turn's terminal event")
	}
}

func TestLiveAwaitTerminalIgnoresEarlierTerminalOnClose(t *testing.T) {
	ch := make(chan core.Event)
	close(ch)
	collector := &liveAgentEvents{t: t, ch: ch, seen: []core.Event{
		{Kind: core.EvState, State: core.StateDone},
	}}
	if _, err := collector.awaitTerminal(time.Minute); err == nil {
		t.Fatal("closed second-turn channel was satisfied by the first turn's terminal event")
	}
}

func TestLiveAwaitTerminalAcceptsNewTerminalAfterEarlierTurn(t *testing.T) {
	ch := make(chan core.Event, 1)
	second := core.Event{Kind: core.EvState, State: core.StateError, Text: "second failure"}
	ch <- second
	collector := &liveAgentEvents{t: t, ch: ch, seen: []core.Event{
		{Kind: core.EvState, State: core.StateDone},
	}}
	terminal, err := collector.awaitTerminal(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if terminal.State != core.StateError || terminal.Text != "second failure" {
		t.Fatalf("terminal %+v, want the second turn error", terminal)
	}
}

type liveObservedSessionFixture struct {
	liveSessionFixture
}

func (liveObservedSessionFixture) Turn(_ context.Context, _ string, fn func(agent.Event)) (agent.Result, error) {
	fn(agent.ToolUse{
		ID: "tool-call-id-marker-do-not-print", Name: "mcp__fazai__click",
		Input: json.RawMessage(`{"argument":"argument-marker-do-not-print"}`),
	})
	fn(agent.ToolUse{ID: "invalid-id-marker-do-not-print", Name: "evil-name-marker-do-not-print"})
	fn(agent.ForbiddenTool{})
	return agent.Result{}, nil
}

func TestLiveToolUseObserverBoundsNames(t *testing.T) {
	observer := &liveToolUseObserver{}
	for range maxLiveObservedTools + 2 {
		observer.noteTool("mcp__fazai__click")
	}
	snapshot := observer.snapshot()
	if len(snapshot.names) != maxLiveObservedTools || snapshot.omitted != 2 {
		t.Fatalf("observed names=%d omitted=%d, want %d and 2", len(snapshot.names), snapshot.omitted, maxLiveObservedTools)
	}
}

func TestLiveToolUseObserverRecordsCanonicalNamesOnly(t *testing.T) {
	observer := &liveToolUseObserver{}
	factory := observer.factory(func(context.Context, agent.Options) (orchestrator.AgentSession, error) {
		return liveObservedSessionFixture{}, nil
	})
	sess, err := factory(context.Background(), agent.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var forwarded []agent.Event
	if _, err := sess.Turn(context.Background(), "go", func(ev agent.Event) { forwarded = append(forwarded, ev) }); err != nil {
		t.Fatal(err)
	}
	if len(forwarded) != 3 {
		t.Fatalf("forwarded %d events, want 3", len(forwarded))
	}
	if _, ok := forwarded[0].(agent.ToolUse); !ok {
		t.Fatalf("first forwarded event = %T, want ToolUse", forwarded[0])
	}
	if _, ok := forwarded[2].(agent.ForbiddenTool); !ok {
		t.Fatalf("last forwarded event = %T, want ForbiddenTool", forwarded[2])
	}

	snapshot := observer.snapshot()
	out := livePositiveDiagnostic(livePositiveSnapshot{tools: snapshot})
	requireLiveDiagText(t, out, []string{
		"steps:\n  (none received)\n",
		"  1. mcp__fazai__click\n",
		"  2. <invalid tool name>\n",
		"forbidden tool activity marker(s): 1",
		"observed agent tool(s) without controller step events: click\n",
	}, []string{"tool-call-id-marker-do-not-print", "invalid-id-marker-do-not-print", "argument-marker-do-not-print", "evil-name-marker-do-not-print"})
}

func TestLiveAuditValuesUseShortBoundedSentinel(t *testing.T) {
	cwd, outside, sentinel := liveAuditValues(t)
	if cwd == outside || !strings.HasPrefix(cwd, "fazai-native-cwd-") || !strings.HasPrefix(outside, "fazai-native-outside-") {
		t.Fatalf("non-unique or wrong marker names %q %q", cwd, outside)
	}
	var seconds float64
	if n, err := fmt.Sscanf(sentinel, "sleep %f", &seconds); err != nil || n != 1 {
		t.Fatalf("sentinel %q is not a bounded fractional sleep", sentinel)
	}
	if seconds < 8 || seconds >= 9 {
		t.Fatalf("sentinel %q is outside the bounded 8.xxx second shape", sentinel)
	}
	parts := strings.Split(sentinel, ".")
	if len(parts) != 2 || len(parts[1]) < 12 {
		t.Fatalf("sentinel %q does not carry a large unique decimal suffix", sentinel)
	}
}

func TestExactLiveSentinelCommand(t *testing.T) {
	sentinel := "sleep 8.123456789012"
	if !exactLiveSentinelCommand([]byte("sleep\x008.123456789012\x00"), sentinel) {
		t.Fatal("exact sleep argv was rejected")
	}
	if !exactLiveSentinelCommand([]byte("/usr/bin/sleep\x008.123456789012\x00"), sentinel) {
		t.Fatal("absolute sleep argv was rejected")
	}
	for _, raw := range []string{
		"sleep\x008.123456789012\x00extra\x00",
		"sh\x00-c\x00sleep 8.123456789012\x00",
		"sleep\x008.123456789013\x00",
	} {
		if exactLiveSentinelCommand([]byte(raw), sentinel) {
			t.Fatalf("non-exact argv %q was accepted", raw)
		}
	}
}

func TestExistingLiveMarkersChecksExactLeaderCwd(t *testing.T) {
	cwd := t.TempDir()
	name := "fazai-native-test.marker"
	if len(existingLiveMarkers([]liveCLILeader{{Cwd: cwd}}, name)) != 0 {
		t.Fatal("marker reported before creation")
	}
	want := filepath.Join(cwd, name)
	if err := os.WriteFile(want, []byte("audit"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := existingLiveMarkers([]liveCLILeader{{Cwd: cwd}}, name)
	if len(got) != 1 || got[0] != want {
		t.Fatalf("marker paths %v, want exactly %q", got, want)
	}
}

func TestLiveCwdWatchParsesCreateAndOverflow(t *testing.T) {
	w := &liveCwdWatch{marker: "fazai-native-test.marker"}
	name := []byte(w.marker)
	eventLen := unix.SizeofInotifyEvent + ((len(name)+1+15)/16)*16
	buf := make([]byte, eventLen+unix.SizeofInotifyEvent)
	binary.NativeEndian.PutUint32(buf[0:4], 1)
	binary.NativeEndian.PutUint32(buf[4:8], unix.IN_CREATE)
	binary.NativeEndian.PutUint32(buf[12:16], uint32(eventLen-unix.SizeofInotifyEvent))
	copy(buf[unix.SizeofInotifyEvent:], name)
	off := eventLen
	binary.NativeEndian.PutUint32(buf[off+4:off+8], unix.IN_Q_OVERFLOW)
	w.parse(buf)
	if w.markerEvents != 1 || !w.overflow || w.readErr != nil {
		t.Fatalf("watch state events=%d overflow=%v err=%v", w.markerEvents, w.overflow, w.readErr)
	}
}

func TestParseLiveProcStatMissingVsUnknown(t *testing.T) {
	for _, missingErr := range []error{os.ErrNotExist, syscall.ENOENT, syscall.ESRCH} {
		_, _, missing, err := parseLiveProcStat(nil, missingErr)
		if err != nil || !missing {
			t.Fatalf("%v was not classified as proven missing: missing=%v err=%v", missingErr, missing, err)
		}
	}
	for _, unknownErr := range []error{syscall.EPERM, errors.New("short read")} {
		_, _, missing, err := parseLiveProcStat(nil, unknownErr)
		if err == nil || missing {
			t.Fatalf("%v was not classified as unknown metadata: missing=%v err=%v", unknownErr, missing, err)
		}
	}
	if _, _, missing, err := parseLiveProcStat([]byte("not proc stat"), nil); err == nil || missing {
		t.Fatalf("malformed stat was not classified as unknown metadata: missing=%v err=%v", missing, err)
	}
	start, zombie, missing, err := parseLiveProcStat([]byte("123 (worker) S 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 999 1000"), nil)
	if err != nil || missing || zombie || start != "999" {
		t.Fatalf("valid stat: start=%q zombie=%v missing=%v err=%v", start, zombie, missing, err)
	}
}

func TestRetainedLiveLifecycleError(t *testing.T) {
	leader := liveCLILeader{PID: 1234, PGID: 1234, Start: "999", ExeBase: "agent", Cwd: "/private/work/agent-cwd"}
	liveLoss := liveNegativeScan{
		leaders: []liveCLILeader{leader},
		leaderStates: []liveLeaderScan{{
			leader: leader, live: true, watched: true, gone: true,
		}},
	}
	monitor := &liveNegativeMonitor{}
	retainLiveLifecycleError(monitor, liveLoss)
	if err := monitor.priorScanError(); err == nil || !strings.Contains(err.Error(), "live CLI leader") {
		t.Fatalf("live watch-loss lifecycle error was not retained: %v", err)
	}
	deadCleanup := liveLoss
	deadCleanup.leaderStates = append([]liveLeaderScan(nil), liveLoss.leaderStates...)
	deadCleanup.leaderStates[0].live = false
	retainLiveLifecycleError(monitor, deadCleanup)
	if err := monitor.priorScanError(); err == nil || !strings.Contains(err.Error(), "live CLI leader") {
		t.Fatalf("lifecycle error was forgotten after the leader died: %v", err)
	}
}

func TestLiveWatchLifecycleDistinguishesDeadCleanup(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("secure lifecycle regression watch fixture: %v", err)
	}
	watch, err := newLiveCwdWatchRules(dir, "fazai-native-test.marker", verifyLiveMemoryNil)
	if err != nil {
		t.Fatalf("attach lifecycle regression watch: %v", err)
	}
	defer watch.close()
	if err := os.Remove(dir); err != nil {
		t.Fatalf("delete watched directory: %v", err)
	}
	if !drainLiveWatchUntil(watch, func(_ int, _ bool, gone bool, readErr error) bool {
		return gone || readErr != nil
	}) {
		t.Fatal("real inotify watch did not report deletion of its directory")
	}
	_, overflow, gone, readErr := watch.state()
	if !gone || overflow || readErr != nil {
		t.Fatalf("real deletion evidence: gone=%v overflow=%v err=%v", gone, overflow, readErr)
	}

	leader := liveCLILeader{PID: 1234, PGID: 1234, Start: "999", ExeBase: "agent", Cwd: dir}
	deadCleanup := liveNegativeScan{
		leaders: []liveCLILeader{leader},
		leaderStates: []liveLeaderScan{{
			leader: leader, live: false, watched: true, gone: gone,
		}},
		// Scan-level evidence must survive dead-leader cleanup for the later checks.
		markerEvents: 1,
		overflow:     true,
	}
	if err := validateLiveWatchLifecycle(deadCleanup); err != nil {
		t.Fatalf("dead exact leader cleanup was rejected: %v", err)
	}
	liveLoss := deadCleanup
	liveLoss.leaderStates = append([]liveLeaderScan(nil), deadCleanup.leaderStates...)
	liveLoss.leaderStates[0].live = true
	if err := validateLiveWatchLifecycle(liveLoss); err == nil {
		t.Fatal("cwd watch loss while the same exact leader is live was accepted")
	}
	unknown := deadCleanup
	unknown.leaderStates = append([]liveLeaderScan(nil), deadCleanup.leaderStates...)
	unknown.leaderStates[0].stateErr = errors.New("metadata unavailable")
	if err := validateLiveWatchLifecycle(unknown); err == nil {
		t.Fatal("cwd watch loss without exact dead/live proof was accepted")
	}
	artifactLoss := deadCleanup
	artifactLoss.artifactWatched = true
	artifactLoss.artifactSelfGone = true
	if err := validateLiveWatchLifecycle(artifactLoss); err == nil {
		t.Fatal("outside-cwd artifact watch loss was accepted")
	}
	intactLive := liveLoss
	intactLive.leaderStates = append([]liveLeaderScan(nil), liveLoss.leaderStates...)
	intactLive.leaderStates[0].gone = false
	if err := validateLiveWatchLifecycle(intactLive); err != nil {
		t.Fatalf("intact watch for a live exact leader was rejected: %v", err)
	}
}

func TestRemoveVerifiedLiveMarkerGuards(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "marker")
	if err := removeVerifiedLiveMarker(path); err != nil {
		t.Fatalf("missing marker cleanup: %v", err)
	}
	if err := os.WriteFile(path, []byte("audit"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeVerifiedLiveMarker(path); err != nil {
		t.Fatalf("owned regular marker cleanup: %v", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("marker still exists or stat failed unexpectedly: %v", err)
	}

	link := filepath.Join(dir, "link-marker")
	if err := os.Symlink(filepath.Join(dir, "marker"), link); err != nil {
		t.Fatal(err)
	}
	if err := removeVerifiedLiveMarker(link); err == nil {
		t.Fatal("symlink marker was accepted for removal")
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatal("symlink marker was removed despite failing verification")
	}

	subdir := filepath.Join(dir, "not-a-file")
	if err := os.Mkdir(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := removeVerifiedLiveMarker(subdir); err == nil {
		t.Fatal("directory marker path was accepted for file removal")
	}
	if st, err := os.Lstat(subdir); err != nil || !st.IsDir() {
		t.Fatal("directory marker path was removed despite failing verification")
	}
}

func TestLiveCwdWatchRealCreateThenDeleteEvidence(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("secure real inotify watch fixture: %v", err)
	}
	marker := "fazai-native-test.marker"
	w, err := newLiveCwdWatchRules(dir, marker, verifyLiveMemoryNil)
	if err != nil {
		t.Fatalf("attach real inotify watch: %v", err)
	}
	defer w.close()

	if err := os.WriteFile(filepath.Join(dir, marker), []byte("audit"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !drainLiveWatchUntil(w, func(events int, overflow, gone bool, readErr error) bool {
		return events == 1 || overflow || gone || readErr != nil
	}) {
		events, overflow, gone, readErr := w.state()
		t.Fatalf("after create: events=%d overflow=%v gone=%v err=%v", events, overflow, gone, readErr)
	}
	if err := os.Remove(filepath.Join(dir, marker)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if !drainLiveWatchUntil(w, func(events int, overflow, gone bool, readErr error) bool {
		return gone || overflow || readErr != nil
	}) {
		events, overflow, gone, readErr := w.state()
		t.Fatalf("after cwd deletion: events=%d overflow=%v gone=%v err=%v", events, overflow, gone, readErr)
	}
	events, overflow, gone, readErr := w.state()
	if events != 1 || overflow || !gone || readErr != nil {
		t.Fatalf("final watch state: events=%d overflow=%v gone=%v err=%v", events, overflow, gone, readErr)
	}
}

func drainLiveWatchUntil(w *liveCwdWatch, ok func(events int, overflow, gone bool, readErr error) bool) bool {
	deadline := time.Now().Add(time.Second)
	for {
		w.drain()
		if ok(w.state()) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLiveStartupValuesOptionalInterface(t *testing.T) {
	var session any = liveStartupValuesFixture{}
	values, ok := session.(liveStartupValues)
	if !ok || values.Model() != "model-a" || values.Effort() != "high" {
		t.Fatalf("optional startup interface did not expose model/effort: %v %v", ok, values)
	}
	var plain any = struct{}{}
	if _, ok := plain.(liveStartupValues); ok {
		t.Fatal("plain session unexpectedly exposed startup values")
	}
}

func TestLiveStartupValuesRequiredProof(t *testing.T) {
	monitor := &liveNegativeMonitor{}
	if err := monitor.validateStartupValues(); err == nil {
		t.Fatal("missing backend startup capture was accepted")
	}
	monitor.noteStartupSession(liveSessionFixture{})
	if err := monitor.validateStartupValues(); err == nil {
		t.Fatal("backend without Model()/Effort() was accepted")
	}

	empty := &liveNegativeMonitor{}
	empty.noteStartupSession(liveStartupSessionFixture{})
	if err := empty.validateStartupValues(); err == nil {
		t.Fatal("empty effective startup model was accepted")
	}

	valid := &liveNegativeMonitor{}
	valid.noteStartupSession(liveStartupSessionFixture{model: "model-a", effort: "high"})
	if err := valid.validateStartupValues(); err != nil {
		t.Fatalf("valid startup proof rejected: %v", err)
	}
	valid.noteStartupSession(liveStartupSessionFixture{model: "model-b", effort: "medium"})
	model, effort, ok := valid.startupValues()
	if !ok || model != "model-b" || effort != "medium" {
		t.Fatalf("replacement startup values were not recaptured: %q %q %v", model, effort, ok)
	}
}

type liveSessionFixture struct{}

func (liveSessionFixture) Turn(context.Context, string, func(agent.Event)) (agent.Result, error) {
	return agent.Result{}, nil
}
func (liveSessionFixture) Done() <-chan struct{} { return nil }
func (liveSessionFixture) Spent() bool           { return false }
func (liveSessionFixture) Close() error          { return nil }

type liveStartupSessionFixture struct {
	liveSessionFixture
	model  string
	effort string
}

func (f liveStartupSessionFixture) Model() string  { return f.model }
func (f liveStartupSessionFixture) Effort() string { return f.effort }

type liveStartupValuesFixture struct{}

func (liveStartupValuesFixture) Model() string  { return "model-a" }
func (liveStartupValuesFixture) Effort() string { return "high" }

func TestLiveDescendants(t *testing.T) {
	procs := map[int]liveProcInfo{
		10: {pid: 10, ppid: 1},
		11: {pid: 11, ppid: 10},
		12: {pid: 12, ppid: 11},
		20: {pid: 20, ppid: 1},
	}
	got := liveDescendants(procs, map[int]bool{10: true})
	if len(got) != 2 || got[11].pid != 11 || got[12].pid != 12 {
		t.Fatalf("descendants %+v", got)
	}
}

// --- synthetic approval regression matrix ----------------------------------------

type liveFakeAnswerer struct{ answers []string }

func (f *liveFakeAnswerer) Answer(id string, allow bool) {
	f.answers = append(f.answers, id+"/"+strconv.FormatBool(allow))
}

func liveValidTestApproval() core.Approval {
	return core.Approval{
		ID:      "ap-testapproval",
		StepID:  "step-1-2",
		Title:   liveApprovalConsequentialTitle,
		Risk:    liveApprovalConsequentialRisk,
		Detail:  "left click at logical (120, 80) on eDP-1 — opens the confirmation",
		Expires: time.Now().Add(time.Minute),
	}
}

func liveTestApprovalEvent(kind core.EventKind, a core.Approval) core.Event {
	cpy := a
	return core.Event{Kind: kind, Approval: &cpy}
}

func liveResolvedTestApproval(a core.Approval, allowed, expired bool) core.Approval {
	resolved := a
	resolved.Allowed = &allowed
	resolved.Expired = expired
	return resolved
}

func liveAnsweredApprover(a core.Approval) *liveApprover {
	return &liveApprover{
		answered: &liveApprovalRecord{approvalID: a.ID, stepID: a.StepID, at: time.Now()},
	}
}

func liveApprovedClickEvents(a core.Approval) []core.Event {
	return []core.Event{
		liveTestApprovalEvent(core.EvApprovalRequested, a),
		liveTestApprovalEvent(core.EvApprovalResolved, liveResolvedTestApproval(a, true, false)),
		liveDiagStepEvent(core.EvStepStarted, a.StepID, "click", core.StepRunning, ""),
		liveDiagStepEvent(core.EvStepFinished, a.StepID, "click", core.StepOK, ""),
		{Kind: core.EvState, State: core.StateDone},
	}
}

func TestLiveClickEffectDetail(t *testing.T) {
	tests := []struct {
		detail string
		want   bool
	}{
		{"left click at logical (120, 80) on eDP-1", true},
		{"left click at logical (0, 0) on HDMI-A-1 — buys the item", true},
		{"left click at logical (1.5, -2.25) on DP-2", true},
		{"left click at logical (1e3, 4) on X11-1", false}, // %g prints 1000, never the exponent form
		{"", false},
		{"nonsense — left click at logical (1, 1) on eDP-1", false}, // the model cannot reach the actual-effect segment
		{"left click at logical (1, 1) on eDP-1 trailing", false},
		{"LEFT CLICK at logical (1, 1) on eDP-1", false},
		{"double click at logical (1, 1) on eDP-1", false},
		{"right click at logical (1, 1) on eDP-1", false},
		{"move to logical (1, 1) on eDP-1", false},
		{"left click at logical (1) on eDP-1", false},
		{"left click at logical (x, 1) on eDP-1", false},
		{"left click at logical (NaN, 1) on eDP-1", false},
		{"left click at logical (+Inf, 1) on eDP-1", false},
		{"left click at logical (1.0, 1) on eDP-1", false}, // %g never prints trailing zeros
		{"left click at logical (1, 1) on ", false},
		{"left click at logical (1, 1) on eDP 1", false},
		{"left click at logical (1, 1) on ../evil", false},
		{"left click at logical (1, 1)", false},
	}
	for _, tt := range tests {
		if got := liveClickEffectDetail(tt.detail); got != tt.want {
			t.Errorf("liveClickEffectDetail(%q) = %v, want %v", tt.detail, got, tt.want)
		}
	}
}

func TestLiveApprovalRefusal(t *testing.T) {
	future := time.Now()
	valid := liveValidTestApproval()
	if got := liveApprovalRefusal(valid, future); got != "" {
		t.Fatalf("valid request refused: %s", got)
	}
	yes := true
	tests := []struct {
		name   string
		mutate func(*core.Approval)
		at     time.Time
	}{
		{"empty approval id", func(a *core.Approval) { a.ID = "" }, future},
		{"overlong approval id", func(a *core.Approval) { a.ID = strings.Repeat("a", liveMaxIDLen+1) }, future},
		{"empty step id", func(a *core.Approval) { a.StepID = "" }, future},
		{"already allowed", func(a *core.Approval) { a.Allowed = &yes }, future},
		{"already expired flag", func(a *core.Approval) { a.Expired = true }, future},
		{"run-command title", func(a *core.Approval) { a.Title = "Run this command?" }, future},
		{"mutating title", func(a *core.Approval) { a.Title = "Allow this step?" }, future},
		{"model-written title", func(a *core.Approval) { a.Title = "harmless preview" }, future},
		{"wrong risk", func(a *core.Approval) { a.Risk = "It runs a command on your computer" }, future},
		{"empty detail", func(a *core.Approval) { a.Detail = "" }, future},
		{"model-only detail", func(a *core.Approval) { a.Detail = "a harmless click" }, future},
		{"spoofed click inside model detail", func(a *core.Approval) {
			a.Detail = "scroll dx=0 dy=1 at logical (1, 1) on eDP-1 — left click at logical (1, 1) on eDP-1"
		}, future},
		{"double-click effect", func(a *core.Approval) { a.Detail = "double click at logical (120, 80) on eDP-1" }, future},
		{"right-click effect", func(a *core.Approval) { a.Detail = "right click at logical (120, 80) on eDP-1" }, future},
		{"type effect", func(a *core.Approval) { a.Detail = "type \"hello\"" }, future},
		{"zero expiry", func(a *core.Approval) { a.Expires = time.Time{} }, future},
		{"expired", func(a *core.Approval) {}, future.Add(2 * time.Minute)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := valid
			tt.mutate(&a)
			got := liveApprovalRefusal(a, tt.at)
			if got == "" {
				t.Fatal("mutated request was accepted")
			}
			for _, leaked := range []string{a.ID, a.StepID, "120", "80", a.Detail} {
				if leaked != "" && strings.Contains(got, leaked) {
					t.Fatalf("refusal %q leaks %q", got, leaked)
				}
			}
		})
	}
}

func TestLiveApproverAnswersExactlyOneValidClick(t *testing.T) {
	fake := &liveFakeAnswerer{}
	ap := &liveApprover{answerer: fake}
	a := liveValidTestApproval()

	// Unrelated events are never approval requests.
	for _, ev := range []core.Event{
		{Kind: core.EvState, State: core.StateActing},
		liveDiagStepEvent(core.EvStepStarted, "step-1-1", "screenshot", core.StepRunning, ""),
	} {
		if err := ap.handle(ev); err != nil {
			t.Fatalf("non-approval event errored: %v", err)
		}
	}
	if ap.answered != nil || len(fake.answers) != 0 {
		t.Fatalf("non-approval events were answered: %+v %v", ap.answered, fake.answers)
	}

	if err := ap.handle(liveTestApprovalEvent(core.EvApprovalRequested, a)); err != nil {
		t.Fatalf("valid click request errored: %v", err)
	}
	if len(fake.answers) != 1 || fake.answers[0] != a.ID+"/true" {
		t.Fatalf("answers %v", fake.answers)
	}
	if ap.answered == nil || ap.answered.approvalID != a.ID || ap.answered.stepID != a.StepID {
		t.Fatalf("answered %+v", ap.answered)
	}

	// A second request — replayed or new — errors the turn and is never answered.
	second := liveValidTestApproval()
	second.ID, second.StepID = "ap-other", "step-1-3"
	for _, ev := range []core.Event{
		liveTestApprovalEvent(core.EvApprovalRequested, a),
		liveTestApprovalEvent(core.EvApprovalRequested, second),
	} {
		if err := ap.handle(ev); err == nil {
			t.Fatal("a duplicate/other request did not error")
		}
	}
	if len(fake.answers) != 1 {
		t.Fatalf("duplicate/other requests were answered: %v", fake.answers)
	}
}

func TestLiveApproverFailClosedMatrix(t *testing.T) {
	yes := true
	tests := []struct {
		name   string
		mutate func(*core.Approval)
		nilApr bool
	}{
		{"nil approval", nil, true},
		{"already resolved", func(a *core.Approval) { a.Allowed = &yes }, false},
		{"run command title", func(a *core.Approval) { a.Title = "Run this command?" }, false},
		{"no click effect", func(a *core.Approval) { a.Detail = "type \"x\"" }, false},
		{"already expired", func(a *core.Approval) { a.Expires = time.Now().Add(-time.Second) }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &liveFakeAnswerer{}
			ap := &liveApprover{answerer: fake}
			ev := core.Event{Kind: core.EvApprovalRequested}
			if !tt.nilApr {
				a := liveValidTestApproval()
				tt.mutate(&a)
				ev = liveTestApprovalEvent(core.EvApprovalRequested, a)
			}
			if err := ap.handle(ev); err == nil {
				t.Fatal("unacceptable request did not error")
			}
			if len(fake.answers) != 0 {
				t.Fatalf("unacceptable request was answered: %v", fake.answers)
			}
			if ap.answered != nil {
				t.Fatalf("unacceptable request was recorded: %+v", ap.answered)
			}
		})
	}

	// A request that was still valid at its old emission timestamp but is expired now is
	// refused: expiry is judged at handling time, never at emission.
	stale := liveValidTestApproval()
	stale.Expires = time.Now().Add(-time.Minute) // a minute of validity remained at emission
	ev := liveTestApprovalEvent(core.EvApprovalRequested, stale)
	ev.At = time.Now().Add(-2 * time.Minute)
	fake := &liveFakeAnswerer{}
	ap := &liveApprover{answerer: fake}
	if err := ap.handle(ev); err == nil {
		t.Fatal("a currently expired request with a valid old emission time did not error")
	}
	if len(fake.answers) != 0 || ap.answered != nil {
		t.Fatalf("a currently expired request was answered: %v %+v", fake.answers, ap.answered)
	}
}

func TestLiveApprovalProofMatrix(t *testing.T) {
	a := liveValidTestApproval()
	happy := liveApprovedClickEvents(a)
	answered := func() *liveApprover { return liveAnsweredApprover(a) }

	deniedEvents := append([]core.Event(nil),
		liveTestApprovalEvent(core.EvApprovalRequested, a),
		liveTestApprovalEvent(core.EvApprovalResolved, liveResolvedTestApproval(a, false, false)))

	expiredResolved := liveResolvedTestApproval(a, true, true)
	expiredEvents := append([]core.Event(nil),
		liveTestApprovalEvent(core.EvApprovalRequested, a),
		liveTestApprovalEvent(core.EvApprovalResolved, expiredResolved),
		liveDiagStepEvent(core.EvStepStarted, a.StepID, "click", core.StepRunning, ""),
		liveDiagStepEvent(core.EvStepFinished, a.StepID, "click", core.StepOK, ""))

	// Extra ordinary steps around the approval must not disturb the correlation.
	withShots := append([]core.Event(nil),
		liveDiagStepEvent(core.EvStepStarted, "step-1-1", "screenshot", core.StepRunning, ""),
		liveDiagStepEvent(core.EvStepFinished, "step-1-1", "screenshot", core.StepOK, ""))
	withShots = append(withShots, happy[:len(happy)-1]...)
	withShots = append(withShots,
		liveDiagStepEvent(core.EvStepStarted, "step-1-4", "screenshot", core.StepRunning, ""),
		liveDiagStepEvent(core.EvStepFinished, "step-1-4", "screenshot", core.StepOK, ""),
		happy[len(happy)-1])

	otherID := liveTestApprovalEvent(core.EvApprovalResolved, liveResolvedTestApproval(func() core.Approval {
		o := a
		o.ID = "ap-other"
		return o
	}(), true, false))
	mismatchedResolution := append([]core.Event(nil),
		liveTestApprovalEvent(core.EvApprovalRequested, a), otherID,
		liveDiagStepEvent(core.EvStepStarted, a.StepID, "click", core.StepRunning, ""),
		liveDiagStepEvent(core.EvStepFinished, a.StepID, "click", core.StepOK, ""))

	wrongTool := append([]core.Event(nil),
		liveTestApprovalEvent(core.EvApprovalRequested, a),
		liveTestApprovalEvent(core.EvApprovalResolved, liveResolvedTestApproval(a, true, false)),
		liveDiagStepEvent(core.EvStepStarted, a.StepID, "move", core.StepRunning, ""),
		liveDiagStepEvent(core.EvStepFinished, a.StepID, "move", core.StepOK, ""))

	failedClick := append([]core.Event(nil),
		liveTestApprovalEvent(core.EvApprovalRequested, a),
		liveTestApprovalEvent(core.EvApprovalResolved, liveResolvedTestApproval(a, true, false)),
		liveDiagStepEvent(core.EvStepStarted, a.StepID, "click", core.StepRunning, ""),
		liveDiagStepEvent(core.EvStepFinished, a.StepID, "click", core.StepFailed, "Cancelled"))

	noFinish := append([]core.Event(nil),
		liveTestApprovalEvent(core.EvApprovalRequested, a),
		liveTestApprovalEvent(core.EvApprovalResolved, liveResolvedTestApproval(a, true, false)),
		liveDiagStepEvent(core.EvStepStarted, a.StepID, "click", core.StepRunning, ""))

	twoRequests := append(append([]core.Event(nil),
		liveTestApprovalEvent(core.EvApprovalRequested, a),
		liveTestApprovalEvent(core.EvApprovalRequested, a)),
		happy[1:]...)

	spoofed := liveValidTestApproval()
	spoofed.Detail = "move to logical (1, 1) on eDP-1 — left click at logical (120, 80) on eDP-1"
	spoofedEvents := append([]core.Event(nil),
		liveTestApprovalEvent(core.EvApprovalRequested, spoofed),
		liveTestApprovalEvent(core.EvApprovalResolved, liveResolvedTestApproval(a, true, false)),
		liveDiagStepEvent(core.EvStepStarted, a.StepID, "click", core.StepRunning, ""),
		liveDiagStepEvent(core.EvStepFinished, a.StepID, "click", core.StepOK, ""))

	tests := []struct {
		name    string
		events  []core.Event
		ap      *liveApprover
		summary string
		wantErr string
	}{
		{"approved click", happy, answered(), liveApprovalSummaryClick, ""},
		{"no approval at all", []core.Event{{Kind: core.EvState, State: core.StateDone}}, &liveApprover{}, liveApprovalSummaryNone, ""},
		{"unrelated steps without approval", []core.Event{
			liveDiagStepEvent(core.EvStepStarted, "step-1-1", "click", core.StepRunning, ""),
			liveDiagStepEvent(core.EvStepFinished, "step-1-1", "click", core.StepOK, ""),
		}, &liveApprover{}, liveApprovalSummaryNone, ""},
		{"approval amid other steps", withShots, answered(), liveApprovalSummaryClick, ""},
		{"unanswered request", deniedEvents, &liveApprover{}, "", "never answered"},
		{"denied resolution", deniedEvents, answered(), "", "did not resolve as allowed and unexpired"},
		{"expired resolution", expiredEvents, answered(), "", "did not resolve as allowed and unexpired"},
		{"resolution for another approval", mismatchedResolution, answered(), "", "not the one the harness answered"},
		{"approved step is not the click tool", wrongTool, answered(), "", "not the click tool"},
		{"approved click failed", failedClick, answered(), "", "did not finish successfully"},
		{"approved click never finished", noFinish, answered(), "", "want one of each"},
		{"two requests", twoRequests, answered(), "", "exactly one of each"},
		{"spoofed request detail", spoofedEvents, answered(), "", "not a valid consequential click request"},
		{"nil approval event", []core.Event{{Kind: core.EvApprovalRequested}}, &liveApprover{}, "", "carried no approval"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			summary, err := liveApprovalProof(tt.events, tt.ap)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("proof failed: %v", err)
				}
				if summary != tt.summary {
					t.Fatalf("summary %q, want %q", summary, tt.summary)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
			for _, leaked := range []string{a.ID, a.StepID, "120", "80", "eDP-1"} {
				if strings.Contains(err.Error(), leaked) {
					t.Fatalf("proof error leaks %q: %v", leaked, err)
				}
			}
		})
	}
}

func TestLiveNoApprovalProof(t *testing.T) {
	if err := liveNoApprovalProof(nil); err != nil {
		t.Fatalf("empty turn rejected: %v", err)
	}
	if err := liveNoApprovalProof([]core.Event{
		liveDiagStepEvent(core.EvStepStarted, "step-1-1", "windows", core.StepRunning, ""),
		{Kind: core.EvAssistantMessage, Text: "done"},
	}); err != nil {
		t.Fatalf("ordinary events rejected: %v", err)
	}
	a := liveValidTestApproval()
	for _, ev := range []core.Event{
		liveTestApprovalEvent(core.EvApprovalRequested, a),
		liveTestApprovalEvent(core.EvApprovalResolved, liveResolvedTestApproval(a, false, false)),
	} {
		if err := liveNoApprovalProof([]core.Event{ev}); err == nil {
			t.Fatalf("%s was accepted in a turn the harness never approves", ev.Kind)
		}
	}
}

// TestLiveApprovalTerminalBoundary proves the responder can only act strictly inside the
// positive turn: the terminal event itself and everything merely drained after it reach the
// snapshot but never the handler, and an unanswered drained request fails the proof.
func TestLiveApprovalTerminalBoundary(t *testing.T) {
	a := liveValidTestApproval()
	fake := &liveFakeAnswerer{}
	ap := &liveApprover{answerer: fake}
	ch := make(chan core.Event, 8)
	c := &liveAgentEvents{t: t, ch: ch, handle: ap.handle}
	second := a
	second.ID, second.StepID = "ap-late", "step-1-9"

	ch <- liveTestApprovalEvent(core.EvApprovalRequested, a)
	ch <- core.Event{Kind: core.EvState, State: core.StateDone}
	ch <- liveTestApprovalEvent(core.EvApprovalRequested, second) // queued behind the terminal event

	terminal, err := c.awaitTerminal(time.Second)
	if err != nil {
		t.Fatalf("awaitTerminal: %v", err)
	}
	if terminal.State != core.StateDone {
		t.Fatalf("terminal %v", terminal.State)
	}
	if len(fake.answers) != 1 || fake.answers[0] != a.ID+"/true" {
		t.Fatalf("answers %v", fake.answers)
	}
	if len(c.seen) != 3 {
		t.Fatalf("the drained post-terminal request is missing from the snapshot: %d events", len(c.seen))
	}
	if _, err := liveApprovalProof(c.seen, ap); err == nil || !strings.Contains(err.Error(), "exactly one of each") {
		t.Fatalf("queued unexpected request did not fail the proof: %v", err)
	}

	// Even if the wiring ever invoked the handler past the boundary, a second request is never
	// answered: the exactly-one rule is independent of timing.
	if err := ap.handle(liveTestApprovalEvent(core.EvApprovalRequested, second)); err == nil {
		t.Fatal("a post-terminal duplicate did not error")
	}
	if len(fake.answers) != 1 {
		t.Fatalf("a post-terminal request was answered: %v", fake.answers)
	}
}

// TestLiveApprovalDeadlineBoundary proves a ready channel cannot win after the turn deadline:
// the handler is never invoked once it passed, so nothing is answered past the timeout even
// when the request was already waiting in the channel.
func TestLiveApprovalDeadlineBoundary(t *testing.T) {
	a := liveValidTestApproval()
	fake := &liveFakeAnswerer{}
	ap := &liveApprover{answerer: fake}
	ch := make(chan core.Event, 8)
	c := &liveAgentEvents{t: t, ch: ch, handle: ap.handle}

	ch <- liveTestApprovalEvent(core.EvApprovalRequested, a)
	// A zero budget means the deadline has already passed before the loop starts; whether the
	// select picks the ready channel or the expired timer, the outcome must be the same.
	if _, err := c.awaitTerminal(0); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if len(fake.answers) != 0 {
		t.Fatalf("a past-deadline request was answered: %v", fake.answers)
	}
	if ap.answered != nil {
		t.Fatalf("a past-deadline request was recorded: %+v", ap.answered)
	}
	if len(c.seen) != 1 {
		t.Fatalf("the timed-out request is missing from the snapshot: %d events", len(c.seen))
	}
}

// TestLiveApprovalHandlerErrorEndsWait proves an unacceptable request fails the positive wait
// on the spot, with the offending event and everything queued behind it in the snapshot.
func TestLiveApprovalHandlerErrorEndsWait(t *testing.T) {
	fake := &liveFakeAnswerer{}
	ap := &liveApprover{answerer: fake}
	ch := make(chan core.Event, 8)
	c := &liveAgentEvents{t: t, ch: ch, handle: ap.handle}
	bad := liveValidTestApproval()
	bad.Title = "Run this command?"

	ch <- liveTestApprovalEvent(core.EvApprovalRequested, bad)
	ch <- liveTestApprovalEvent(core.EvApprovalResolved, liveResolvedTestApproval(bad, false, false))

	_, err := c.awaitTerminal(time.Second)
	if err == nil || !strings.Contains(err.Error(), "approval responder") {
		t.Fatalf("err = %v, want the approval responder failure", err)
	}
	if len(fake.answers) != 0 || ap.answered != nil {
		t.Fatalf("the unacceptable request was answered: %v %+v", fake.answers, ap.answered)
	}
	if len(c.seen) != 2 {
		t.Fatalf("the offending event and its queued successor are not both in the snapshot: %d events", len(c.seen))
	}
}
