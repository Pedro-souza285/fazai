package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// On Windows launch_app, open_url and the clipboard tools need no helper program: fazai calls the
// shell and the clipboard itself, through winDesktop. When an Exec.Runner is injected (tests; no
// production wiring sets one) the same actions go to it as pseudo commands instead, so a test sees
// exactly what would run and nothing reaches the user's real desktop. A real runner handed one of
// these names fails to start it: the names are not files, so the action fails closed.
const (
	helperOpen         = "fazai-win32:open"
	helperClipboardGet = "fazai-win32:clipboard-get"
	helperClipboardSet = "fazai-win32:clipboard-set"
)

// winDesktop is everything the Windows app and clipboard tools ask of the OS. Tests replace winOS.
type winDesktop interface {
	programLocator
	// shellOpen asks the shell to open file (an absolute .exe, a shell:AppsFolder ID or an http(s)
	// URL) with dir as the working directory of what it starts. It checks ctx last thing before
	// ShellExecute, which itself cannot be interrupted.
	shellOpen(ctx context.Context, file, dir string) error
	readClipboard() (text string, dropped int64, err error)
	// writeClipboard stops while waiting for a busy clipboard when ctx ends, leaving it untouched;
	// once it has emptied the clipboard it finishes the transfer.
	writeClipboard(ctx context.Context, text string) error
}

var winOS winDesktop = realWinDesktop{}

const (
	// clipboardGrace bounds the wait for a clipboard call past its own timeout.
	clipboardGrace = time.Second
)

func (r *Registry) helperInjected() bool { return r.deps.Exec.Runner != nil }

// shellOpenTarget opens target through the shell, or hands it to the injected Runner. what names
// the target in error text; hint says what usually causes a failure the shell reports.
func (r *Registry) shellOpenTarget(ctx context.Context, tool, target, what, hint string) error {
	if r.helperInjected() {
		return r.runHelper(ctx, helper{tool: tool, argv: []string{helperOpen, target}, timeout: helperTimeout, hint: hint})
	}
	dir, err := r.cmdDir()
	if err != nil {
		return err
	}
	osys := winOS // read once, before the call's goroutine starts
	o := inProcess(ctx, helperTimeout, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, osys.shellOpen(ctx, target, dir)
	})
	switch {
	case o.stop == nil && o.err != nil:
		return fmt.Errorf("tools: %s: %w%s", tool, o.err, hint)
	case o.stop == nil:
		return nil
	case errors.Is(o.stop, errWinBusy):
		return fmt.Errorf("tools: %s: %w", tool, o.stop)
	case errors.Is(o.stop, errTimedOut):
		return fmt.Errorf("tools: %s: the shell did not answer within %s; %s may still open", tool, helperTimeout, what)
	case o.returned && o.err == nil:
		return fmt.Errorf("%w (%s had already been opened)", o.stop, what)
	case o.returned:
		return o.stop // fn saw the cancel or failed: nothing was opened
	default:
		return fmt.Errorf("%w (%s may still open)", o.stop, what)
	}
}

// clipboardRead returns the clipboard's text, bounded by maxClipboardBytes; empty means no text.
func (r *Registry) clipboardRead(ctx context.Context) (text []byte, dropped int64, err error) {
	if r.helperInjected() {
		c, err := r.newCmd([]string{helperClipboardGet}, nil, maxClipboardBytes)
		if err != nil {
			return nil, 0, err
		}
		res, timedOut, err := r.execute(ctx, c, clipboardTimeout)
		switch {
		case err != nil:
			return nil, 0, failure(ctx, "clipboard_get", err)
		case timedOut:
			return nil, 0, fmt.Errorf("tools: clipboard_get: %s did not finish within %s", helperClipboardGet, clipboardTimeout)
		case res.ExitCode != 0:
			return nil, 0, fmt.Errorf("tools: clipboard_get: %s failed (exit %d): %s", helperClipboardGet, res.ExitCode, snippet(res.Stderr))
		}
		return res.Stdout, res.StdoutDropped, nil
	}
	type got struct {
		text    string
		dropped int64
	}
	osys := winOS
	o := inProcess(ctx, clipboardTimeout+clipboardGrace, func(context.Context) (got, error) {
		s, d, err := osys.readClipboard()
		return got{s, d}, err
	})
	switch {
	case o.stop != nil && errors.Is(o.stop, errTimedOut):
		return nil, 0, fmt.Errorf("tools: clipboard_get: the clipboard did not answer within %s", clipboardTimeout+clipboardGrace)
	case errors.Is(o.stop, errWinBusy):
		return nil, 0, fmt.Errorf("tools: clipboard_get: %w", o.stop)
	case o.stop != nil:
		return nil, 0, o.stop // canceled: a read has no effect to report
	case errors.Is(o.err, winsys.ErrClipboardEmpty):
		return nil, 0, nil
	case o.err != nil:
		return nil, 0, fmt.Errorf("tools: clipboard_get: %w", o.err)
	}
	return []byte(o.val.text), o.val.dropped, nil
}

