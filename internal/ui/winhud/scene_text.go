package winhud

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// ellipsis is the one-character cut mark the design uses for anything not shown.
const ellipsis = "…"

// maxRunes bounds every text field before it is measured, so a runaway reply, dictation or
// command costs a bounded amount of preparation however long it is.
const maxRunes = 2048

// tabStop expands tabs in a decision's exact text to the next multiple of this many columns.
const tabStop = 4

// unsafeRune reports characters that are never drawn as themselves: invalid UTF-8, control
// characters and the bidi controls that can make drawn text read differently from its bytes.
// They are drawn as U+FFFD, so they can neither hide nor reorder text.
func unsafeRune(r rune, size int) bool {
	switch {
	case r == utf8.RuneError && size <= 1, unicode.IsControl(r):
		return true
	case r == '\u200d':
		return false // the joiner holds emoji sequences together and draws nothing on its own
	}
	// Format characters draw nothing: bidi embeddings, overrides, isolates and marks, zero-width
	// spaces, soft hyphens and byte order marks.
	return unicode.Is(unicode.Cf, r)
}

// oneLine makes text safe to draw on one line: every run of whitespace, line breaks included,
// becomes one space and unsafe characters become U+FFFD. It reads at most maxRunes runes,
// from the end when tail is set (dictation shows its newest words), and adds "…" where it
// stopped reading.
func oneLine(s string, tail bool) string {
	out, _ := flatten(s, tail)
	return out
}

