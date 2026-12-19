// Package canvas owns the annotation overlay's windows: one transparent, click-through
// layer-shell surface per monitor, created on demand, pinned to its monitor and kept in step
// with the monitor list. It decides nothing about what is drawn: the renderer supplies a
// paint callback and tells the set which outputs are visible, animating and dirty.
//
// This file is the reconciler: monitor identity and keys, hotplug diffing, lazy window
// creation, visibility intent and tick intent. It imports neither GTK nor the capture
// coordinator; both live behind the platform and window interfaces, whose GTK adapter is a
// separate file. Every method and callback runs on the GTK main thread.
package canvas

import (
	"errors"
	"fmt"
	"sort"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

var (
	// ErrClosed reports a call on a closed set.
	ErrClosed = errors.New("canvas: closed")
	// ErrUnknownOutput reports a key that names no current output.
	ErrUnknownOutput = errors.New("canvas: unknown output")
)

// Callbacks connect the set to its renderer. All are optional.
type Callbacks struct {
	// Tick runs once per frame of an output whose ticking was switched on with SetTicking,
	// with the frame clock time in microseconds. The canvas is queued for redraw after it.
	Tick func(out desktop.Output, frameMicros int64)
	// Changed reports the outputs after a monitor was added or removed, or one's geometry or
	// scale changed. The slice is sorted by Y, X, then name and is the caller's to keep. It
	// is never called from the constructor or after Close.
	Changed func(outs []desktop.Output)
	// Mapped runs each time an output's canvas maps, which stacks it above every surface
	// already on the overlay layer: its first show, after a capture and after a hide. It may
	// run several times in one main-loop iteration, as when a capture restores every canvas.
	Mapped func(out desktop.Output)
}

// monitor is one monitor as the platform sees it.
type monitor struct {
	id   uintptr // identity of the monitor object (its GObject address); stable while it lives
	base string  // preferred key, see baseKey
	out  desktop.Output
}

// hooks are what a platform window calls back into.
type hooks struct {
	// output is the output as last reported, for the paint callback.
	output func() desktop.Output
	// tick is one frame of a ticking window.
	tick func(frameMicros int64)
	// mapped runs after the window mapped.
	mapped func()
}

// window is one pinned, click-through canvas surface. A real window registers with the
// capture coordinator in newWindow, before it can ever map; setVisible records intent and
// the coordinator decides whether the surface is mapped (not during a capture); destroy
// unregisters and must make later coordinator callbacks harmless.
type window interface {
	setVisible(on bool)
	setTicking(on bool)
	queueDraw()
	destroy()
}

// platform is the GTK side of the set.
type platform interface {
	// monitors lists the valid monitors in the platform's order.
	monitors() []monitor
	// watch calls changed on the main thread whenever the monitor list or a monitor's
	// geometry or scale may have changed. The returned stop drops every subscription.
	watch(changed func()) (stop func())
	// newWindow builds a hidden window pinned to m. A failure leaves nothing behind. The
	// platform finds its own monitor object by m.id; the reconciler holds no GDK handle.
	newWindow(m monitor, h hooks) (window, error)
}

type entry struct {
	key     string
	mon     monitor
	out     desktop.Output // Name is the key
	win     window         // nil until the output is first shown
	ticking bool
	dead    bool
}

// Set manages the canvases of every monitor.
type Set struct {
	p      platform
	cb     Callbacks
	stop   func()
	closed bool

	keys map[uintptr]string // monitor id → key, kept while the monitor lives
	ents map[string]*entry
}

// newSet takes the initial monitor snapshot without calling Changed, then subscribes.
func newSet(p platform, cb Callbacks) *Set {
	s := &Set{
		p:    p,
		cb:   cb,
		keys: make(map[uintptr]string),
		ents: make(map[string]*entry),
	}
	s.reconcile(false)
	s.stop = p.watch(s.refresh)
	return s
}

// Outputs returns the current outputs sorted by Y, X, then name. Name is the output's key
// for every other method; it is opaque, unique and stable while the monitor stays attached.
func (s *Set) Outputs() []desktop.Output {
	outs := make([]desktop.Output, 0, len(s.ents))
	for _, e := range s.ents {
		outs = append(outs, e.out)
	}
	sort.Slice(outs, func(i, j int) bool {
		a, b := outs[i], outs[j]
		switch {
		case a.Logical.Y != b.Logical.Y:
			return a.Logical.Y < b.Logical.Y
		case a.Logical.X != b.Logical.X:
			return a.Logical.X < b.Logical.X
		}
		return a.Name < b.Name
	})
	return outs
}

// keyOf returns the key of the live monitor whose object is id. A monitor that left, and
// every monitor after Close, has none.
func (s *Set) keyOf(id uintptr) (string, bool) {
	key, ok := s.keys[id]
	return key, ok
}

// SetVisible records whether the output's canvas should be on screen. The window is built
// on the first true; hiding never builds one. A canvas wanted during a capture stays
// unmapped until the capture ends (the window's concern). Turning an output off for a key
// that is gone is not an error. A monitor that leaves forgets its intent.
func (s *Set) SetVisible(key string, on bool) error {
	if s.closed {
		return ErrClosed
	}
	e := s.ents[key]
	if e == nil {
		if on {
			return fmt.Errorf("%w: %q", ErrUnknownOutput, key)
		}
		return nil
	}
	if on && e.win == nil {
		if err := s.open(e); err != nil {
			return err
		}
	}
	if e.win != nil {
		e.win.setVisible(on)
	}
	return nil
}

// QueueDraw asks for one repaint of the output. It does nothing for an unknown output or
// one that was never shown.
func (s *Set) QueueDraw(key string) {
	if e := s.ents[key]; e != nil && e.win != nil && !s.closed {
		e.win.queueDraw()
	}
}

// SetTicking starts or stops the output's frame-clock ticks. Ticks only run while the
// window is mapped, resume after a remap and never exist for a canvas that is not
// animating: the renderer switches them off when its scene is static. It does nothing for
// an unknown output.
func (s *Set) SetTicking(key string, on bool) {
	e := s.ents[key]
	if e == nil || s.closed {
		return
	}
	e.ticking = on
	if e.win != nil {
		e.win.setTicking(on)
	}
}

// Close drops the monitor subscriptions and destroys every window. It is idempotent.
func (s *Set) Close() {
	if s.closed {
		return
	}
	s.closed = true
	if s.stop != nil {
		s.stop()
	}
	for _, e := range s.ents {
		discard(e)
	}
	s.ents = nil
	s.keys = nil
}

func (s *Set) refresh() {
	if s.closed {
		return
	}
	s.reconcile(true)
}

// reconcile diffs the platform's monitors against the set and applies adds, removals and
// updates. emit reports a change to the renderer afterwards.
func (s *Set) reconcile(emit bool) {
	cur := s.p.monitors()
	present := make(map[uintptr]bool, len(cur))
	for _, m := range cur {
		present[m.id] = true
	}

	changed := false
	for id, key := range s.keys {
		if present[id] {
			continue
		}
		discard(s.ents[key])
		delete(s.ents, key)
		delete(s.keys, id)
		changed = true
	}

	for _, m := range cur {
		key, known := s.keys[m.id]
		if !known {
			key = uniqueKey(m.base, func(k string) bool { return s.ents[k] != nil })
			s.keys[m.id] = key
			out := m.out
			out.Name = key
			s.ents[key] = &entry{key: key, mon: m, out: out}
			changed = true
			continue
		}
		e := s.ents[key]
		out := m.out
		out.Name = key
		e.mon = m
		if out != e.out {
			e.out = out
			changed = true
			if e.win != nil {
				e.win.queueDraw()
			}
		}
	}

	if changed && emit && s.cb.Changed != nil {
		s.cb.Changed(s.Outputs())
	}
}

// open builds the output's window. The tick hook only passes a frame on while the output is
// alive, has its window and wants ticks: a frame queued before ticking was switched off, or
// before the monitor left, must not reach the renderer. The renderer's callback may close
// the set or drop the output, so liveness is checked again before the redraw.
func (s *Set) open(e *entry) error {
	w, err := s.p.newWindow(e.mon, hooks{
		output: func() desktop.Output { return e.out },
		tick: func(micros int64) {
			if e.dead || s.closed || e.win == nil || !e.ticking {
				return
			}
			if s.cb.Tick != nil {
				s.cb.Tick(e.out, micros)
			}
			if !e.dead && !s.closed {
				e.win.queueDraw()
			}
		},
		mapped: func() {
			if !e.dead && !s.closed && s.cb.Mapped != nil {
				s.cb.Mapped(e.out)
			}
		},
	})
	if err != nil {
		return fmt.Errorf("canvas: window for %s: %w", e.key, err)
	}
	e.win = w
	if e.ticking {
		w.setTicking(true)
	}
	return nil
}

// discard destroys an output's window. The entry stays valid for stale callbacks, which see
// dead.
func discard(e *entry) {
	if e == nil || e.dead {
		return
	}
	e.dead = true
	if e.win != nil {
		e.win.destroy()
	}
}
