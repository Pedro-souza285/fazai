// Package copybook is the single lookup point for user-facing UI copy. A Key is a typed
// string constant whose value is the English text, so copy lives next to its name and every
// key renders by construction — no table lookup can blank a missing entry. Text is the lookup
// boundary: call sites use Text(k), and a future locale changes only its internals.
// Copy rules follow docs/design.md: sentence case, no exclamation marks, "…" as one character.
//
// Backend text — step titles, approval details, notice and error text, user requests and
// replies — is never looked up here; it arrives already phrased and is shown literally.
package copybook

import "fmt"

// Key names a user-facing string; its value is the English copy. Each surface file declares
// its own constants (hud.go now, one file per window page later) without editing shared code.
type Key string

// Text returns the copy for k. English-only for now, so it is the constant's own value; this
// is the one place a future locale table hooks in, with the constant as its fallback.
func Text(k Key) string { return string(k) }

// Count formats, private to this file: StepN and Steps are the boundary a locale reimplements.
const (
	stepOrdinal = "Step %d"
	stepOne     = "%d step"
	stepOther   = "%d steps"
)

// StepN returns the step counter label, e.g. "Step 3".
func StepN(n int) string {
	return fmt.Sprintf(stepOrdinal, n)
}

// Steps returns a count of steps with a singular form for one, e.g. "1 step", "3 steps".
func Steps(n int) string {
	f := stepOther
	if n == 1 {
		f = stepOne
	}
	return fmt.Sprintf(f, n)
}
