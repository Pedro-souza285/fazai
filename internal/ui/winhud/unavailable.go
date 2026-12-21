package winhud

import (
	"context"
	"fmt"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
)

// unavailableOverlay stands in when the overlay could not be made. It draws nothing and fails
// every guard without running its function: a capture or click with the HUD unprotected is
// never better than no capture or click.
type unavailableOverlay struct{ err error }

var _ core.Overlay = unavailableOverlay{}

func (unavailableOverlay) Annotate(core.Annotation) string { return "" }
func (unavailableOverlay) ClearAnnotations(string)         {}
func (unavailableOverlay) Pulse(desktop.Point, core.PulseKind) {
}

func (u unavailableOverlay) HideForCapture(context.Context, func() error) error {
	return fmt.Errorf("winhud: the HUD can't hide for a capture: %w", u.err)
}

func (u unavailableOverlay) PassThrough(context.Context, func() error) error {
	return fmt.Errorf("winhud: the HUD can't let the pointer through: %w", u.err)
}
