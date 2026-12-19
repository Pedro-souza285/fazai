//go:build linux

package wayland

import (
	"context"
	"fmt"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/wl/wire"
)

// probeTimeout bounds one capability probe when the caller's context has no deadline.
const probeTimeout = 5 * time.Second

// ProbeCapabilities reports whether the compositor advertises what input and capture need. It only
// reads the registry: nothing is bound, no virtual device is created and no pixels are captured, so
// it is safe to run from `fazai doctor` and from setup rechecks while the user works.
//
// input and capture are nil when available. When the compositor cannot be reached at all both carry
// that error, since neither can work. Otherwise input is ErrInputUnavailable and capture wraps
// desktop.ErrUnsupported when the matching protocols are missing.
func ProbeCapabilities(ctx context.Context) (input, capture error) {
	conn, err := wire.Dial(ctx)
	if err != nil {
		return err, err
	}
	defer func() { _ = conn.Close() }()
	release := guardConn(ctx, conn, probeTimeout)
	defer release()

	_, globals, err := registryGlobals(conn)
	if err != nil {
		return err, err
	}
	have := make(map[string]bool, len(globals))
	for _, g := range globals {
		have[g.iface] = true
	}
	if !have["wl_seat"] || !have["zwlr_virtual_pointer_manager_v1"] || !have["zwp_virtual_keyboard_manager_v1"] {
		input = ErrInputUnavailable
	}
	if !have["wl_output"] || !have["wl_shm"] || !have["zwlr_screencopy_manager_v1"] {
		capture = fmt.Errorf("%w: compositor has no output, shared memory, or screencopy protocol", desktop.ErrUnsupported)
	}
	return input, capture
}
