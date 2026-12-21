package main

// Browser integration commands: `fazai browser install` registers the native messaging host for
// the extension's browsers, and `fazai browser-host` is the host Chromium starts: through the
// per-user wrapper on Linux, as fazai.exe with the extension origin first on Windows. The daemon
// starts neither; the extension connects to the running daemon.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/nathabonfim59/fazai/internal/browser"
	"github.com/nathabonfim59/fazai/internal/ipc"
)

// browserUsage is the `fazai browser install` usage line for this platform's browsers, followed
// by any platform note on what the names share.
var browserUsage = "usage: fazai browser install [--browser " + strings.Join(browser.InstallBrowsers(), "|") + "|all]" + browserInstallNote

// installFunc is browser.Install; tests pass a fake so nothing outside a fixture is written.
type installFunc func(root, executable, browser string) ([]string, error)

// runBrowser handles `fazai browser ...`. The executable is resolved here so the host manifest
// points at the running binary; browser.Install resolves links and validates it.
func runBrowser(args []string) error {
	executable, err := os.Executable()
	if err != nil {
		return fmt.Errorf("browser: locate the fazai executable: %w", err)
	}
	// An empty root lets browser.Install pick the platform default: the XDG config fallback on
	// Linux, the LocalAppData known folder on Windows.
	return runBrowserCommand(args, "", executable, os.Stdout, browser.Install)
}

// runBrowserCommand parses the arguments and installs the native host for executable and
// browser below root. Each path or registry key returned by install is printed before any
// partial error is returned, so a failed later browser does not hide the writes that succeeded.
func runBrowserCommand(args []string, root, executable string, stdout io.Writer, install installFunc) error {
	name, help, err := parseBrowserArgs(args)
	if err != nil {
		return err
	}
	if help {
		if _, err := fmt.Fprintln(stdout, browserUsage); err != nil {
			return fmt.Errorf("browser install: print usage: %w", err)
		}
		return nil
	}
	paths, err := install(root, executable, name)
	for _, path := range paths {
		if _, werr := fmt.Fprintln(stdout, path); werr != nil && err == nil {
			err = fmt.Errorf("browser install: print manifest path: %w", werr)
		}
	}
	return err
}

// parseBrowserArgs parses `install [--browser <name>|all]` for the names browser.Install takes
// on this platform. help is true when the flags asked for usage instead of an install.
func parseBrowserArgs(args []string) (name string, help bool, err error) {
	if len(args) == 0 {
		return "", false, errors.New("browser needs a command\n\n" + browserUsage)
	}
	if args[0] != "install" {
		return "", false, fmt.Errorf("unknown browser command %q\n\n%s", args[0], browserUsage)
	}
	fs := flag.NewFlagSet("browser install", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	name = "all"
	fs.StringVar(&name, "browser", "all", "browser to install the host for")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return "", true, nil
		}
		return "", false, fmt.Errorf("browser install: %w", err)
	}
	if fs.NArg() > 0 {
		return "", false, fmt.Errorf("browser install: unexpected argument %q", fs.Arg(0))
	}
	names := browser.InstallBrowsers()
	if name == "all" || slices.Contains(names, name) {
		return name, false, nil
	}
	return "", false, fmt.Errorf("browser install: --browser must be %s or all, not %q", strings.Join(names, ", "), name)
}

// runBrowserHost is Chromium's native messaging host entry point. Chromium passes the extension
// origin as the first argument and may add its own arguments after it (checkHostArgs says which
// this platform accepts); the host accepts only that origin and speaks the native messaging
// framing on stdin and stdout, so nothing else is logged to stdout.
func runBrowserHost(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return browserHost(ctx, args, os.Stdin, os.Stdout, ipc.SocketPath(), browser.RunHost)
}

type browserHostFunc func(ctx context.Context, origin string, in io.Reader, out io.Writer, socket string) error

// browserHost validates the arguments and forwards the origin, streams and daemon socket to the
// native host runner. Arguments are refused before anything is read, written or dialed.
func browserHost(ctx context.Context, args []string, in io.Reader, out io.Writer, socket string, run browserHostFunc) error {
	if len(args) == 0 {
		return errors.New("browser-host needs the extension origin as its first argument")
	}
	if err := checkHostArgs(args); err != nil {
		return err
	}
	return run(ctx, args[0], in, out, socket)
}
