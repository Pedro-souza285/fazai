package winsys

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestEncodeBSTR(t *testing.T) {
	got, err := encodeBSTR("a😀")
	if err != nil {
		t.Fatal(err)
	}
	if want := []uint16{'a', 0xD83D, 0xDE00}; !slices.Equal(got, want) {
		t.Fatalf("got %x, want %x (no terminator)", got, want)
	}
	if got, err := encodeBSTR(""); err != nil || len(got) != 0 {
		t.Fatalf("empty: got %x, %v", got, err)
	}
	for name, in := range map[string]string{"nul": "a\x00", "invalid": "\xff", "too long": strings.Repeat("a", maxBSTRUnits+1)} {
		if _, err := encodeBSTR(in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestClipUnits(t *testing.T) {
	units := utf16.Encode([]rune("ab😀c"))
	cases := []struct {
		max  int
		want string
		cut  bool
	}{
		{-1, "", true},
		{0, "", true},
		{2, "ab", true},
		{3, "ab", true}, // the high surrogate alone is dropped, not decoded as U+FFFD
		{4, "ab😀", true},
		{5, "ab😀c", false},
		{9, "ab😀c", false},
	}
	for _, c := range cases {
		got, cut := clipUnits(units, c.max)
		if got != c.want || cut != c.cut {
			t.Errorf("max %d: got %q cut %v, want %q cut %v", c.max, got, cut, c.want, c.cut)
		}
	}
	if got, cut := clipUnits([]uint16{0xDE00, 'x'}, 5); got != "\uFFFDx" || cut {
		t.Errorf("lone low surrogate: got %q cut %v", got, cut)
	}
	if got, cut := clipUnits(nil, 5); got != "" || cut {
		t.Errorf("nil: got %q cut %v", got, cut)
	}
}