// clipboardWrite replaces the clipboard with text, or hands it to the injected Runner on stdin.
func (r *Registry) clipboardWrite(ctx context.Context, text string) error {
	if r.helperInjected() {
		return r.runHelper(ctx, helper{tool: "clipboard_set", argv: []string{helperClipboardSet},
			stdin: []byte(text), timeout: clipboardTimeout})
	}
	osys := winOS
	o := inProcess(ctx, clipboardTimeout+clipboardGrace, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, osys.writeClipboard(ctx, text)
	})
	switch {
	case o.stop == nil && o.err != nil:
		return fmt.Errorf("tools: clipboard_set: %w", o.err)
	case o.stop == nil:
		return nil
	case errors.Is(o.stop, errWinBusy):
		return fmt.Errorf("tools: clipboard_set: %w", o.stop)
	case errors.Is(o.stop, errTimedOut):
		return fmt.Errorf("tools: clipboard_set: the clipboard did not answer within %s; it may still be replaced", clipboardTimeout+clipboardGrace)
	case o.returned && o.err == nil:
		return fmt.Errorf("%w (the clipboard had already been replaced)", o.stop)
	case o.returned && !errors.Is(o.err, context.Canceled) && !errors.Is(o.err, context.DeadlineExceeded):
		return errors.Join(o.stop, fmt.Errorf("tools: clipboard_set: %w", o.err))
	case o.returned:
		return o.stop // stopped before touching the clipboard
	default:
		return fmt.Errorf("%w (the clipboard may still be replaced)", o.stop)
	}
}

// realWinDesktop is winDesktop on the real system.
type realWinDesktop struct{}

const appPathsKey = `Software\Microsoft\Windows\CurrentVersion\App Paths\`

// appPaths reads the App Paths default values for exe, per user first. Read-only: the keys are
// opened with QUERY_VALUE and nothing is ever written.
func (realWinDesktop) appPaths(exe string) []string {
	var out []string
	for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		if v, ok := readAppPath(root, appPathsKey+exe); ok {
			out = append(out, v)
		}
	}
	return out
}

func readAppPath(root registry.Key, path string) (string, bool) {
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return "", false
	}
	defer k.Close()
	v, typ, err := k.GetStringValue("")
	if err != nil {
		return "", false
	}
	if typ == registry.EXPAND_SZ {
		if v, err = registry.ExpandString(v); err != nil {
			return "", false
		}
	}
	return v, true
}

// systemDirs returns System32 and the system Windows directory. GetSystemWindowsDirectory, not
// GetWindowsDirectory: on a multi-user (Terminal Services) system the latter can be a per-user
// folder.
func (realWinDesktop) systemDirs() []string {
	var out []string
	if d, err := windows.GetSystemDirectory(); err == nil {
		out = append(out, d)
	}
	if d, err := windows.GetSystemWindowsDirectory(); err == nil {
		out = append(out, d)
	}
	return out
}

func (realWinDesktop) pathDirs() []string {
	return filepath.SplitList(os.Getenv("PATH"))
}

func (realWinDesktop) regularFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// shellOpen calls ShellExecuteW with the "open" verb and no parameters. COM is initialized
// apartment-threaded on a locked thread first, as ShellExecute's documentation asks, because the
// shell may hand the call to COM-based extensions.
func (realWinDesktop) shellOpen(ctx context.Context, file, dir string) error {
	verb, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	f, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return err
	}
	d, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	switch err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE); {
	case err == nil, errors.Is(err, syscall.Errno(1)): // S_OK, S_FALSE: balance with CoUninitialize
		defer windows.CoUninitialize()
	case errors.Is(err, syscall.Errno(windows.RPC_E_CHANGED_MODE)):
		// The thread is already in another apartment; ShellExecute works there too.
	default:
		return fmt.Errorf("initialize COM: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := windows.ShellExecute(0, verb, f, nil, d, windows.SW_SHOWNORMAL); err != nil {
		return fmt.Errorf("ShellExecute: %w", err)
	}
	return nil
}

func (realWinDesktop) readClipboard() (string, int64, error) {
	return winsys.ReadClipboardText(clipboardTimeout, maxClipboardBytes)
}

func (realWinDesktop) writeClipboard(ctx context.Context, text string) error {
	return winsys.WriteClipboardTextContext(ctx, clipboardTimeout, text)
}
