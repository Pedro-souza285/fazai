package winhud

import (
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestOneLineIsSafeAndBounded(t *testing.T) {
	cases := map[string]string{
		"  a \t b\r\n c  ":        "a b c",
		"ok \xff\xfe end":         "ok \ufffd\ufffd end",
		"x\u202eevil\u202cy":      "x\ufffdevil\ufffdy",
		"nul\x00bell\x07":         "nul\ufffdbell\ufffd",
		"para\u2028graph\u2029":   "para graph",
		"":                        "",
		"\n\t ":                   "",
		"real \ufffd replacement": "real \ufffd replacement",
	}
	for in, want := range cases {
		if got := oneLine(in, false); got != want {
			t.Errorf("oneLine(%q) = %q, want %q", in, got, want)
		}
	}
	long := strings.Repeat("a", maxRunes) + "TAIL"
	if got, whole := flatten(long, false); whole || utf8.RuneCountInString(got) != maxRunes+1 || !strings.HasSuffix(got, ellipsis) {
		t.Errorf("head cut: %d runes, whole=%v", utf8.RuneCountInString(got), whole)
	}
	if got, whole := flatten(long, true); whole || !strings.HasPrefix(got, ellipsis) || !strings.HasSuffix(got, "TAIL") {
		t.Errorf("tail cut: %q…, whole=%v", got[:8], whole)
	}
	if _, whole := flatten(strings.Repeat(" ", maxRunes)+"x", false); whole {
		t.Error("text past the cap reported whole")
	}
}

// TestTailReadsOnlyTheEnd: dictation of any length costs what its newest maxRunes runes cost.
func TestTailReadsOnlyTheEnd(t *testing.T) {
	huge := strings.Repeat("palavra ", 1<<20) + "fim" // 8 MiB
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := oneLine(huge, true)
	runtime.ReadMemStats(&after)
	if !strings.HasSuffix(got, "fim") || utf8.RuneCountInString(got) > maxRunes+1 {
		t.Fatalf("tail %q", got[len(got)-20:])
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > 64<<10 {
		t.Errorf("reading the tail allocated %d bytes", n)
	}
}

func TestExactLines(t *testing.T) {
	got, whole := exactLines("a  b\r\nc\rd\n\te\tf\n\u202ex\x1b[0m\n")
	want := []string{"a  b", "c\ufffdd", "    e   f", "\ufffdx\ufffd[0m", ""}
	if !whole || strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("exactLines = %q whole=%v, want %q", got, whole, want)
	}
	if got, whole := exactLines(strings.Repeat("x", maxRunes+1)); whole || len([]rune(got[0])) != maxRunes {
		t.Errorf("past the cap: whole=%v", whole)
	}
}

func TestWrapLineNeverOverflows(t *testing.T) {
	m := &mono{}
	inputs := []string{
		"alpha beta gamma delta", "alpha  beta", "abcdefghij", "abc def", "abc ", " abc", "a b c d e f g",
		"Donaudampfschifffahrtsgesellschaft", "ac\u0327a\u0303o ac\u0327a\u0303o", "👩‍👩‍👧‍👦👩‍👩‍👧‍👦", "",
	}
	for _, s := range inputs {
		for w := 1; w <= 80; w++ {
			for _, words := range []bool{true, false} {
				ls, _ := wrapLine(s, FontLabel, w, 1000, words, m)
				var b strings.Builder
				for i, l := range ls {
					if m.Advance(l.s, FontLabel) > w {
						t.Fatalf("%q at %d: line %q overflows", s, w, l.s)
					}
					if l.cont != (i > 0) {
						t.Errorf("%q at %d: line %d cont=%v", s, w, i, l.cont)
					}
					if rs := []rune(l.s); len(rs) > 0 && !clusterCut(append([]rune{'x'}, rs...), 1) {
						t.Errorf("%q at %d: line %q starts inside a cluster", s, w, l.s)
					}
					b.WriteString(l.s)
				}
				if _, ok := wrapLine(s, FontLabel, w, 1000, words, m); ok && !words && b.String() != s {
					t.Errorf("%q at %d: exact wrap reads %q", s, w, b.String())
				}
			}
		}
	}
	// A cluster wider than the box is marked and reported, never drawn past the edge.
	ls, ok := wrapLine("ab𒐫cd", FontMono, 20, 10, false, wide{})
	if ok || len(ls) != 3 || ls[1].s != ellipsis {
		t.Errorf("oversized cluster: %+v ok=%v", ls, ok)
	}
	if ls, ok := wrapLine("x", FontLabel, 0, 10, true, m); ok || ls != nil {
		t.Errorf("zero width: %+v %v", ls, ok)
	}
}

func TestFitKeepsClustersAndWidth(t *testing.T) {
	m := &mono{}
	for _, s := range []string{"ac\u0327a\u0303o completa", "👩‍💻 código", "abc def"} {
		for w := 0; w <= 100; w++ {
			for _, got := range []string{fitEnd(s, FontLabel, w, m), fitStart(s, FontLabel, w, m)} {
				if m.Advance(got, FontLabel) > w {
					t.Errorf("%q at %d: %q overflows", s, w, got)
				}
				rs := []rune(strings.Trim(got, ellipsis))
				if len(rs) > 0 && (!clusterCut(append([]rune{'x'}, rs...), 1) || rs[len(rs)-1] == '\u200d') {
					t.Errorf("%q at %d: %q splits a cluster", s, w, got)
				}
			}
		}
	}
}

func TestLargestMatchesLinearSearch(t *testing.T) {
	for n := 0; n <= 70; n++ {
		for limit := 0; limit <= n+1; limit++ {
			probes := 0
			got := largest(n, func(k int) bool { probes++; return k <= limit })
			if want := min(limit, n); got != want {
				t.Fatalf("largest(%d) with limit %d = %d, want %d", n, limit, got, want)
			}
			if probes > 4+2*bitsLen(n) {
				t.Errorf("largest(%d) probed %d times", n, probes)
			}
		}
	}
}

func bitsLen(n int) int {
	b := 0
	for ; n > 0; n >>= 1 {
		b++
	}
	return b
}

func TestWrapLineStopsAtItsLineCap(t *testing.T) {
	m := &mono{}
	s := strings.Repeat("x", 100000)
	ls, ok := wrapLine(s, FontMono, 80, 3, false, m)
	if ok || len(ls) != 3 {
		t.Fatalf("capped wrap: %d lines ok=%v", len(ls), ok)
	}
	// Each line measures about its own length: never the 100000-rune rest.
	if m.runes > 3*4*2*10 {
		t.Errorf("three 10-rune lines measured %d runes", m.runes)
	}
	if ls, ok := wrapLine("abc", FontMono, 80, 1, false, m); !ok || len(ls) != 1 {
		t.Errorf("a line that fits: %+v %v", ls, ok)
	}
}

func TestFormatCharactersAreVisible(t *testing.T) {
	for _, s := range []string{"a\u200bb", "a\u00adb", "\ufeffab", "a\u2060b", "a\U000e0041b"} {
		if got := oneLine(s, false); !strings.ContainsRune(got, utf8.RuneError) {
			t.Errorf("oneLine(%q) = %q hides a format character", s, got)
		}
	}
	if got := oneLine("👩\u200d💻", false); got != "👩\u200d💻" {
		t.Errorf("the emoji joiner was replaced: %q", got)
	}
}
