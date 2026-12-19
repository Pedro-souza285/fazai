package agent

import (
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const (
	diagKeepBytes = 4096     // raw stderr tail kept in memory
	diagMaxRunes  = 400      // sanitized text surfaced in errors
	diagScanBytes = 16 << 10 // most input examined; the tail is what matters
	// minSecret avoids redacting every occurrence of a trivially short configured value.
	minSecret = 4
)

var (
	ansiRE   = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	secretRE = regexp.MustCompile(`(?i)(sk-ant-[A-Za-z0-9_\-]+|bearer\s+\S+|(?:api[_-]?key|token|authorization|secret|password)["']?\s*[:=]\s*\S+)`)
	// userinfoRE hides credentials embedded in URLs such as proxy settings.
	userinfoRE = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.\-]*://)[^/\s@]+@`)
	// blobRE hides long base64/base64url runs: image data, tokens, keys. Prose, paths and
	// identifiers are broken up by spaces, dots and short segments long before 64 characters.
	blobRE = regexp.MustCompile(`[A-Za-z0-9+/_\-]{64,}={0,2}`)
)

// diagBuf drains the child's stderr into a bounded tail. It is the only place stderr goes: it is
// never written to disk or a log, and only a sanitized excerpt reaches an error message.
type diagBuf struct {
	mu  sync.Mutex
	buf []byte
}

// Write keeps the last diagKeepBytes bytes and always reports full consumption so the child
// never blocks on a full stderr pipe.
func (d *diagBuf) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.buf = append(d.buf, p...)
	if len(d.buf) > diagKeepBytes {
		d.buf = append(d.buf[:0], d.buf[len(d.buf)-diagKeepBytes:]...)
	}
	return len(p), nil
}

// Text returns the sanitized tail. secrets are literal values (the session capability, the
// subscription token, proxy URLs) that must not appear even if the child echoes them.
func (d *diagBuf) Text(secrets ...string) string {
	d.mu.Lock()
	raw := string(d.buf)
	d.mu.Unlock()
	return sanitizeDiag(raw, secrets...)
}

// sanitizeDiag strips terminal escapes and control characters, redacts credentials and long
// encoded blobs (so no screenshot bytes can escape through an error), collapses whitespace and
// keeps the tail.
func sanitizeDiag(raw string, secrets ...string) string {
	// Literal secrets first, on the whole input, so truncation cannot split one in half.
	for _, s := range secrets {
		if len(s) >= minSecret {
			raw = strings.ReplaceAll(raw, s, "[redacted]")
		}
	}
	if len(raw) > diagScanBytes {
		raw = raw[len(raw)-diagScanBytes:]
	}
	if !utf8.ValidString(raw) {
		raw = strings.ToValidUTF8(raw, "?")
	}
	raw = ansiRE.ReplaceAllString(raw, "")
	raw = userinfoRE.ReplaceAllString(raw, "${1}[redacted]@")
	raw = secretRE.ReplaceAllString(raw, "[redacted]")
	raw = blobRE.ReplaceAllString(raw, "[redacted]")
	raw = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, raw)
	raw = strings.Join(strings.Fields(raw), " ")
	if r := []rune(raw); len(r) > diagMaxRunes {
		raw = "…" + string(r[len(r)-diagMaxRunes:])
	}
	return raw
}
