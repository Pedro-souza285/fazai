package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTestExecutable creates an executable file standing in for the fazai binary, so install
// tests never resolve or touch a real one.
func writeTestExecutable(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "bin", "fazai")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir executable dir: %v", err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write test executable: %v", err)
	}
	return path
}

func manifestPaths(configDir string) []string {
	return []string{
		filepath.Join(configDir, "google-chrome", "NativeMessagingHosts", "com.fazai.browser.json"),
		filepath.Join(configDir, "chromium", "NativeMessagingHosts", "com.fazai.browser.json"),
		filepath.Join(configDir, "net.imput.helium", "NativeMessagingHosts", "com.fazai.browser.json"),
		filepath.Join(configDir, "BraveSoftware", "Brave-Browser", "NativeMessagingHosts", "com.fazai.browser.json"),
	}
}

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

func TestRunBrowserCommandInstallsAll(t *testing.T) {
	dir := t.TempDir()
	executable := writeTestExecutable(t, dir)
	configDir := filepath.Join(dir, "config")
	var out bytes.Buffer
	if err := runBrowserCommand([]string{"install"}, configDir, executable, &out); err != nil {
		t.Fatalf("runBrowserCommand install: %v", err)
	}
	paths := manifestPaths(configDir)
	wantOut := strings.Join(paths, "\n") + "\n"
	if out.String() != wantOut {
		t.Fatalf("stdout = %q, want %q", out.String(), wantOut)
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			t.Errorf("manifest %s: %v", path, err)
			continue
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("manifest %s mode = %o, want 600", path, info.Mode().Perm())
		}
	}
	wrapper := filepath.Join(configDir, "fazai", "browser-host")
	info, err := os.Stat(wrapper)
	if err != nil {
		t.Fatalf("wrapper %s: %v", wrapper, err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("wrapper %s mode = %o, want 700", wrapper, info.Mode().Perm())
	}
}

func TestRunBrowserCommandInstallsSingleBrowser(t *testing.T) {
	tests := []struct {
		name string
		dir  string
		args []string
	}{
		{name: "chrome", dir: "google-chrome", args: []string{"install", "--browser", "chrome"}},
		{name: "chromium", dir: "chromium", args: []string{"install", "--browser=chromium"}},
		{name: "helium", dir: "net.imput.helium", args: []string{"install", "--browser", "helium"}},
		{name: "brave", dir: filepath.Join("BraveSoftware", "Brave-Browser"), args: []string{"install", "--browser", "brave"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			executable := writeTestExecutable(t, root)
			configDir := filepath.Join(root, "config")
			var out bytes.Buffer
			if err := runBrowserCommand(tt.args, configDir, executable, &out); err != nil {
				t.Fatalf("runBrowserCommand %q: %v", tt.args, err)
			}
			want := filepath.Join(configDir, tt.dir, "NativeMessagingHosts", "com.fazai.browser.json")
			if out.String() != want+"\n" {
				t.Fatalf("stdout = %q, want %q", out.String(), want+"\n")
			}
			for _, path := range manifestPaths(configDir) {
				_, err := os.Stat(path)
				if path == want {
					if err != nil {
						t.Errorf("expected manifest %s: %v", path, err)
					}
					continue
				}
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("unexpected manifest %s: stat error = %v", path, err)
				}
			}
		})
	}
}

// A later browser failing must still print the manifest written before it.
func TestRunBrowserCommandPrintsPathsOnPartialError(t *testing.T) {
	dir := t.TempDir()
	executable := writeTestExecutable(t, dir)
	configDir := filepath.Join(dir, "config")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A regular file where the chromium config directory belongs makes the second manifest fail.
	if err := os.WriteFile(filepath.Join(configDir, "chromium"), []byte("not a directory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := runBrowserCommand([]string{"install"}, configDir, executable, &out)
	if err == nil {
		t.Fatal("runBrowserCommand succeeded with a blocked chromium directory")
	}
	if !strings.Contains(err.Error(), "browser install") {
		t.Fatalf("error = %q, want browser install context", err)
	}
	paths := manifestPaths(configDir)
	wantOut := paths[0] + "\n"
	if out.String() != wantOut {
		t.Fatalf("stdout = %q, want %q", out.String(), wantOut)
	}
	if _, statErr := os.Stat(paths[0]); statErr != nil {
		t.Errorf("first manifest %s: %v", paths[0], statErr)
	}
	if _, statErr := os.Stat(paths[2]); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("helium manifest was written despite the error: %v", statErr)
	}
}

func TestRunBrowserCommandHelpAndErrors(t *testing.T) {
	t.Run("help prints usage", func(t *testing.T) {
		dir := t.TempDir()
		configDir := filepath.Join(dir, "config")
		var out bytes.Buffer
		if err := runBrowserCommand([]string{"install", "--help"}, configDir, writeTestExecutable(t, dir), &out); err != nil {
			t.Fatalf("help: %v", err)
		}
		if out.String() != browserUsage+"\n" {
			t.Fatalf("stdout = %q, want %q", out.String(), browserUsage+"\n")
		}
		if _, err := os.Stat(configDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("help created config dir: %v", err)
		}
	})

	t.Run("invalid browser writes nothing", func(t *testing.T) {
		dir := t.TempDir()
		configDir := filepath.Join(dir, "config")
		var out bytes.Buffer
		err := runBrowserCommand([]string{"install", "--browser", "safari"}, configDir, writeTestExecutable(t, dir), &out)
		if err == nil {
			t.Fatal("invalid browser succeeded")
		}
		if out.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", out.String())
		}
		if _, statErr := os.Stat(configDir); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("invalid browser created config dir: %v", statErr)
		}
	})

	t.Run("missing executable writes nothing", func(t *testing.T) {
		dir := t.TempDir()
		configDir := filepath.Join(dir, "config")
		var out bytes.Buffer
		err := runBrowserCommand([]string{"install"}, configDir, filepath.Join(dir, "missing-fazai"), &out)
		if err == nil {
			t.Fatal("missing executable succeeded")
		}
		if out.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", out.String())
		}
		if _, statErr := os.Stat(configDir); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("missing executable created config dir: %v", statErr)
		}
	})

	t.Run("stdout error is reported", func(t *testing.T) {
		dir := t.TempDir()
		configDir := filepath.Join(dir, "config")
		err := runBrowserCommand([]string{"install", "--browser", "chrome"}, configDir, writeTestExecutable(t, dir), failingWriter{})
		if err == nil {
			t.Fatal("runBrowserCommand succeeded with a failing stdout")
		}
		if !strings.Contains(err.Error(), "print manifest path") {
			t.Fatalf("error = %q, want print manifest path context", err)
		}
	})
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
