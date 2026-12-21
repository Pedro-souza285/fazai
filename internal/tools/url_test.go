package tools

import (
	"strings"
	"testing"
)

var goodURLs = []string{
	"https://example.com/a?b=c&d=e#frag",
	"http://localhost:8080/",
	"HTTPS://Example.com/Path",
	"https://example.com/ünï/%20x",
	"https://例え.jp/パス?q=値",
	"https://example.com/%22quoted%22",
	"http://[::1]:8080/x",
	"  https://example.com  ",
}

var badURLs = []string{
	"", "   ", "file:///etc/passwd", "javascript:alert(1)", "ftp://example.org/x", "mailto:a@b.c",
	"data:text/html,x", "x-scheme://h", "ms-settings:privacy", "shell:AppsFolder", "-oops", "--version",
	"example.com", "//example.com", `C:\Windows\notepad.exe`, `\\server\share\x.exe`,
	"http://", "https://", "https:///path", "http://user:pw@example.com/", "http://user@example.com/",
	"http://exa mple.com", "http://exa\nmple.com", "http://example.com/\x00", "http://example.com/a\tb",
	"http://example.com/a\u2028b", "http://example.com/a\u00a0b", "http://%zz", "http://[::1",
	`http://evil.example\@good.example/`, `http://good.example\evil.example/`,
	"http://" + strings.Repeat("a", maxURLLen) + ".com",
}

func TestValidateURL(t *testing.T) {
	for _, u := range goodURLs {
		s, parsed, err := validateURL(u)
		if err != nil || s != strings.TrimSpace(u) || parsed.Hostname() == "" {
			t.Errorf("%q: %q %v", u, s, err)
		}
	}
	for _, u := range badURLs {
		if s, _, err := validateURL(u); err == nil {
			t.Errorf("%q accepted as %q", u, s)
		}
	}
}

// What the shell substitutes into the browser's command line must stay one argument: a quote
// would end it and let the rest become browser flags.
func TestValidateShellURL(t *testing.T) {
	for _, u := range goodURLs {
		if _, _, err := validateShellURL(u); err != nil {
			t.Errorf("%q: %v", u, err)
		}
	}
	for _, u := range badURLs {
		if s, _, err := validateShellURL(u); err == nil {
			t.Errorf("%q accepted as %q", u, s)
		}
	}
	for _, u := range []string{
		`https://example.com/"--disable-web-security`,
		`https://example.com/x"`,
		`https://example.com/a\b`,
		`https://example.com/?q=<script>`,
		"https://example.com/a^b",
		"https://example.com/a`b",
		"https://example.com/a{b}",
		"https://example.com/a|b",
		`https://example.com/#"x`,
		`https://ex"--flag.example/`, // net/url admits a quote in a host name
	} {
		if _, _, err := validateURL(u); err != nil {
			t.Fatalf("%q: the portable check should accept it (Linux passes it as one argv element): %v", u, err)
		}
		_, _, err := validateShellURL(u)
		if err == nil || !strings.Contains(err.Error(), "unescaped") {
			t.Errorf("%q: err %v", u, err)
		}
	}
}
