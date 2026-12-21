package winsys

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// maxBSTRUnits bounds a BSTR NewBSTR creates; strings read back are bounded by their caller.
const maxBSTRUnits = 1 << 24

// encodeBSTR returns s as UTF-16 without a terminator. A NUL or invalid UTF-8 is refused: either
// would reach the other side altered.
func encodeBSTR(s string) ([]uint16, error) {
	if len(s) > maxBSTRUnits {
		// Each UTF-8 byte yields at most one UTF-16 unit, so this bounds the units too.
		return nil, fmt.Errorf("allocate string: longer than %d bytes", maxBSTRUnits)
	}
	if !utf8.ValidString(s) {
		return nil, errors.New("allocate string: text is not valid UTF-8")
	}
	if strings.IndexByte(s, 0) >= 0 {
		return nil, errors.New("allocate string: text contains NUL")
	}
	units := make([]uint16, 0, len(s))
	for _, r := range s {
		units = utf16.AppendRune(units, r)
	}
	return units, nil
}

// clipUnits decodes at most max UTF-16 units and reports whether u was longer. A high surrogate
// cut from its pair is dropped rather than turned into U+FFFD; other unpaired surrogates become
// U+FFFD.
func clipUnits(u []uint16, max int) (string, bool) {
	if max < 0 {
		max = 0
	}
	cut := len(u) > max
	if cut {
		u = u[:max]
		if n := len(u); n > 0 && isHighSurrogate(u[n-1]) {
			u = u[:n-1]
		}
	}
	return string(utf16.Decode(u)), cut
}

func isHighSurrogate(u uint16) bool { return u >= 0xD800 && u < 0xDC00 }
