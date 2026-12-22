package winhud

import "errors"

// errWindowTakesInput is why the settings window refuses pass-through: a transparent window
// would still hold the keyboard.
var errWindowTakesInput = errors.New("winhud: the settings window cannot let input through")

// pointerHeld reports a pointer guard held, being acquired or owed a restoration: the time
// fazai may be injecting clicks and keys. Any goroutine.
func (o *overlay) pointerHeld() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	g := &o.guards[guardPointer]
	return g.active > 0 || g.owed
}
