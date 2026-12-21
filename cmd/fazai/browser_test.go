package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/browser"
)

func TestParseBrowserArgs(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		wantName string
		wantHelp bool
		wantErr  string
	}{
		{name: "no command", args: nil, wantErr: "browser needs a command"},
		{name: "unknown command", args: []string{"uninstall"}, wantErr: `unknown browser command "uninstall"`},
		{name: "install defaults to all", args: []string{"install"}, wantName: "all"},
		{name: "browser space", args: []string{"install", "--browser", "chrome"}, wantName: "chrome"},
		{name: "browser equals", args: []string{"install", "--browser=chromium"}, wantName: "chromium"},
		{name: "helium", args: []string{"install", "--browser", "helium"}, wantName: "helium"},
		{name: "brave", args: []string{"install", "--browser", "brave"}, wantName: "brave"},
		{name: "all explicit", args: []string{"install", "--browser", "all"}, wantName: "all"},
		{name: "unknown browser", args: []string{"install", "--browser", "safari"}, wantErr: "safari"},
		{name: "empty browser", args: []string{"install", "--browser="}, wantErr: "--browser must be"},
		{name: "missing flag value", args: []string{"install", "--browser"}, wantErr: "flag needs an argument"},
		{name: "unknown flag", args: []string{"install", "--force"}, wantErr: "flag provided but not defined"},
		{name: "extra argument", args: []string{"install", "extra"}, wantErr: `unexpected argument "extra"`},
		{name: "long help", args: []string{"install", "--help"}, wantHelp: true},
		{name: "short help", args: []string{"install", "-h"}, wantHelp: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, help, err := parseBrowserArgs(tt.args)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("parseBrowserArgs(%q) succeeded, want error containing %q", tt.args, tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("parseBrowserArgs(%q) error = %q, want it to contain %q", tt.args, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseBrowserArgs(%q) error = %v", tt.args, err)
			}
			if name != tt.wantName || help != tt.wantHelp {
				t.Fatalf("parseBrowserArgs(%q) = (%q, %v), want (%q, %v)", tt.args, name, help, tt.wantName, tt.wantHelp)
			}
		})
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestBrowserHostRequiresOrigin(t *testing.T) {
	called := false
	run := func(context.Context, string, io.Reader, io.Writer, string) error {
		called = true
		return nil
	}
	err := browserHost(context.Background(), nil, strings.NewReader(""), &bytes.Buffer{}, "/tmp/fazai.sock", run)
	if err == nil {
		t.Fatal("browserHost accepted a missing origin")
	}
	if !strings.Contains(err.Error(), "origin") {
		t.Fatalf("error = %q, want origin context", err)
	}
	if called {
		t.Fatal("browserHost called the runner without an origin")
	}
}

func TestBrowserHostForwardsFirstArgAndStreams(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in := strings.NewReader("native input")
	out := &bytes.Buffer{}
	socket := "/run/user/1000/fazai/fazai.sock"
	wantErr := errors.New("host stopped")
	const origin = "chrome-extension://ffjknmdagadmjdipnkiijkgplmoianch/"

	var calls int
	run := func(gotCtx context.Context, gotOrigin string, gotIn io.Reader, gotOut io.Writer, gotSocket string) error {
		calls++
		if gotCtx != ctx {
			t.Errorf("context was not forwarded")
		}
		if gotOrigin != origin {
			t.Errorf("origin = %q, want %q", gotOrigin, origin)
		}
		if gotIn != in {
			t.Errorf("stdin was not forwarded")
		}
		if gotOut != out {
			t.Errorf("stdout was not forwarded")
		}
		if gotSocket != socket {
			t.Errorf("socket = %q, want %q", gotSocket, socket)
		}
		return wantErr
	}

	args := []string{origin, "--parent-window=42"}
	err := browserHost(ctx, args, in, out, socket, run)
	if !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want %v", err, wantErr)
	}
	if calls != 1 {
		t.Fatalf("runner called %d times, want 1", calls)
	}
	if out.Len() != 0 {
		t.Fatalf("browserHost wrote to stdout: %q", out.String())
	}
}

func TestRunBrowserHostMissingOrigin(t *testing.T) {
	err := runBrowserHost(nil)
	if err == nil {
		t.Fatal("runBrowserHost succeeded without an origin")
	}
	if !strings.Contains(err.Error(), "origin") {
		t.Fatalf("error = %q, want origin context", err)
	}
}

