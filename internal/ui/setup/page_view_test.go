package setup

import (
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

func viewOf(h core.Health) pageView { return present(NewModel(core.Status{Health: h}).View()) }

// TestPresentHealthy: a healthy report is said once, in the summary; rows carry only their
// title and a check mark, never a status word or a note.
func TestPresentHealthy(t *testing.T) {
	v := viewOf(core.Health{})
	if v.summary != copybook.Text(copybook.SetupHealthy) {
		t.Errorf("summary %q, want %q", v.summary, copybook.Text(copybook.SetupHealthy))
	}
	if v.compositor != "" || v.doctor != "" {
		t.Errorf("notes %q, %q on a healthy report; want none", v.compositor, v.doctor)
	}
	titles := []copybook.Key{copybook.SetupCheckClaude, copybook.SetupCheckHex, copybook.SetupCheckTakeover,
		copybook.SetupCheckInput, copybook.SetupCheckCapture, copybook.SetupCheckA11y}
	for i, r := range v.rows {
		want := rowView{
			title:    copybook.Text(titles[i]),
			mark:     markOK,
			markName: copybook.Text(copybook.SetupMarkOK),
			optional: i == int(CheckA11y),
		}
		if r != want {
			t.Errorf("row %d = %+v, want %+v", i, r, want)
		}
	}
}

// TestPresentFailures: a required failure is a circled cross with its text verbatim and
// counts in the summary; the optional failure is a dash that still shows its reason but
// leaves the summary healthy.
func TestPresentFailures(t *testing.T) {
	hex := "Hex isn't running. <b>Start Hex</b> & check again."
	a11y := "accessibility bus unavailable"
	v := viewOf(core.Health{Hex: hex, Capture: "compositor has no screencopy", A11y: a11y})
	if want := copybook.SetupProblems(2); v.summary != want {
		t.Errorf("summary %q, want %q", v.summary, want)
	}
	if v.compositor != copybook.Text(copybook.SetupCompositorNote) || v.doctor != copybook.Text(copybook.SetupDoctorNote) {
		t.Errorf("notes %q, %q; want the compositor and doctor notes", v.compositor, v.doctor)
	}
	hr := v.rows[CheckHex]
	if hr.mark != markFailed || hr.detail != hex || hr.markName != copybook.Text(copybook.SetupMarkFailed) || hr.optional {
		t.Errorf("hex row = %+v, want a failed mark with the text verbatim", hr)
	}
	ar := v.rows[CheckA11y]
	if ar.mark != markOptional || ar.detail != a11y || ar.markName != copybook.Text(copybook.SetupMarkFailed) || !ar.optional {
		t.Errorf("accessibility row = %+v, want an optional mark with its reason", ar)
	}
	if r := v.rows[CheckClaude]; r.mark != markOK || r.detail != "" {
		t.Errorf("claude row = %+v, want OK", r)
	}

	only := viewOf(core.Health{A11y: a11y})
	if only.summary != copybook.Text(copybook.SetupHealthy) {
		t.Errorf("optional failure alone: summary %q, want healthy", only.summary)
	}
	if only.rows[CheckA11y].detail != a11y || only.doctor == "" || only.compositor != "" {
		t.Errorf("optional failure alone: row %+v doctor %q compositor %q; want the reason and the doctor note only",
			only.rows[CheckA11y], only.doctor, only.compositor)
	}
}

// TestPresentChanges: the page skips a redraw only when nothing it shows changed.
func TestPresentChanges(t *testing.T) {
	a := viewOf(core.Health{Hex: "Hex isn't running"})
	if a != viewOf(core.Health{Hex: "Hex isn't running"}) {
		t.Error("the same report presents differently")
	}
	if a == viewOf(core.Health{Hex: "Hex isn't running."}) {
		t.Error("a changed fix presents the same: the page would keep the old text")
	}
	if a == viewOf(core.Health{}) {
		t.Error("recovery presents the same: the page would keep the failure")
	}
}

// TestPageCopy pins the page's own keys to their English copy and the design rules.
func TestPageCopy(t *testing.T) {
	for k, want := range map[copybook.Key]string{
		copybook.SetupHeadline:   "Setup",
		copybook.SetupOptional:   "Optional",
		copybook.SetupMarkOK:     "Working",
		copybook.SetupMarkFailed: "Not working",
	} {
		s := copybook.Text(k)
		if s != want {
			t.Errorf("Text(%q) = %q, want %q", k, s, want)
		}
		if strings.ContainsAny(s, "!\n\t") || strings.Contains(s, "..") || s != strings.TrimSpace(s) {
			t.Errorf("Text(%q) = %q breaks the copy rules", k, s)
		}
	}
}
