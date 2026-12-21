package health

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/takeover"
)

// linuxHints are phrases that only make sense on Linux; no Windows takeover result may carry them.
var linuxHints = []string{"/dev/input", "usermod", "input group", "systemctl", "log out"}

func noLinuxHint(t *testing.T, r Result) {
	t.Helper()
	for _, h := range linuxHints {
		if strings.Contains(r.Summary, h) || strings.Contains(r.Fix, h) {
			t.Fatalf("Linux hint %q in Windows result %+v", h, r)
		}
	}
}

// failingWatcher reports fault, as the hook runner does when the hooks can't be installed, and
// returns err.
func failingWatcher(fault string, err error) *fakeWatcher {
	return &fakeWatcher{run: func(_ context.Context, _ func(takeover.Event), report func(takeover.Health)) error {
		report(takeover.Health{Fault: fault})
		return err
	}}
}

func TestTakeoverWindowsHookAccessDenied(t *testing.T) {
	cause := fmt.Errorf("install keyboard hook: %w", windows.ERROR_ACCESS_DENIED)
	w := failingWatcher("takeover: "+cause.Error(), fmt.Errorf("takeover: %w", cause))
	r := checkTakeover(context.Background(), w, true)
	if r.Status != Failed || !r.Required || !strings.Contains(r.Summary, "didn't let fazai watch") ||
		!strings.Contains(r.Fix, "signed-in desktop session") {
		t.Fatalf("%+v", r)
	}
	noLinuxHint(t, r)
}

func TestTakeoverWindowsAccessDeniedFromFaultAlone(t *testing.T) {
	w := failingWatcher("takeover: install mouse hook: Access is denied.", errors.New("stopped"))
	if r := checkTakeover(context.Background(), w, true); !strings.Contains(r.Summary, "didn't let fazai watch") {
		t.Fatalf("%+v", r)
	}
}

// The Linux permission sentinel and its /dev/input wording must not leak a Linux fix on Windows.
func TestTakeoverWindowsNeverGivesLinuxFixes(t *testing.T) {
	cases := []*fakeWatcher{
		failingWatcher("takeover: the input hooks didn't start in time", errors.New("takeover: the input hooks didn't start in time")),
		failingWatcher("takeover: the input hook thread stopped", errors.New("takeover: the input hook thread stopped")),
		failingWatcher("takeover: permission denied reading /dev/input", takeover.ErrPermission),
		failingWatcher("", errors.New("stopped")),
	}
	for i, w := range cases {
		r := checkTakeover(context.Background(), w, true)
		if r.Status != Failed {
			t.Fatalf("case %d: %+v", i, r)
		}
		noLinuxHint(t, r)
	}
}

func TestTakeoverWindowsBusyWatcher(t *testing.T) {
	const fault = "takeover: another watcher is running or still stopping"
	r := checkTakeover(context.Background(), failingWatcher(fault, errors.New(fault)), false)
	if r.Status != Failed || r.Required || !strings.Contains(r.Fix, "still stopping") || r.Detail != fault {
		t.Fatalf("%+v", r)
	}
	noLinuxHint(t, r)
}

func TestTakeoverWindowsCancelledBeforeReport(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	w := &fakeWatcher{run: func(ctx context.Context, _ func(takeover.Event), _ func(takeover.Health)) error {
		cancel()
		<-ctx.Done()
		return ctx.Err()
	}}
	r := checkTakeover(ctx, w, true)
	if r.Status != Failed || !strings.Contains(r.Summary, "didn't start in time") || !w.stopped.Load() {
		t.Fatalf("%+v", r)
	}
	noLinuxHint(t, r)
}
