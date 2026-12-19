package main

// Part A (backend lead) owns this file: it builds the real orchestrator and its desktop services,
// registers the daemon-side tool methods `fazai mcp` calls, and owns the takeover watcher's
// lifecycle.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/niri"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/hexapi"
	"github.com/nathabonfim59/fazai/internal/ipc"
	"github.com/nathabonfim59/fazai/internal/mcp"
	"github.com/nathabonfim59/fazai/internal/orchestrator"
	"github.com/nathabonfim59/fazai/internal/takeover"
	"github.com/nathabonfim59/fazai/internal/tools"
)

const (
	// watcherFaultEvery re-sends a failed watcher's fault so the controller keeps the specific
	// message instead of its generic "stopped responding" once the heartbeat goes stale.
	watcherFaultEvery = 200 * time.Millisecond
	// watcherRetryAfter is how long a failed watcher stays down before it is started again (a
	// keyboard may be plugged in, or the permission fixed after a relogin that restarts the daemon).
	watcherRetryAfter = 5 * time.Second
	// maxWatcherBackoff caps the retry pause at this many times watcherRetryAfter (5 s → 60 s).
	maxWatcherBackoff = 12
	// coreCloseTimeout bounds how long Close waits for background work.
	coreCloseTimeout = 5 * time.Second
)

// watcher is the physical-input watcher (takeover.Runner in production).
type watcher interface {
	Run(ctx context.Context, emit func(takeover.Event), report func(takeover.Health)) error
}

var _ watcher = (*takeover.Runner)(nil)

// coreDeps is everything the daemon core drives. Production fills it from the real desktop in
// newCore; tests fill it with fakes. Both go through buildCore, so a test exercises the same
// wiring the daemon runs.
type coreDeps struct {
	Settings core.Settings
	Screen   desktop.Screen
	Input    desktop.Input
	Windows  desktop.Windows
	Overlay  core.Overlay // nil draws nothing

	Voice    orchestrator.VoiceStarter
	NewAgent orchestrator.AgentFactory
	Agent    agent.Options // Executable, MCPExecutable, Socket, Env and timeouts
	Watcher  watcher
	Timing   orchestrator.Timing

	// The zero values take production defaults.
	WatcherRetry time.Duration
	FaultEvery   time.Duration
	CloseTimeout time.Duration
}

// newCore builds the production core: real Wayland screen and input, niri windows, Hex, Claude
// Code and the evdev watcher. Nothing is started or opened here; the first screenshot or dictation
// reports a missing compositor protocol or Hex in plain words.
func newCore(ctx context.Context, overlay core.Overlay, _ daemonOptions) (corePart, error) {
	store, err := config.New(config.Dirs{})
	if err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}
	settings, err := store.LoadSettings()
	if err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}
	nc := &niri.Client{}
	screen := &wayland.Screen{}
	if nc.Available() {
		screen.FocusedOutput = nc.FocusedOutput
	}
	return buildCore(ctx, coreDeps{
		Settings: settings,
		Screen:   screen,
		Input:    wayland.NewInput(),
		Windows:  nc,
		Overlay:  overlay,
		Voice:    orchestrator.HexVoice(hexapi.New(hexapi.Options{})),
		NewAgent: orchestrator.Claude,
		Agent:    agent.Options{Socket: ipc.SocketPath()},
		Watcher:  takeover.New(),
	})
}

// buildCore is the one constructor of the daemon core. ctx is the daemon's lifetime; the core
// derives its own from it and Close ends it even when the UI returned first.
func buildCore(ctx context.Context, d coreDeps) (*daemonCore, error) {
	if d.Watcher == nil {
		return nil, errors.New("core: a takeover watcher is required")
	}
	overlay := d.Overlay
	if overlay == nil {
		overlay = core.NopOverlay{}
	}
	var ctlRef atomic.Pointer[orchestrator.Controller]
	reg, err := tools.New(tools.Dependencies{
		Screen:  d.Screen,
		Input:   d.Input,
		Windows: d.Windows,
		Overlay: overlay,
		// Read live so a settings change applies to the next click marker.
		ShowOverlay: func() bool {
			if c := ctlRef.Load(); c != nil {
				return c.Settings().ShowOverlay
			}
			return d.Settings.ShowOverlay
		},
	})
	if err != nil {
		return nil, fmt.Errorf("core: tools: %w", err)
	}
	life, cancel := context.WithCancel(ctx)
	ctl, err := orchestrator.New(life, orchestrator.Dependencies{
		NewAgent:   d.NewAgent,
		Agent:      d.Agent,
		StartVoice: d.Voice,
		Tools:      reg,
		Input:      d.Input,
		Overlay:    overlay,
		Timing:     d.Timing,
	}, d.Settings)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("core: %w", err)
	}
	ctlRef.Store(ctl)
	c := &daemonCore{
		ctl: ctl, watcher: d.Watcher, life: life, cancel: cancel,
		retry: d.WatcherRetry, faultEvery: d.FaultEvery, closeTimeout: d.CloseTimeout,
	}
	if c.retry <= 0 {
		c.retry = watcherRetryAfter
	}
	if c.faultEvery <= 0 {
		c.faultEvery = watcherFaultEvery
	}
	if c.closeTimeout <= 0 {
		c.closeTimeout = coreCloseTimeout
	}
	return c, nil
}

