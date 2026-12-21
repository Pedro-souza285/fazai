package winsys

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

func TestEncodeClipboardText(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []uint16
	}{
		{"empty", "", []uint16{0}},
		{"ascii", "ab", []uint16{'a', 'b', 0}},
		{"bmp", "é€", []uint16{0xE9, 0x20AC, 0}},
		{"astral", "😀", []uint16{0xD83D, 0xDE00, 0}},
	}
	for _, c := range cases {
		got, err := encodeClipboardText(c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %x, want %x", c.name, got, c.want)
		}
	}
}

func TestEncodeClipboardTextRefuses(t *testing.T) {
	for name, in := range map[string]string{
		"nul":     "a\x00b",
		"invalid": "a\xffb",
		"cut":     "\xe2\x82",
	} {
		if _, err := encodeClipboardText(in); !errors.Is(err, ErrClipboardText) {
			t.Errorf("%s: got %v, want ErrClipboardText", name, err)
		}
	}
	if _, err := encodeClipboardText(strings.Repeat("a", MaxClipboardWriteBytes+1)); err == nil {
		t.Error("text over the limit was accepted")
	}
	if _, err := encodeClipboardText(strings.Repeat("a", MaxClipboardWriteBytes)); err != nil {
		t.Errorf("text at the limit: %v", err)
	}
}

func decodeAll(units []uint16, max int, chunk int) (string, int64, bool) {
	d := newBoundedText(max)
	done := false
	for len(units) > 0 && !done {
		n := min(chunk, len(units))
		done = d.feed(units[:n])
		units = units[n:]
	}
	s, dropped := d.result()
	return s, dropped, done
}

func TestBoundedTextCutsBetweenRunes(t *testing.T) {
	units := utf16.Encode([]rune("aé😀b"))
	// a=1, é=2, 😀=4, b=1 UTF-8 bytes.
	cases := []struct {
		max     int
		want    string
		dropped int64
	}{
		{0, "", 8},
		{1, "a", 7},
		{2, "a", 7}, // é does not fit: never half a rune
		{3, "aé", 5},
		{6, "aé", 5}, // 😀 does not fit, and b after it is not kept either
		{7, "aé😀", 1},
		{8, "aé😀b", 0},
		{100, "aé😀b", 0},
	}
	for _, c := range cases {
		for _, chunk := range []int{1, 2, 3, len(units)} {
			got, dropped, _ := decodeAll(units, c.max, chunk)
			if got != c.want || dropped != c.dropped {
				t.Errorf("max %d chunk %d: got %q dropped %d, want %q dropped %d", c.max, chunk, got, dropped, c.want, c.dropped)
			}
			if !utf8.ValidString(got) || len(got) > c.max {
				t.Errorf("max %d chunk %d: %q is invalid or too long", c.max, chunk, got)
			}
		}
	}
}

func TestBoundedTextStopsAtNUL(t *testing.T) {
	units := []uint16{'h', 'i', 0, 'x', 'y'}
	got, dropped, done := decodeAll(units, 10, 2)
	if got != "hi" || dropped != 0 || !done {
		t.Fatalf("got %q dropped %d done %v", got, dropped, done)
	}
	// No NUL: the block's end ends the text.
	got, _, done = decodeAll([]uint16{'h', 'i'}, 10, 1)
	if got != "hi" || done {
		t.Fatalf("got %q done %v", got, done)
	}
}

func TestBoundedTextUnpairedSurrogates(t *testing.T) {
	cases := []struct {
		name  string
		units []uint16
		want  string
	}{
		{"lone high then text", []uint16{0xD83D, 'a', 0}, "\uFFFDa"},
		{"lone low", []uint16{0xDE00, 'a'}, "\uFFFDa"},
		{"high at end", []uint16{'a', 0xD83D}, "a\uFFFD"},
		{"high before NUL", []uint16{0xD83D, 0, 'z'}, "\uFFFD"},
		{"two highs then low", []uint16{0xD83D, 0xD83D, 0xDE00}, "\uFFFD😀"},
	}
	for _, c := range cases {
		for chunk := 1; chunk <= len(c.units); chunk++ {
			got, dropped, _ := decodeAll(c.units, 100, chunk)
			if got != c.want || dropped != 0 {
				t.Errorf("%s chunk %d: got %q dropped %d, want %q", c.name, chunk, got, dropped, c.want)
			}
		}
	}
}

func TestBoundedTextDroppedCountsReplacement(t *testing.T) {
	// U+FFFD is 3 UTF-8 bytes; a pending high surrogate flushed at the end counts too.
	got, dropped, _ := decodeAll([]uint16{'a', 0xDE00, 0xD83D}, 1, 1)
	if got != "a" || dropped != 6 {
		t.Fatalf("got %q dropped %d, want \"a\" dropped 6", got, dropped)
	}
}
