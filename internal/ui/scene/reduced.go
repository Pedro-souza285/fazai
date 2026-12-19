package scene

import (
	"time"

	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// SetReduced switches reduced motion for the rings. A pulse started while it is on is still: it
// keeps PulseRadius and full alpha until a plain closing fade of the reduced-motion token.
// Switching on also stills the radius of rings already in flight, from their next sample; they
// keep their own fade, so none brightens. Switching off leaves rings on screen as they are, so
// none shrinks back; only pulses started afterwards grow again. Lifetimes, deadlines and the
// draw lists do not change, so the caller needs no reconcile and a frame no setting lookup.
func (m *Model) SetReduced(on bool) {
	m.reduced = on
	if !on {
		return
	}
	for i := range m.pulses {
		m.pulses[i].still = true
	}
	for _, rs := range m.rings {
		for i := range rs {
			rs[i].still = true
		}
	}
}

// envelope is a ring's radius and alpha el into its PulseDuration.
func envelope(el time.Duration, still, hold bool) (radius, alpha float64) {
	inv := 1 - float64(el)/float64(PulseDuration)
	radius, alpha = PulseRadius*(1-inv*inv*inv), inv // ease-out cubic, linear fade
	if still {
		radius = PulseRadius
	}
	if hold {
		// Full until the last style.Reduced.Duration, then linear to 0 at the end.
		alpha = min(1, float64(PulseDuration-el)/float64(style.Reduced.Duration))
	}
	return radius, alpha
}