// daemonCore is the corePart: the controller plus the background work around it.
type daemonCore struct {
	ctl     *orchestrator.Controller
	watcher watcher

	life   context.Context // ends at Close or when the daemon's context ends
	cancel context.CancelFunc

	retry, faultEvery, closeTimeout time.Duration

	mu      sync.Mutex
	running bool
	closed  bool
	wg      sync.WaitGroup // Run calls; Add is ordered before Close's Wait by mu
}

var _ corePart = (*daemonCore)(nil)

func (c *daemonCore) Controller() core.Controller { return c.ctl }

// Run keeps the controller's heartbeat check and the takeover watcher going until ctx or Close
// ends them, then waits (bounded) for both. A watcher failure never ends Run: it is reported as an
// unhealthy takeover and the daemon stays available.
func (c *daemonCore) Run(ctx context.Context) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	if c.running {
		c.mu.Unlock()
		return errors.New("core: already running")
	}
	c.running = true
	c.wg.Add(1)
	c.mu.Unlock()
	defer c.wg.Done()

	rctx, cancel := context.WithCancel(c.life)
	defer cancel()
	stop := context.AfterFunc(ctx, cancel)
	defer stop()

	var bg sync.WaitGroup
	bg.Add(2)
	go func() { defer bg.Done(); _ = c.ctl.Run(rctx) }()
	go func() { defer bg.Done(); c.superviseWatcher(rctx) }()

	<-rctx.Done()
	done := make(chan struct{})
	go func() { bg.Wait(); close(done) }()
	t := time.NewTimer(c.closeTimeout)
	defer t.Stop()
	select {
	case <-done:
		return nil
	case <-t.C:
		return errors.New("core: takeover watcher did not stop in time")
	}
}

// superviseWatcher runs the watcher. When it fails, the latest fault it reported (else its error)
// keeps being reported so the HUD says why, and it starts again after a pause that doubles with
// each consecutive failure up to maxWatcherBackoff times the base. A run that reported healthy
// resets the pause. The fault text stays identical across retries, so Health changes only when
// the cause does.
func (c *daemonCore) superviseWatcher(ctx context.Context) {
	var mu sync.Mutex // report may be called from the watcher's own goroutines
	delay := c.retry
	var last string // the watcher's own latest fault; "" once it reported healthy
	report := func(h takeover.Health) {
		mu.Lock()
		if h.Fault != "" {
			last = h.Fault
		} else if h.OK() {
			last = ""
			delay = c.retry
		}
		mu.Unlock()
		c.ctl.ReportTakeover(h)
	}
	for ctx.Err() == nil {
		err := c.watcher.Run(ctx, c.ctl.HandleTakeover, report)
		if ctx.Err() != nil {
			return
		}
		mu.Lock()
		fault, pause := last, delay
		mu.Unlock()
		if fault == "" {
			fault = "Takeover detection stopped"
			if err != nil {
				fault += ": " + err.Error()
			}
		}
		if !c.holdFault(ctx, fault, pause) {
			return
		}
		mu.Lock()
		delay = min(delay*2, c.retry*maxWatcherBackoff)
		mu.Unlock()
	}
}

// holdFault reports fault until the pause ends; false means ctx ended first. Re-reporting an
// unchanged fault publishes nothing; it only keeps the heartbeat from reading as stale.
func (c *daemonCore) holdFault(ctx context.Context, fault string, pause time.Duration) bool {
	retry := time.NewTimer(pause)
	defer retry.Stop()
	tick := time.NewTicker(c.faultEvery)
	defer tick.Stop()
	for {
		c.ctl.ReportTakeover(takeover.Health{Fault: fault})
		select {
		case <-ctx.Done():
			return false
		case <-retry.C:
			return true
		case <-tick.C:
		}
	}
}

// Close stops the controller (cancelling the turn, releasing input and reaping Claude), then the
// background work, each bounded. It is idempotent.
func (c *daemonCore) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()

	var errs []error
	if err := c.ctl.Close(); err != nil {
		errs = append(errs, err)
	}
	c.cancel()
	done := make(chan struct{})
	go func() { c.wg.Wait(); close(done) }()
	t := time.NewTimer(c.closeTimeout)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		errs = append(errs, errors.New("core: background work did not stop in time"))
	}
	return errors.Join(errs...)
}

// Register adds the private methods `fazai mcp` calls. The controller checks the session
// capability and request id of every call: the socket is same-user only, and nothing here grants
// a client more than that capability.
func (c *daemonCore) Register(srv *ipc.Server) {
	srv.Handle("tools.list", func(context.Context, json.RawMessage) (any, error) {
		ts := c.ctl.ListTools()
		if ts == nil {
			ts = []mcp.Tool{}
		}
		return map[string]any{"tools": ts}, nil
	})
	srv.Handle("tools.call", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p mcp.CallParams
		if err := decodeStrict(raw, &p); err != nil {
			return nil, fmt.Errorf("tools.call: %w", err)
		}
		res, err := c.ctl.CallTool(ctx, p)
		if err != nil {
			return nil, err
		}
		return res, nil
	})
	srv.Handle("tools.cancel", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p mcp.CancelParams
		if err := decodeStrict(raw, &p); err != nil {
			return nil, fmt.Errorf("tools.cancel: %w", err)
		}
		if err := c.ctl.CancelTool(p); err != nil {
			return nil, err
		}
		return nil, nil
	})
}

// decodeStrict decodes exactly one JSON object into v: no unknown fields, no trailing data, and
// no missing or null params.
func decodeStrict(raw json.RawMessage, v any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return errors.New("missing params")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("bad params: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("bad params: unexpected data after the object")
	}
	return nil
}
