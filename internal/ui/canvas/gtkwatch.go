package canvas

// monitorSource is one monitor's signals.
type monitorSource interface {
	// subscribe connects now to the monitor's invalidation and later to its geometry,
	// scale and name notifications, and returns what drops them.
	subscribe(now, later func()) (unsubscribe func())
}

// watchItem is a monitor in the display's list, whether its metrics are complete or not:
// an incomplete one is watched until it becomes usable.
type watchItem struct {
	id  uintptr // the GObject address, see monitor.id
	src monitorSource
}

// scheduler runs fn once on a later main-loop iteration; cancel drops it while pending.
type scheduler func(fn func()) (cancel func())

// monitorWatch keeps one subscription per monitor object and turns its signals into
// change reports. Removal (invalidate, and the list's items-changed, which the platform
// routes to now) reports at once, so a pinned window never outlives its monitor by a
// frame. Property notifications come in bursts as GDK applies an output's new state one
// property at a time; they are coalesced into one idle report so the renderer never sees
// half-applied metrics. The id is the GObject's address and the platform holds a reference
// to every tracked monitor, so an id cannot name a different object while subscribed;
// a monitor that leaves and returns is subscribed afresh.
type monitorWatch struct {
	idle    scheduler
	changed func() // nil until started
	subs    map[uintptr]func()
	cancel  func() // the pending coalesced report, nil when none
	closed  bool
}

func newMonitorWatch(idle scheduler) *monitorWatch {
	return &monitorWatch{idle: idle, subs: make(map[uintptr]func())}
}

// sync subscribes monitors seen for the first time and drops those that left.
func (w *monitorWatch) sync(cur []watchItem) {
	if w.closed {
		return
	}
	present := make(map[uintptr]bool, len(cur))
	for _, it := range cur {
		present[it.id] = true
		if w.subs[it.id] == nil {
			w.subs[it.id] = it.src.subscribe(w.now, w.later)
		}
	}
	for id, unsubscribe := range w.subs {
		if !present[id] {
			unsubscribe()
			delete(w.subs, id)
		}
	}
}

// start begins reporting to changed.
func (w *monitorWatch) start(changed func()) { w.changed = changed }

// now reports a change at once; a pending coalesced report is redundant after it.
func (w *monitorWatch) now() {
	if w.closed || w.changed == nil {
		return
	}
	w.drop()
	w.changed()
}

// later reports a change on the next idle, once per burst.
func (w *monitorWatch) later() {
	if w.closed || w.changed == nil || w.cancel != nil {
		return
	}
	w.cancel = w.idle(func() {
		w.cancel = nil
		if !w.closed {
			w.changed()
		}
	})
}

func (w *monitorWatch) drop() {
	if w.cancel != nil {
		w.cancel()
		w.cancel = nil
	}
}

// close drops every subscription and the pending report. It is idempotent.
func (w *monitorWatch) close() {
	if w.closed {
		return
	}
	w.closed = true
	w.drop()
	for _, unsubscribe := range w.subs {
		unsubscribe()
	}
	w.subs = nil
}
