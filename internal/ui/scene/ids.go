// Package scene is the GTK-free model behind fazai's click-through overlay: annotations and click
// pulses in desktop logical coordinates, turned into per-output draw lists and per-frame ring
// samples. It owns geometry and timing only; painting, GDK monitors and the main-loop queue belong
// to the canvas and overlay packages.
//
// Threading: IDs is safe from any goroutine. Model is not; the UI calls it from the GTK main
// thread, so a Model never needs a lock and a draw pass never sees a half-updated scene.
package scene

import (
	"strconv"
	"sync/atomic"
)

// IDs hands out annotation ids. core.Overlay.Annotate must return an id before the GTK queue has
// run, so the id is allocated here on the caller's goroutine and the annotation is then dispatched
// to the Model under that id. It is separate from Model so allocation never touches scene state.
type IDs struct{ n atomic.Uint64 }

// Next returns an id never returned before by this IDs.
func (i *IDs) Next() string { return "ann-" + strconv.FormatUint(i.n.Add(1), 10) }
