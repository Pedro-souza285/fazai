//go:build darwin

// Package cocoa is the thin native side of fazai's macOS UI: Core Text, borderless panels, the
// menu bar item, global shortcuts and form controls, behind plain Go calls. It decides nothing.
// What is shown, when, and what a click means lives in internal/ui/winhud, where it is tested
// without AppKit.
//
// Everything but text, images, Signal, Stop, Uptime and Windows belongs to the process's main
// thread: call it there, before Run or from inside a Handler method. Those exceptions work from
// any goroutine. Failures come back as errors, never as Objective-C exceptions.
package cocoa

import "errors"

// ErrUnavailable is returned by every call in a build without cgo.
var ErrUnavailable = errors.New("cocoa: this build has no native macOS support (cgo is off)")

// FontSpec asks for the system font. Size is in points and Weight on the CSS scale.
type FontSpec struct {
	Size   float64
	Weight int
	Mono   bool
	Italic bool
	// Digits gives every digit the same width, for numbers that change in place.
	Digits bool
}

// fontWeights maps the CSS scale to NSFontWeight's published values.
var fontWeights = []struct {
	css    int
	native float64
}{{100, -0.8}, {200, -0.6}, {300, -0.4}, {400, 0}, {500, 0.23}, {600, 0.3}, {700, 0.4}, {800, 0.56}, {900, 0.62}}

// nativeWeight is w on NSFontWeight's scale, interpolated between the named weights.
func nativeWeight(w int) float64 {
	first, last := fontWeights[0], fontWeights[len(fontWeights)-1]
	switch {
	case w <= first.css:
		return first.native
	case w >= last.css:
		return last.native
	}
	for i, hi := range fontWeights {
		if w <= hi.css {
			lo := fontWeights[i-1]
			return lo.native + (hi.native-lo.native)*float64(w-lo.css)/float64(hi.css-lo.css)
		}
	}
	return last.native
}
