package orchestrator

import (
	"context"
	"math"
	"strings"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/hexapi"
)

// Microphone levels map RMS dBFS from silenceDB..0 onto 0..1.
const silenceDB = -60.0

func dbToLevel(db float64) float64 {
	if math.IsNaN(db) {
		return 0
	}
	v := (db - silenceDB) / -silenceDB
	return math.Max(0, math.Min(1, v))
}

func voiceErrText(err error) string {
	switch {
	case hexapi.IsNotRunning(err):
		return "Hex isn't running"
	case hexapi.IsBusy(err):
		return "Hex is already recording"
	}
	return "Dictation failed: " + err.Error()
}

// Listen starts a voice turn: listening is shown at once, Hex starts in the background.
func (c *Controller) Listen() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.state.Busy() {
		return
	}
	tr := c.beginTurnLocked(phaseListening)
	dctx, dcancel := context.WithCancel(tr.ctx)
	tr.dictCancel = dcancel
	lang := c.settings.Language
	c.setStateLocked(core.StateListening, "")
	c.spawnLocked(func() { c.startDictation(tr, dctx, lang) })
}

func (c *Controller) startDictation(tr *turn, dctx context.Context, lang string) {
	d, err := c.deps.StartVoice(dctx, lang)
	c.mu.Lock()
	live := c.currentLocked(tr) && (tr.phase == phaseListening || tr.phase == phaseTranscribing)
	if !live {
		c.mu.Unlock()
		if d != nil {
			// Started after the turn ended: discard the recording here, on this tracked worker.
			c.bounded(func(ctx context.Context) {
				if err := d.Cancel(ctx); err != nil {
					c.mu.Lock()
					c.problemLocked("Couldn't discard the recording in Hex")
					c.mu.Unlock()
				}
			})
		}
		return
	}
	defer c.mu.Unlock()
	if err == nil && d == nil {
		err = hexapi.ErrCanceled
	}
	if err != nil {
		tr.dictDone = true
		c.failLocked(tr, voiceErrText(err))
		return
	}
	tr.dict = d
	c.spawnLocked(func() {
		err := d.Partials(dctx, func(p hexapi.Partial) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.currentLocked(tr) && tr.phase == phaseListening {
				c.emitLocked(core.Event{Kind: core.EvPartial, Text: p.Stable, Tentative: p.Tentative})
			}
		})
		c.streamStopped(tr, dctx, err, "Live words stopped updating; fazai is still listening")
	})
	c.spawnLocked(func() {
		err := d.Levels(dctx, func(l hexapi.Level) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.currentLocked(tr) && tr.phase == phaseListening {
				c.emitLocked(core.Event{Kind: core.EvLevel, Level: dbToLevel(l.RMSDB)})
			}
		})
		c.streamStopped(tr, dctx, err, "The microphone level stopped updating; fazai is still listening")
	})
	if hb := d.HeartbeatErr(); hb != nil {
		c.spawnLocked(func() {
			select {
			case err, ok := <-hb:
				if !ok || err == nil {
					return
				}
				c.mu.Lock()
				defer c.mu.Unlock()
				if c.currentLocked(tr) && !tr.dictDone && (tr.phase == phaseListening || tr.phase == phaseTranscribing) {
					c.failLocked(tr, "Hex stopped recording: "+err.Error())
				}
			case <-dctx.Done():
			}
		})
	}
	if tr.phase == phaseTranscribing {
		c.spawnLocked(func() { c.finishDictation(tr, d) })
	}
}

// streamStopped reports a live stream that failed while still listening. Only the display is
// affected: the heartbeat and the final transcript are independent of it.
func (c *Controller) streamStopped(tr *turn, dctx context.Context, err error, msg string) {
	if err == nil || dctx.Err() != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.currentLocked(tr) && tr.phase == phaseListening {
		c.noticeLocked(msg)
	}
}

// StopListening stops recording and sends what was said.
func (c *Controller) StopListening() {
	c.mu.Lock()
	defer c.mu.Unlock()
	tr := c.cur
	if c.closed || tr == nil || c.state != core.StateListening || tr.phase != phaseListening {
		return
	}
	tr.phase = phaseTranscribing
	c.setStateLocked(core.StateTranscribing, "")
	if d := tr.dict; d != nil {
		c.spawnLocked(func() { c.finishDictation(tr, d) })
	}
	// Otherwise Hex is still starting; startDictation finishes once it has the dictation.
}

func (c *Controller) finishDictation(tr *turn, d Dictation) {
	res, err := d.Finish(tr.ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.currentLocked(tr) || tr.phase != phaseTranscribing || tr.dictDone {
		return // cancelled meanwhile; endTurnLocked already discarded the dictation
	}
	tr.dictDone = true
	tr.dictCancel()
	if err != nil {
		c.failLocked(tr, voiceErrText(err))
		return
	}
	text := strings.TrimSpace(res.Transcript)
	if text == "" {
		c.endTurnLocked(tr, false)
		c.setStateLocked(core.StateIdle, "Nothing was heard")
		c.noticeLocked("Nothing was heard") // idle hides the HUD, so its reason alone is never seen
		return
	}
	c.askLocked(tr, text)
}

// CancelListening stops recording and discards it.
func (c *Controller) CancelListening() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || (c.state != core.StateListening && c.state != core.StateTranscribing) {
		return
	}
	c.cancelLocked("cancelled")
}
