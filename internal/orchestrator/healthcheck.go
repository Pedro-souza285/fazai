package orchestrator

import (
	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/health"
)

// browserDisconnectedStatus is the bridge's fixed disconnected diagnostic. A nil hook means the
// controller has no bridge at all, which is the same state for the user and the model prompt.
const browserDisconnectedStatus = "Browser extension is not connected"

// browserStatus reads the cheap live bridge snapshot. It is safe under the controller lock only
// because the hook is required never to block or do I/O.
func (c *Controller) browserStatus() string {
	if c.deps.BrowserStatus == nil {
		return browserDisconnectedStatus
	}
	return c.deps.BrowserStatus()
}

// updateBrowserLocked publishes a browser health change. The boolean connection state is what
// session prompts compare, but the exact reason is what Health reports, so reason A→reason B is
// still a real change.
func (c *Controller) updateBrowserLocked() bool {
	status := c.browserStatus()
	if status == c.health.Browser {
		return false
	}
	c.health.Browser = status
	h := c.health
	c.emitLocked(core.Event{Kind: core.EvHealth, Health: &h})
	return true
}

// probeRequest is the selected-agent snapshot one checker run answers for. The generation
// distinguishes identical kinds across an A→B→A settings round trip.
type probeRequest struct {
	kind       core.AgentKind
	generation uint64
}

// probeStatus makes setup probes single-flight: one run at a time, and requests that arrive
// while one runs coalesce into exactly one more run after it, so a fix the user just made is
// always seen. next is the latest request, replacing superseded agent selections.
type probeStatus struct {
	running    bool
	again      bool
	next       probeRequest
	generation uint64
	input      string // Health.Input from the last probe; a failed ReleaseAll overrides it
}

// probeLocked snapshots the selected agent under the controller lock and starts its probe, or
// schedules it after the current run.
func (c *Controller) probeLocked() {
	req := probeRequest{kind: agent.NormalizeKind(c.settings.Agent), generation: c.hp.generation}
	if c.hp.running {
		c.hp.again = true
		c.hp.next = req
		return
	}
	c.hp.running = true
	if !c.spawnLocked(func() { c.probeLoop(req) }) {
		c.hp.running = false
	}
}

// probeLoop runs the probes off the lock under the controller's lifetime, which Close cancels;
// the checker returns only once its probes reaped what they started. A report answers only the
// agent selection snapshot the run started with: every older report is discarded whole.
func (c *Controller) probeLoop(first probeRequest) {
	req := first
	for {
		rep := c.deps.CheckHealth(c.base, req.kind)
		c.mu.Lock()
		if c.closed {
			c.hp.running = false
			c.hp.again = false
			c.mu.Unlock()
			return
		}
		if req.generation == c.hp.generation && req.kind == agent.NormalizeKind(c.settings.Agent) {
			c.applyReportLocked(rep)
		}
		if !c.hp.again {
			c.hp.running = false
			c.mu.Unlock()
			return
		}
		req = c.hp.next
		c.hp.again = false
		c.hp.next = probeRequest{}
		c.mu.Unlock()
	}
}

// checkingAgentHealth is the temporary selected-agent problem shown while its first probe after
// a settings switch is still running. It is nonempty so a stale healthy status cannot read as
// verified.
func checkingAgentHealth(kind core.AgentKind) string {
	switch agent.NormalizeKind(kind) {
	case core.AgentClaude:
		return "Checking Claude…"
	case core.AgentCodex:
		return "Checking Codex…"
	case core.AgentOpenCode:
		return "Checking OpenCode…"
	}
	return "Checking the selected agent…"
}

// applyReportLocked merges a probe report into Health and publishes it. The live watcher owns
// Takeover (a probe only sees group membership, the watcher sees actual devices), and a failed
// ReleaseAll owns Input until a release succeeds.
func (c *Controller) applyReportLocked(rep health.Report) {
	if r, ok := rep.Result(health.Input); ok {
		c.hp.input = r.Text()
	}
	c.updateTakeoverLocked() // may stop acting, so it runs before Takeover is copied
	h := rep.Merge(c.health)
	h.Takeover = c.health.Takeover
	h.Browser = c.health.Browser // the live bridge owns Browser just as the watcher owns Takeover
	h.Input = c.hp.input
	if c.rel.failed != "" {
		h.Input = c.rel.failed
	}
	c.health = h
	c.emitLocked(core.Event{Kind: core.EvHealth, Health: &h})
}
