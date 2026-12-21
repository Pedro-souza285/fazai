package winhud

import (
	"errors"
	"sync"

	"github.com/nathabonfim59/fazai/internal/core"
)

const (
	// maxBatched is how many events may wait for the UI thread before droppable ones (the
	// voice level, partial words, reply deltas) are dropped, as the bus drops them for a slow
	// subscriber.
	maxBatched = 256
	// maxBacklog is how many events may wait at all. Other kinds are never dropped, so a UI
	// thread this far behind is stuck: the HUD stops instead of silently losing a question.
	maxBacklog = 4096
)

var (
	errBacklog     = errors.New("winhud: the HUD thread fell too far behind the controller's events")
	errStreamEnded = errors.New("winhud: the controller's event stream ended")
)

// eventPump carries controller events to the UI thread in their order. The subscription is
// read on its own goroutine; events wait in a batch and one posted delivery applies all of
// them, so a burst costs one wake. Only consecutive voice levels collapse into the latest:
// every other event, droppable or not, is applied as it came.
type eventPump struct {
	post  func(func()) error
	apply func(core.Event) // on the UI thread
	fail  func(error)      // the HUD must stop: a delivery could not be posted, or backlog
	ended func()           // the stream closed while the pump was running

	mu        sync.Mutex
	batch     []core.Event
	spare     []core.Event
	scheduled bool
	failed    bool
}

// run reads ch until it closes (reported through ended) or stop is closed.
func (p *eventPump) run(ch <-chan core.Event, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case ev, ok := <-ch:
			if !ok {
				p.ended()
				return
			}
			p.push(ev)
		}
	}
}

// push adds ev to the batch and posts a delivery when none is pending.
func (p *eventPump) push(ev core.Event) {
	p.mu.Lock()
	if p.failed {
		p.mu.Unlock()
		return
	}
	n := len(p.batch)
	switch {
	case n > 0 && ev.Kind == core.EvLevel && p.batch[n-1].Kind == core.EvLevel:
		p.batch[n-1] = ev
	case n >= maxBatched && core.Droppable(ev.Kind):
	case n >= maxBacklog:
		p.stopLocked()
		p.mu.Unlock()
		p.fail(errBacklog)
		return
	default:
		p.batch = append(p.batch, ev)
	}
	if p.scheduled {
		p.mu.Unlock()
		return
	}
	p.scheduled = true
	p.mu.Unlock()
	if err := p.post(p.deliver); err != nil {
		p.mu.Lock()
		p.stopLocked()
		p.mu.Unlock()
		p.fail(err)
	}
}

// stopLocked refuses later events; the HUD is stopping.
func (p *eventPump) stopLocked() {
	p.failed = true
	clear(p.batch)
	p.batch = p.batch[:0]
}

// deliver applies the waiting batch on the UI thread.
func (p *eventPump) deliver() {
	p.mu.Lock()
	evs := p.batch
	p.batch, p.spare = p.spare[:0], nil
	p.scheduled = false
	p.mu.Unlock()
	for i := range evs {
		p.apply(evs[i])
		evs[i] = core.Event{}
	}
	p.mu.Lock()
	if p.spare == nil {
		p.spare = evs[:0]
	}
	p.mu.Unlock()
}
