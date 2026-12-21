package winsys

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// MaxClipboardWriteBytes bounds the UTF-8 text WriteClipboardText accepts. Callers apply their own
// smaller limit; this one keeps the UTF-16 size arithmetic far from overflow on 32-bit Windows.
const MaxClipboardWriteBytes = 16 << 20

// ErrClipboardText means the text cannot go on the clipboard unchanged.
var ErrClipboardText = errors.New("clipboard text must be valid UTF-8 without NUL characters")

// encodeClipboardText returns text as NUL-terminated UTF-16 for CF_UNICODETEXT. Invalid UTF-8 or a
// NUL would be altered or cut silently by the conversion, so both are refused instead.
func encodeClipboardText(text string) ([]uint16, error) {
	if len(text) > MaxClipboardWriteBytes {
		return nil, fmt.Errorf("clipboard text is longer than %d bytes", MaxClipboardWriteBytes)
	}
	if !utf8.ValidString(text) || strings.IndexByte(text, 0) >= 0 {
		return nil, ErrClipboardText
	}
	// Each UTF-8 byte yields at most one UTF-16 unit.
	units := make([]uint16, 0, len(text)+1)
	for _, r := range text {
		units = utf16.AppendRune(units, r)
	}
	return append(units, 0), nil
}

// boundedText decodes CF_UNICODETEXT units, fed in chunks, into at most max UTF-8 bytes. It cuts
// only between runes, keeps nothing after the first rune that does not fit, and counts the UTF-8
// bytes it leaves out. Decoding stops at the first NUL. An unpaired surrogate becomes U+FFFD.
type boundedText struct {
	max     int
	buf     []byte
	dropped int64
	full    bool
	hi      rune // pending high surrogate, 0 when none
	done    bool
}

func newBoundedText(max int) *boundedText {
	return &boundedText{max: max, buf: make([]byte, 0, min(max, 64<<10))}
}

// feed decodes units and reports whether the terminating NUL was reached.
func (d *boundedText) feed(units []uint16) bool {
	for _, u := range units {
		if d.done {
			return true
		}
		r := rune(u)
		switch {
		case u == 0:
			d.flushHigh()
			d.done = true
		case utf16.IsSurrogate(r) && r < 0xDC00:
			d.flushHigh()
			d.hi = r
		case utf16.IsSurrogate(r):
			if d.hi != 0 {
				d.emit(utf16.DecodeRune(d.hi, r))
				d.hi = 0
			} else {
				d.emit(utf8.RuneError)
			}
		default:
			d.flushHigh()
			d.emit(r)
		}
	}
	return d.done
}

func (d *boundedText) flushHigh() {
	if d.hi != 0 {
		d.hi = 0
		d.emit(utf8.RuneError)
	}
}

func (d *boundedText) emit(r rune) {
	n := utf8.RuneLen(r)
	if !d.full && len(d.buf)+n <= d.max {
		d.buf = utf8.AppendRune(d.buf, r)
		return
	}
	d.full = true
	d.dropped += int64(n)
}

// result returns the kept text and how many UTF-8 bytes were left out.
func (d *boundedText) result() (string, int64) {
	d.flushHigh()
	return string(d.buf), d.dropped
}
