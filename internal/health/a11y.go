package health

import "context"

// a11yText is what the accessibility check says on one platform: the AT-SPI bus on Linux, UI
// Automation on Windows. The check logic is the same everywhere.
type a11yText struct {
	skipped, ok, missing, late, fix string
}

// A11yProbe checks that the platform's accessibility service can be reached: the AT-SPI bus on
// Linux, UI Automation on Windows. dial connects (and closes) through the platform's backend; nil
// reports the check as skipped. The feature is optional: without it fazai works from screenshots
// alone.
func A11yProbe(dial func(ctx context.Context) error) Probe {
	return a11yProbe(dial, platformA11y)
}

func a11yProbe(dial func(ctx context.Context) error, txt a11yText) Probe {
	return Probe{Checks: []Check{A11y}, Run: func(ctx context.Context) []Result {
		r := Result{Check: A11y}
		switch {
		case dial == nil:
			r.Status, r.Summary = Skipped, txt.skipped
		default:
			if err := dial(ctx); err != nil {
				r.Status, r.Summary = Failed, txt.missing
				r.Fix = txt.fix
				r.Detail = err.Error()
				if ctx.Err() != nil {
					r.Summary = txt.late
				}
			} else {
				r.Status, r.Summary = OK, txt.ok
			}
		}
		return []Result{r}
	}}
}
