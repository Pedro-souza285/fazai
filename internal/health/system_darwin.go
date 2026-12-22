package health

// platformA11yTitle names the A11y check on macOS.
const platformA11yTitle = "Accessibility"

// platformA11y is the accessibility check's text on macOS: the Accessibility permission.
var platformA11y = a11yText{
	skipped: "Accessibility isn't checked in this build",
	ok:      "Accessibility allowed",
	missing: "Accessibility isn't available",
	late:    "Accessibility didn't answer in time",
	fix:     "Optional: fazai reads window text through Accessibility and works from screenshots without it.",
}
