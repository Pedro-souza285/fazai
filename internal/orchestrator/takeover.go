package orchestrator

import (
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/takeover"
)

// takeoverStatus is the watcher's latest report. It is unhealthy until the first report and
// again whenever reports stop for longer than Timing.TakeoverStale.
type takeoverStatus struct {
	reported bool
	h        takeover.Health
	at       time.Time
}

func (c *Controller) takeoverOKLocked() bool {
	return c.tk.reported && c.tk.h.OK() && c.now().Sub(c.tk.at) <= c.t.TakeoverStale
}

func (c *Controller) takeoverTextLocked() string {
	switch {
	case !c.tk.reported:
		return "Takeover detection hasn't started yet"
	case c.now().Sub(c.tk.at) > c.t.TakeoverStale:
		return "Takeover detection stopped responding"
	case c.tk.h.Fault != "":
		return c.tk.h.Fault
	case !c.tk.h.Alive:
		return "Takeover detection isn't running"
	case !c.tk.h.Keyboard && !c.tk.h.Pointer:
		return "Can't read the keyboard or mouse; add yourself to the input group"
	case !c.tk.h.Keyboard:
		return "Can't read the keyboard; add yourself to the input group"
	case !c.tk.h.Pointer:
		return "Can't read the mouse; add yourself to the input group"
	}
	return ""
}

// updateTakeoverLocked publishes a health change. Going unhealthy while takeover is required
// stops acting at once; with the requirement off, fazai says so and keeps going.
func (c *Controller) updateTakeoverLocked() {
	text := c.takeoverTextLocked()
	if text == c.health.Takeover {
		return
	}
	c.health.Takeover = text
	h := c.health
	c.emitLocked(core.Event{Kind: core.EvHealth, Health: &h})
	if text == "" {
		return
	}
	if tr := c.cur; tr == nil || tr.phase != phaseAgent {
		return
	}
	if c.settings.NeedTakeover {
		c.stopForWatcherLocked(text)
	} else {
		c.noticeLocked(text + "; takeover isn't required in Settings, so fazai keeps going.")
	}
}

// stopForWatcherLocked cancels running acting calls, denies a pending acting approval and
// releases input once they finished. New acting calls are refused by checkLocked.
func (c *Controller) stopForWatcherLocked(why string) {
	tr := c.cur
	if tr == nil || tr.phase != phaseAgent {
		return
	}
	stopped := false
	for _, cl := range tr.calls {
		if cl.running && cl.mutating {
			cl.cancel(errUnhealthy)
			stopped = true
		}
	}
	if aw := c.pending; aw != nil && aw.acts {
		aw.call.cancel(errUnhealthy)
		c.resolveLocked(aw, core.ApprovalDenied)
		stopped = true
	}
	if stopped {
		c.releaseInputLocked()
	}
	c.noticeLocked(why + "; fazai won't act until it works again.")
}

// ReportTakeover records the watcher's periodic health report.
func (c *Controller) ReportTakeover(h takeover.Health) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.tk = takeoverStatus{reported: true, h: h, at: c.now()}
	c.updateTakeoverLocked()
}

// HandleTakeover reacts to the user's own input. Escape cancels any busy state. Other input
// pauses a turn that is thinking or acting; it is ignored while dictating, waiting for an
// approval or already paused, so the user can speak and click the HUD.
func (c *Controller) HandleTakeover(ev takeover.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	if ev.Kind == takeover.Escape {
		if c.state.Busy() {
			c.cancelLocked("cancelled")
		}
		return
	}
	tr := c.cur
	if tr == nil || tr.phase != phaseAgent || (c.state != core.StateThinking && c.state != core.StateActing) {
		return
	}
	c.pauseLocked(tr, pauseReason(ev.Kind))
}

// Pause pauses a thinking or acting turn as a takeover does (the tray's Pause); Resume continues.
func (c *Controller) Pause() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	tr := c.cur
	if tr == nil || tr.phase != phaseAgent || (c.state != core.StateThinking && c.state != core.StateActing) {
		return
	}
	c.pauseLocked(tr, "Paused")
}

func pauseReason(k takeover.Kind) string {
	switch k {
	case takeover.Key:
		return "You pressed a key"
	case takeover.Click:
		return "You clicked"
	case takeover.Wheel:
		return "You scrolled"
	}
	return "You moved the mouse"
}
