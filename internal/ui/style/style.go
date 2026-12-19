// Package style is the single source for fazai's design tokens: layout metrics, radii, type
// scale, palette, state accents and motion specs. It is GTK-free on purpose — the model layer,
// tests and the stylesheet generator all consume the same named values, so a number lives in
// exactly one place. docs/design.md describes the intent; this package carries the values.
package style
