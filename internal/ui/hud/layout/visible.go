package layout

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// VisibleCommand and VisibleProse return an approval's text with every character that draws
// nothing, or that reorders its neighbors, replaced by U+FFFD. The user must be able to see that
// a command holds more than it shows before allowing it. The step itself keeps the original text.

// VisibleCommand is for text that runs or is typed exactly as written: only line feeds and tabs
// keep their meaning.
func VisibleCommand(s string) string {
	return replaceHidden(s, func(r rune) bool { return r == '\n' || r == '\t' })
}

// VisibleProse is for titles and explanations, where joiners and variation selectors are part of
// ordinary emoji.
func VisibleProse(s string) string {
	return replaceHidden(s, func(r rune) bool {
		return r == '\n' || r == '\t' || r == '\u200d' || unicode.Is(unicode.Variation_Selector, r)
	})
}

func replaceHidden(s string, keep func(rune) bool) string {
	s = strings.ToValidUTF8(s, string(utf8.RuneError))
	return strings.Map(func(r rune) rune {
		if !keep(r) && hidden(r) {
			return utf8.RuneError
		}
		return r
	}, s)
}

func hidden(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp,
		unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}
