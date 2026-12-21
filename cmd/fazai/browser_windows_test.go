package main

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/browser"
)

func TestSplitCommandWindowsBrowserLaunch(t *testing.T) {
	origin := "chrome-extension://" + browser.ExtensionID + "/"
	for _, args := range [][]string{
		{origin},
		{origin, "--parent-window=0"},
		// A wrong origin is still routed to browser-host, which refuses it, rather than to an
		// "unknown command" that would echo usage text.
		{"chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/"},
	} {
		cmd, got := splitCommand(args)
		if cmd != "browser-host" || !slices.Equal(got, args) {
			t.Errorf("splitCommand(%q) = %q, %q; want browser-host with the arguments kept", args, cmd, got)
		}
	}
}

func TestCheckHostArgsWindows(t *testing.T) {
	origin := "chrome-extension://" + browser.ExtensionID + "/"
	for _, args := range [][]string{
		{origin},
		{origin, "--parent-window=0"},
		{origin, "--parent-window=1234567"},
		{origin, "--parent-window=18446744073709551615"},
	} {
		if err := checkHostArgs(args); err != nil {
			t.Errorf("checkHostArgs(%q) = %v, want nil", args, err)
		}
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "origin"},
		{[]string{""}, "origin"},
		{[]string{"chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/"}, "origin"},
		{[]string{strings.ToUpper(origin)}, "origin"},
		{[]string{strings.TrimSuffix(origin, "/")}, "origin"},
		{[]string{origin + "x"}, "origin"},
		{[]string{origin + " "}, "origin"},
		{[]string{"chrome-extension://" + browser.ExtensionID + "//"}, "origin"},
		{[]string{"moz-extension://" + browser.ExtensionID + "/"}, "origin"},
		{[]string{"--parent-window=1", origin}, "origin"},
		{[]string{origin, origin}, "unexpected argument"},
		{[]string{origin, "--other"}, "unexpected argument"},
		{[]string{origin, "--parent-window"}, "unexpected argument"},
		{[]string{origin, "--Parent-Window=1"}, "unexpected argument"},
		{[]string{origin, "-parent-window=1"}, "unexpected argument"},
		{[]string{origin, ""}, "unexpected argument"},
		{[]string{origin, "--parent-window="}, "decimal window handle"},
		{[]string{origin, "--parent-window=-1"}, "decimal window handle"},
		{[]string{origin, "--parent-window=+1"}, "decimal window handle"},
		{[]string{origin, "--parent-window=0x10"}, "decimal window handle"},
		{[]string{origin, "--parent-window=1 "}, "decimal window handle"},
		{[]string{origin, "--parent-window=１"}, "decimal window handle"},
		{[]string{origin, "--parent-window=18446744073709551616"}, "decimal window handle"},
		{[]string{origin, "--parent-window=000000000000000000001"}, "decimal window handle"},
		{[]string{origin, "--parent-window=1", "--parent-window=1"}, "more than once"},
	} {
		err := checkHostArgs(tc.args)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("checkHostArgs(%q) = %v, want an error containing %q", tc.args, err, tc.want)
		}
		called := false
		run := func(context.Context, string, io.Reader, io.Writer, string) error { called = true; return nil }
		in, out := &touchCheck{t: t}, &touchCheck{t: t}
		if err := browserHost(context.Background(), tc.args, in, out, `C:\nowhere\s.sock`, run); err == nil || called {
			t.Errorf("browserHost(%q) = %v, runner called %v", tc.args, err, called)
		}
	}
}

func TestBrowserUsageWindowsNamesSharedKeys(t *testing.T) {
	for _, want := range []string{
		`HKCU\Software\Google\Chrome\NativeMessagingHosts`,
		`HKCU\Software\Chromium\NativeMessagingHosts`,
		`HKCU\Software\Microsoft\Edge\NativeMessagingHosts`,
		"brave and helium write the chromium key",
		"Neither has been checked on a real install",
	} {
		if !strings.Contains(browserUsage, want) {
			t.Errorf("browserUsage lacks %q:\n%s", want, browserUsage)
		}
	}
	if !strings.Contains(usage, "brave and helium share the chromium key") {
		t.Errorf("usage does not say brave and helium share the chromium key:\n%s", usage)
	}
	for _, linuxOnly := range []string{"niri", "input group", "GTK", "compositor"} {
		if strings.Contains(usage, linuxOnly) {
			t.Errorf("Windows usage mentions %q:\n%s", linuxOnly, usage)
		}
	}
	if !strings.Contains(usage, "  doctor            check Hex, the selected agent, input, screen capture, UI Automation\n") {
		t.Errorf("Windows usage lacks the Windows doctor line:\n%s", usage)
	}
	if _, _, err := parseBrowserArgs([]string{"install", "--browser", "edge"}); err != nil {
		t.Errorf("edge on Windows: %v", err)
	}
}
