package setup

import "github.com/nathabonfim59/fazai/internal/ui/copybook"

// markKind is the shape a check row's mark draws. The shape alone tells the states apart,
// so no hue is needed and the page keeps its single accent.
type markKind int

const (
	markOK       markKind = iota // a check
	markFailed                   // a required check fails: a circled cross
	markOptional                 // the optional check fails: a dash
)

// rowView is one check row as the page draws it: resolved copy only, no keys.
type rowView struct {
	title    string
	detail   string // the backend's text, verbatim; "" hides the detail line
	mark     markKind
	markName string // the mark's accessible name
	optional bool   // shows the optional tag
}

// pageView is everything on the page that follows the health report. It is comparable, so
// the page redraws only when an event actually changes what it shows.
type pageView struct {
	summary    string
	rows       [numChecks]rowView
	compositor string // "" hides the note
	doctor     string // "" hides the note
}

// present resolves a View into the page's copy. A healthy report says so once in the
// summary instead of repeating a status on every row; a failing row shows its own text.
func present(v View) pageView {
	p := pageView{
		summary:    copybook.Text(copybook.SetupHealthy),
		compositor: text(v.CompositorNote),
		doctor:     text(v.DoctorNote),
	}
	if !v.Healthy {
		p.summary = copybook.SetupProblems(v.Problems)
	}
	for i, r := range v.Rows {
		rv := rowView{
			title:    copybook.Text(r.Title),
			detail:   r.Detail,
			mark:     markOK,
			markName: copybook.Text(copybook.SetupMarkOK),
			optional: r.Optional,
		}
		if !r.OK {
			rv.mark = markFailed
			if r.Optional {
				rv.mark = markOptional
			}
			rv.markName = copybook.Text(copybook.SetupMarkFailed)
		}
		p.rows[i] = rv
	}
	return p
}

// text resolves an optional key: the zero key stays "".
func text(k copybook.Key) string {
	if k == "" {
		return ""
	}
	return copybook.Text(k)
}
