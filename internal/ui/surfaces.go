package ui

import (
	"context"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
)

// surfaceOverlay implements core.Overlay for the GTK daemon host.
// It is created in NewApp so App.Overlay returns one stable instance before Run.
// Drawing methods are reserved until B-M2; HideForCapture delegates to capture.Coordinator.
type surfaceOverlay struct {
	coord   *capture.Coordinator
	initErr error
}

var _ core.Overlay = (*surfaceOverlay)(nil)

func newSurfaceOverlay(dispatch capture.Dispatch, syncFn capture.Sync) *surfaceOverlay {
	coord, err := capture.New(dispatch, syncFn)
	return &surfaceOverlay{coord: coord, initErr: err}
}

func (s *surfaceOverlay) Err() error { return s.initErr }

func (s *surfaceOverlay) Coordinator() *capture.Coordinator { return s.coord }

func (s *surfaceOverlay) Close() {
	if s.coord != nil {
		s.coord.Close()
	}
}

// Annotate is reserved until B-M2 (click-through overlay rendering).
func (s *surfaceOverlay) Annotate(core.Annotation) string { return "" }

// ClearAnnotations is reserved until B-M2 (click-through overlay rendering).
func (s *surfaceOverlay) ClearAnnotations(string) {}

// Pulse is reserved until B-M2 (click-through overlay rendering).
func (s *surfaceOverlay) Pulse(desktop.Point, core.PulseKind) {}

// HideForCapture hides every registered fazai surface, waits for the compositor
// roundtrip, runs fn on the caller goroutine, and restores surfaces on release.
func (s *surfaceOverlay) HideForCapture(ctx context.Context, fn func() error) error {
	if s.initErr != nil {
		return s.initErr
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.coord.HideForCapture(ctx, fn)
}
