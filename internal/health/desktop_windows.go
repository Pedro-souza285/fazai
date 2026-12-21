package health

import "context"

// DesktopOptions configures DesktopProbe.
type DesktopOptions struct {
	// Capabilities reports whether synthetic input and screen capture can work in this session
	// (win32.ProbeCapabilities in production, passed by the caller). It never sends input and
	// keeps no pixels. nil fails both checks: the probe never picks a native check on its own.
	Capabilities func(ctx context.Context) (input, capture error)
}

// DesktopProbe is the Windows counterpart of WaylandProbe: fazai must run on the interactive
// desktop of a signed-in session, where SendInput reaches windows and the screen can be read.
// Both fail in a service session (session 0), on a locked workstation or on the secure desktop.
func DesktopProbe(o DesktopOptions) Probe {
	return Probe{Checks: []Check{Input, Capture}, Run: func(ctx context.Context) []Result {
		if o.Capabilities == nil {
			const detail = "no desktop capability check is configured"
			return []Result{
				{Check: Input, Required: true, Status: Failed, Summary: "Virtual input can't be checked", Detail: detail},
				{Check: Capture, Required: true, Status: Failed, Summary: "Screen capture can't be checked", Detail: detail},
			}
		}
		in, cp := o.Capabilities(ctx)
		return []Result{
			desktopResult(ctx, Input, in, "Windows accepts synthetic pointer and keyboard input",
				"Windows won't take synthetic input in this session",
				"Run fazai in your own signed-in desktop session, not as a service or in a disconnected remote session, and unlock it."),
			desktopResult(ctx, Capture, cp, "Windows allows screen capture",
				"The screen can't be captured",
				"Unlock the session and run fazai on the interactive desktop, not as a service."),
		}
	}}
}

func desktopResult(ctx context.Context, c Check, err error, okText, failText, fix string) Result {
	r := Result{Check: c, Required: true}
	switch {
	case err == nil && ctx.Err() == nil:
		r.Status, r.Summary = OK, okText
	case ctx.Err() != nil:
		r.Status, r.Summary = Failed, "The desktop didn't answer in time"
		r.Fix, r.Detail = "Check that your session isn't locked or frozen, then check again.", ctx.Err().Error()
	default:
		r.Status, r.Summary, r.Fix, r.Detail = Failed, failText, fix, err.Error()
	}
	return r
}

// platformA11yTitle names the A11y check on Windows.
const platformA11yTitle = "UI Automation"

// platformA11y is the accessibility check's text on Windows: UI Automation.
var platformA11y = a11yText{
	skipped: "UI Automation isn't checked in this build",
	ok:      "UI Automation reachable",
	missing: "UI Automation isn't available",
	late:    "UI Automation didn't answer in time",
	fix:     "Optional: fazai reads window text through UI Automation and works from screenshots without it.",
}
