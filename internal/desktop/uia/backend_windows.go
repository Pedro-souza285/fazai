package uia

import (
	"context"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/win32"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

// Config tunes a Backend.
type Config struct {
	// Windows supplies the focused window and the windows of a process (win32.Windows).
	Windows desktop.Windows
	// Timeout bounds one snapshot (default 8 s); OpTimeout one Do or SetText (default 10 s).
	Timeout   time.Duration
	OpTimeout time.Duration
}

// Backend implements desktop.A11y with UI Automation. Every COM call runs on one worker thread in
// the multithreaded apartment, one request at a time. It is safe for concurrent use.
type Backend struct {
	e *engine[winsys.Object]
}

var _ desktop.A11y = (*Backend)(nil)

// New returns a Backend. UI Automation starts on first use; Close stops it.
func New(cfg Config) *Backend {
	return &Backend{e: newEngine[winsys.Object](cfg.Windows, win32.Handle, openAutomation, cfg.Timeout, cfg.OpTimeout)}
}

// Snapshot reads the pruned tree of the focused window (q.PID 0) or of a window of q.PID.
func (b *Backend) Snapshot(ctx context.Context, q desktop.A11yQuery) (desktop.A11ySnapshot, error) {
	return b.e.Snapshot(ctx, q)
}

// Do performs an action the node advertised, or "focus" on a focusable node.
func (b *Backend) Do(ctx context.Context, snapshotID string, ref int, action string) error {
	return b.e.Do(ctx, snapshotID, ref, action)
}

// SetText replaces an editable node's value through its Value pattern.
func (b *Backend) SetText(ctx context.Context, snapshotID string, ref int, text string) error {
	return b.e.SetText(ctx, snapshotID, ref, text)
}

// Ping starts UI Automation if needed and reads the desktop's root element, for fazai doctor.
func (b *Backend) Ping(ctx context.Context) error { return b.e.Ping(ctx) }

// Close releases every element and UI Automation, and ends the worker thread.
func (b *Backend) Close() error { return b.e.Close() }
