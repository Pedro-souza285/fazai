package capture

// Surface is a registered visibility participant. Register surfaces before showing them.
type Surface struct {
	coordinator *Coordinator
}

type surfaceState struct {
	setVisible func(bool)
	intended   bool

	// Pointer pass-through participation, see pointer.go: the handler, a
	// restore debt from a suppress push that no restore push covered yet,
	// and the in-flight applies whose dones have not arrived.
	pointer   PointerHandler
	ptrPushed bool
	ptrSlots  []*ptrSlot
}

// RegisterSurface registers a required visibility callback with initially hidden intent.
// It must be called on the UI main thread before the surface is first shown.
func (c *Coordinator) RegisterSurface(setVisible func(bool)) (*Surface, error) {
	if setVisible == nil {
		return nil, ErrNilSetter
	}
	surface := &Surface{coordinator: c}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, ErrShutdown
	}
	c.surfaces[surface] = &surfaceState{setVisible: setVisible}
	return surface, nil
}

// SetVisible records the latest intended visibility and applies it on the UI main loop.
// Requests to show a surface are suppressed until the last capture releases it.
func (s *Surface) SetVisible(visible bool) {
	if s == nil || s.coordinator == nil {
		return
	}
	c := s.coordinator
	c.mu.Lock()
	state, ok := c.surfaces[s]
	if ok {
		state.intended = visible
	}
	c.mu.Unlock()
	if ok {
		c.dispatch(func() { c.apply(s) })
	}
}

// Unregister removes the surface from future hide and restore batches. It is idempotent
// and must be called on the UI main thread while the surface is being torn down.
// Outstanding pass-through applies are consumed as if acknowledged: a dead
// participant cannot hold a session open, and its late dones become no-ops.
func (s *Surface) Unregister() {
	if s == nil || s.coordinator == nil {
		return
	}
	c := s.coordinator
	c.mu.Lock()
	if state, ok := c.surfaces[s]; ok {
		for _, slot := range append([]*ptrSlot(nil), state.ptrSlots...) {
			c.consumeSlotLocked(state, slot, nil)
		}
	}
	delete(c.surfaces, s)
	c.mu.Unlock()
}

func (c *Coordinator) apply(surface *Surface) {
	c.mu.Lock()
	state, ok := c.surfaces[surface]
	if !ok || c.closed {
		c.mu.Unlock()
		return
	}
	visible := state.intended && c.active == 0
	setVisible := state.setVisible
	c.mu.Unlock()
	setVisible(visible)
}
