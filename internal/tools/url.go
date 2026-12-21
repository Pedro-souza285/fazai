package tools

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode"
)

const maxURLLen = 2048

// validateURL accepts only plain http and https URLs: no other scheme (file:, javascript:,
// custom handlers that run programs), no embedded credentials, no whitespace or control
// characters, and a bounded length.
func validateURL(raw string) (string, *url.URL, error) {
	s := strings.TrimSpace(raw)
	switch {
	case s == "":
		return "", nil, errors.New("tools: open_url: \"url\" must not be empty")
	case len(s) > maxURLLen:
		return "", nil, fmt.Errorf("tools: open_url: URL is longer than %d bytes", maxURLLen)
	}
	for _, c := range s {
		if unicode.IsSpace(c) || unicode.IsControl(c) {
			return "", nil, errors.New("tools: open_url: URL must not contain spaces or control characters")
		}
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", nil, fmt.Errorf("tools: open_url: invalid URL: %w", err)
	}
	if sc := strings.ToLower(u.Scheme); sc != "http" && sc != "https" {
		return "", nil, errors.New("tools: open_url: only http and https URLs can be opened")
	}
	if u.Hostname() == "" {
		return "", nil, errors.New("tools: open_url: URL has no host")
	}
	if u.User != nil {
		return "", nil, errors.New("tools: open_url: URLs with embedded credentials are not allowed")
	}
	return s, u, nil
}

// shellUnsafeURLChars may not appear unescaped in a URL (RFC 3986) and mean something to the
// Windows side of open_url: the shell substitutes the URL into the browser's registered command
// line ("browser.exe" --single-argument "%1"), where a quote ends the argument and could add flags
// of the model's choosing, a backslash is read as a path separator, and the rest are cmd.exe or
// shell-parser syntax in some handlers. A real URL carries them percent-encoded.
const shellUnsafeURLChars = "\"\\<>^`{|}"

// validateShellURL is validateURL plus the stricter alphabet a URL needs before it is handed to
// ShellExecute: it must be exactly the text the browser receives as one argument.
func validateShellURL(raw string) (string, *url.URL, error) {
	s, u, err := validateURL(raw)
	if err != nil {
		return "", nil, err
	}
	if i := strings.IndexAny(s, shellUnsafeURLChars); i >= 0 {
		return "", nil, fmt.Errorf("tools: open_url: URL must not contain %q unescaped (percent-encode it)", s[i])
	}
	return s, u, nil
}
