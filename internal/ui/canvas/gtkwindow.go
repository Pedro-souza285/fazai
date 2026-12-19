package canvas

import (
	"github.com/nathabonfim59/fazai/internal/ui/capture"
)

// surface is the GTK side of one canvas window, see gtkSurface.
type surface interface {
	// setMapped shows or hides the window; GTK realizes and maps a shown window at once.
	setMapped(on bool)
	visible() bool
	// clearInput gives the realized surface an empty input region.
	clearInput()
	// addTick calls fn on every frame-clock tick with the frame time in microseconds.
	addTick(fn func(micros int64)) (remove func())
	queueDraw()
	// destroy disconnects every signal handler and destroys the window.
	destroy()
}

// canvasWindow is the set's window: a hidden, pinned, click-through surface that maps only
// through the capture coordinator. It registers before it can ever map, so a show requested
// during a capture stays unmapped until the last capture releases it. Every method and
// signal handler runs on the GTK main thread.
type canvasWindow struct {
	s       surface
	reg     *capture.Surface
	tick    func(micros int64)
	mapHook func() // the set's map hook
	mapped  bool   // between the map and unmap signals
	ticking bool
	untick  func()
	dead    bool
}

var _ window = (*canvasWindow)(nil)

// newCanvasWindow registers s with coord. On failure s is destroyed: nothing is left behind.
func newCanvasWindow(s surface, coord *capture.Coordinator, h hooks) (*canvasWindow, error) {
	w := &canvasWindow{s: s, tick: h.tick, mapHook: h.mapped}
	reg, err := coord.RegisterSurface(w.apply)
	if err != nil {
		s.destroy()
		return nil, err
	}
	w.reg = reg
	return w, nil
}

// apply is the coordinator's visibility callback.
func (w *canvasWindow) apply(on bool) {
	if w.dead || on == w.s.visible() {
		return
	}
	w.s.setMapped(on)
}

func (w *canvasWindow) setVisible(on bool) {
	if !w.dead {
		w.reg.SetVisible(on)
	}
}

func (w *canvasWindow) setTicking(on bool) {
	w.ticking = on
	w.syncTick()
}

func (w *canvasWindow) queueDraw() {
	if !w.dead {
		w.s.queueDraw()
	}
}

// destroy unregisters from the coordinator first, so no later hide or restore reaches the
// window. It is idempotent.
func (w *canvasWindow) destroy() {
	if w.dead {
		return
	}
	w.dead = true
	w.reg.Unregister()
	w.syncTick()
	w.s.destroy()
}

// onRealize gives each new GdkSurface its empty input region before its first map. The
// region is wl_surface state that survives unmap and remap, so it is set once per surface:
// setting it again marks it dirty, which makes GDK commit an empty frame it never paints.
func (w *canvasWindow) onRealize() {
	if !w.dead {
		w.s.clearInput()
	}
}

// onMap resumes ticks and reports the map: a newly mapped layer surface stacks above every
// surface already on its layer, the HUD included.
func (w *canvasWindow) onMap() {
	if w.dead {
		return
	}
	w.mapped = true
	w.syncTick()
	w.mapHook()
}

func (w *canvasWindow) onUnmap() {
	w.mapped = false
	w.syncTick()
}

// syncTick keeps a tick callback exactly while the window is alive, mapped and ticking.
func (w *canvasWindow) syncTick() {
	want := w.ticking && w.mapped && !w.dead
	switch {
	case want && w.untick == nil:
		w.untick = w.s.addTick(w.tick)
	case !want && w.untick != nil:
		w.untick()
		w.untick = nil
	}
}