// The ordinary subcommands keep their dispatch; only a browser-host launch is special.
func TestSplitCommandKeepsDaemonAndCtl(t *testing.T) {
	origin := "chrome-extension://" + browser.ExtensionID + "/"
	for _, tc := range []struct {
		args     []string
		wantCmd  string
		wantArgs []string
	}{
		{nil, "daemon", nil},
		{[]string{}, "daemon", []string{}},
		{[]string{"--demo", "--headless"}, "daemon", []string{"--demo", "--headless"}},
		{[]string{""}, "daemon", []string{""}},
		{[]string{"daemon", "--demo"}, "daemon", []string{"--demo"}},
		{[]string{"ctl", "talk"}, "ctl", []string{"talk"}},
		{[]string{"mcp"}, "mcp", []string{}},
		{[]string{"doctor"}, "doctor", []string{}},
		{[]string{"browser", "install"}, "browser", []string{"install"}},
		{[]string{"browser-host", origin}, "browser-host", []string{origin}},
		{[]string{"version"}, "version", []string{}},
		{[]string{"chrome-extension:/x"}, "chrome-extension:/x", []string{}},
	} {
		cmd, args := splitCommand(tc.args)
		if cmd != tc.wantCmd || !slices.Equal(args, tc.wantArgs) {
			t.Errorf("splitCommand(%q) = %q, %q; want %q, %q", tc.args, cmd, args, tc.wantCmd, tc.wantArgs)
		}
	}
}

// The usage text lists exactly the names browser.Install accepts on this platform.
func TestBrowserUsageListsInstallBrowsers(t *testing.T) {
	list := strings.Join(browser.InstallBrowsers(), "|") + "|all]"
	if !strings.Contains(browserUsage, list) {
		t.Errorf("browserUsage %q does not list %q", browserUsage, list)
	}
	if !strings.Contains(browserCommandsUsage, list) {
		t.Errorf("browserCommandsUsage %q does not list %q", browserCommandsUsage, list)
	}
	if !strings.Contains(usage, browserCommandsUsage) {
		t.Error("usage does not include the browser commands")
	}
	for _, name := range append(browser.InstallBrowsers(), "all") {
		got, help, err := parseBrowserArgs([]string{"install", "--browser", name})
		if err != nil || help || got != name {
			t.Errorf("parseBrowserArgs(%q) = %q, %v, %v", name, got, help, err)
		}
	}
}

// Every path or key install reports is printed, the partial ones too, and nothing is printed or
// installed for help or a refused name.
func TestRunBrowserCommandWithFakeInstall(t *testing.T) {
	var calls [][3]string
	written := []string{`C:\fake\manifest.json`, `HKCU\Software\Chromium\NativeMessagingHosts\com.fazai.browser`}
	partial := errors.New("browser install: set HKCU\\Software\\Microsoft\\Edge: access denied")
	install := func(root, exe, name string) ([]string, error) {
		calls = append(calls, [3]string{root, exe, name})
		return written, partial
	}

	var out bytes.Buffer
	err := runBrowserCommand([]string{"install"}, "root", "exe", &out, install)
	if !errors.Is(err, partial) {
		t.Fatalf("err = %v, want the partial install error", err)
	}
	if want := strings.Join(written, "\n") + "\n"; out.String() != want {
		t.Errorf("stdout = %q, want %q", out.String(), want)
	}
	if len(calls) != 1 || calls[0] != [3]string{"root", "exe", "all"} {
		t.Errorf("install calls = %q", calls)
	}

	calls = nil
	out.Reset()
	if err := runBrowserCommand([]string{"install", "-h"}, "root", "exe", &out, install); err != nil {
		t.Fatalf("help: %v", err)
	}
	if out.String() != browserUsage+"\n" || calls != nil {
		t.Errorf("help printed %q and called install %d times", out.String(), len(calls))
	}

	out.Reset()
	if err := runBrowserCommand([]string{"install", "--browser", "firefox"}, "root", "exe", &out, install); err == nil {
		t.Fatal("firefox was accepted")
	}
	if out.Len() != 0 || calls != nil {
		t.Errorf("refused name printed %q and called install %d times", out.String(), len(calls))
	}

	err = runBrowserCommand([]string{"install"}, "root", "exe", failingWriter{}, func(string, string, string) ([]string, error) {
		return written, nil
	})
	if err == nil || !strings.Contains(err.Error(), "print manifest path") {
		t.Errorf("failing stdout: err = %v", err)
	}
}
