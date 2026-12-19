package orchestrator

import (
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/health"
)

// probeStatus makes setup probes single-flight: one run at a time, and requests that arrive
// while one runs coalesce into exactly one more run after it, so a fix the user just made is
// always seen.
type probeStatus struct {
	running bool
	again   bool
	input   string // Health.Input from the last probe; a failed ReleaseAll overrides it
}

// probeLocked starts a probe run, or schedules one after the current run.
func (c *Controller) probeLocked() {
	if c.hp.running {
		c.hp.again = true
		return
	}
	c.hp.running = true
	if !c.spawnLocked(c.probeLoop) {
		c.hp.running = false
	}
}

// probeLoop runs the probes off the lock under the controller's lifetime, which Close cancels;
// the checker returns only once its probes reaped what they started.
func (c *Controller) probeLoop() {
	for {
		rep := c.deps.CheckHealth(c.base)
		c.mu.Lock()
		if c.closed {
			c.hp.running = false
			c.mu.Unlock()
			return
		}
		c.applyReportLocked(rep)
		if !c.hp.again {
			c.hp.running = false
			c.mu.Unlock()
			return
		}
		c.hp.again = false
		c.mu.Unlock()
	}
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
	h.Input = c.hp.input
	if c.rel.failed != "" {
		h.Input = c.rel.failed
	}
	c.health = h
	c.emitLocked(core.Event{Kind: core.EvHealth, Health: &h})
}