// flatten is oneLine reporting whether it read all of s.
func flatten(s string, tail bool) (string, bool) {
	cut := false
	if tail {
		i := len(s)
		for n := 0; n < maxRunes && i > 0; n++ {
			_, size := utf8.DecodeLastRuneInString(s[:i])
			i -= size
		}
		s, cut = s[i:], i > 0
	}
	var b strings.Builder
	b.Grow(min(len(s), 4*maxRunes))
	space := false
	n := 0
	for i := 0; i < len(s); {
		if n == maxRunes {
			cut = true
			break
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		n++
		if unicode.IsSpace(r) || r == '\u2028' || r == '\u2029' {
			space = b.Len() > 0
			continue
		}
		if unsafeRune(r, size) {
			r = utf8.RuneError
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	switch {
	case !cut:
		return b.String(), true
	case b.Len() == 0:
		return "", false
	case tail:
		return ellipsis + b.String(), false
	default:
		return b.String() + ellipsis, false
	}
}

// exactLines splits a decision's text into its lines exactly as written: every space kept,
// tabs expanded to the next tab stop, CRLF and lone LF as breaks, any other control character
// (a lone CR included) and bidi control drawn as U+FFFD. complete is false when the text is
// longer than maxRunes; the caller shows that something was left out.
func exactLines(s string) (lines []string, complete bool) {
	var b strings.Builder
	col, n := 0, 0
	for i := 0; i < len(s); {
		if n == maxRunes {
			return append(lines, b.String()), false
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		n++
		switch {
		case r == '\r' && strings.HasPrefix(s[i:], "\n"):
			continue // the LF ends the line
		case r == '\n':
			lines = append(lines, b.String())
			b.Reset()
			col = 0
			continue
		case r == '\t':
			for range tabStop - col%tabStop {
				b.WriteByte(' ')
			}
			col += tabStop - col%tabStop
			continue
		case unsafeRune(r, size):
			r = utf8.RuneError
		}
		b.WriteRune(r)
		col++
	}
	return append(lines, b.String()), true
}

// clusterCut reports whether a cut before rs[i] keeps grapheme pieces together: never before
// a combining mark, a zero-width joiner, a variation selector or skin tone, nor after a joiner.
func clusterCut(rs []rune, i int) bool {
	if i <= 0 || i >= len(rs) {
		return true
	}
	r := rs[i]
	if unicode.In(r, unicode.Mn, unicode.Me, unicode.Mc, unicode.Variation_Selector) ||
		r == '\u200d' || (r >= 0x1f3fb && r <= 0x1f3ff) {
		return false
	}
	return rs[i-1] != '\u200d'
}

// largest returns the largest k in [0, n] with ok(k), for ok true up to some k and false after
// and ok(0) true. It gallops from the start, so it never tries more than twice the answer:
// fitting one line of a long text measures about that line, not the whole text.
func largest(n int, ok func(k int) bool) int {
	lo, hi := 0, 1
	for hi <= n && ok(hi) {
		lo, hi = hi, 2*hi
	}
	hi = min(hi, n+1) // ok(lo) holds; hi fails or is past n
	for hi-lo > 1 {
		if mid := (lo + hi) / 2; ok(mid) {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// fitEnd cuts s with a trailing "…" until it measures at most w, between clusters. It returns
// "" when not even the mark fits; the result is never wider than w.
func fitEnd(s string, f Font, w int, m Measurer) string {
	if s == "" || w <= 0 {
		return ""
	}
	if m.Advance(s, f) <= w {
		return s
	}
	rs := []rune(s)
	k := largest(len(rs), func(k int) bool { return m.Advance(string(rs[:k])+ellipsis, f) <= w })
	for k > 0 && !clusterCut(rs, k) {
		k--
	}
	out := strings.TrimRight(string(rs[:k]), " ") + ellipsis
	if m.Advance(out, f) > w {
		return ""
	}
	return out
}

// fitStart cuts s with a leading "…" until it measures at most w, keeping the newest words.
func fitStart(s string, f Font, w int, m Measurer) string {
	if s == "" || w <= 0 {
		return ""
	}
	if m.Advance(s, f) <= w {
		return s
	}
	rs := []rune(s)
	n := len(rs)
	k := largest(n, func(k int) bool { return m.Advance(ellipsis+string(rs[n-k:]), f) <= w })
	for k > 0 && !clusterCut(rs, n-k) {
		k--
	}
	out := ellipsis + strings.TrimLeft(string(rs[n-k:]), " ")
	if m.Advance(out, f) > w {
		return ""
	}
	return out
}

// line is one drawn line of wrapped text. cont marks a soft break: the line continues the
// previous one where the source had no line break.
type line struct {
	s    string
	cont bool
}

// wrapLine breaks one source line into at most maxLines lines no wider than w, between
// clusters. Prose (words) breaks at the last space and drops it; exact text keeps every
// character, so joining the pieces gives the line back. Each line measures about its own
// length, never the rest of the text. ok is false when text is left past maxLines, or when a
// cluster alone is wider than w: that cluster is drawn as "…" (or nothing when even that is
// too wide).
func wrapLine(s string, f Font, w, maxLines int, words bool, m Measurer) (out []line, ok bool) {
	if w <= 0 || maxLines <= 0 {
		return nil, s == ""
	}
	if s == "" {
		return []line{{}}, true
	}
	ok = true
	rs := []rune(s)
	cont := false
	for len(rs) > 0 {
		if len(out) == maxLines {
			return out, false
		}
		k := largest(len(rs), func(k int) bool { return m.Advance(string(rs[:k]), f) <= w })
		for k > 0 && !clusterCut(rs, k) {
			k--
		}
		next := k
		piece := ""
		switch {
		case k == 0: // one cluster wider than the box: mark it and move past it
			ok = false
			for next = 1; next < len(rs) && !clusterCut(rs, next); next++ {
			}
			piece = fitEnd(ellipsis, f, w, m)
		case words && k < len(rs):
			if sp := lastSpace(rs[:k]); sp > 0 && rs[k] != ' ' {
				k = sp
			}
			for next = k; next < len(rs) && rs[next] == ' '; next++ {
			}
			piece = strings.TrimRight(string(rs[:k]), " ")
		default:
			piece = string(rs[:k])
		}
		out = append(out, line{s: piece, cont: cont})
		rs, cont = rs[next:], true
	}
	return out, ok
}

func lastSpace(rs []rune) int {
	for i := len(rs) - 1; i > 0; i-- {
		if rs[i] == ' ' {
			return i
		}
	}
	return 0
}
