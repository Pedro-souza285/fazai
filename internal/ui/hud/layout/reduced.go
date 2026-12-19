package layout

import "github.com/nathabonfim59/fazai/internal/ui/style"

// SetReduced switches reduced motion, which the pose holds for the whole HUD. Switching on
// ends a morph where it was heading, with a stage that fits it exactly, and lets a running
// fade finish from the opacity on screen within the reduced fade; it never lengthens one.
// Switching off moves nothing: the next morph springs again. Visibility never changes.
func (p *Pose) SetReduced(on bool) {
	if p.Reduced == on {
		return
	}
	p.Reduced = on
	if !on {
		return
	}
	p.W.Jump(p.W.Target)
	p.H.Jump(p.H.Target)
	p.restage()
	if !p.Opacity.Done() && p.Opacity.Dur-p.Opacity.Elapsed > style.Reduced.Duration {
		p.Opacity.Retarget(p.Opacity.To)
		p.Opacity.Dur = style.Reduced.Duration
	}
}
