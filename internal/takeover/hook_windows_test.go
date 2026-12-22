package takeover

import (
	"context"
	"os"
	"runtime"
	"testing"
	"time"
	"unsafe"
)

// TestHookABILayout pins the Go mirrors to the documented Win32 layouts for each architecture
// fazai builds for, sizes and the offsets the callbacks read.
func TestHookABILayout(t *testing.T) {
	type layout struct {
		kbd, kbdFlags, kbdExtra    uintptr
		mouse, mouseFlags, msExtra uintptr
		msg, msgWParam, msgTime    uintptr
	}
	want := map[string]layout{
		"amd64": {24, 8, 16, 32, 12, 24, 48, 16, 32},
		"arm64": {24, 8, 16, 32, 12, 24, 48, 16, 32},
		"386":   {20, 8, 16, 24, 12, 20, 28, 8, 16},
	}
	w, ok := want[runtime.GOARCH]
	if !ok {
		t.Skipf("no documented layout recorded for %s", runtime.GOARCH)
	}
	var k kbdLLHookStruct
	var m msLLHookStruct
	var g winMsg
	got := layout{
		unsafe.Sizeof(k), unsafe.Offsetof(k.flags), unsafe.Offsetof(k.extraInfo),
		unsafe.Sizeof(m), unsafe.Offsetof(m.flags), unsafe.Offsetof(m.extraInfo),
		unsafe.Sizeof(g), unsafe.Offsetof(g.wParam), unsafe.Offsetof(g.time),
	}
	if got != w {
		t.Fatalf("layout %+v, want %+v", got, w)
	}
}

// TestRunnerUsesNativeHooks checks New wires the real backend with the documented timings,
// without installing anything.
func TestRunnerUsesNativeHooks(t *testing.T) {
	r := New()
	if _, ok := r.hooks.backend.(winHooks); !ok {
		t.Fatalf("backend %T, want winHooks", r.hooks.backend)
	}
	if r.hooks.heartbeat != hookHeartbeat || r.hooks.stall != hookStall || r.hooks.now == nil {
		t.Fatalf("runner %+v", r.hooks)
	}
}

// requireLiveWin32 gates tests that install the real hooks. They only observe input and never
// inject any, but they still belong in a disposable Windows VM (Windows Sandbox), never on a
// developer's own desktop: set FAZAI_LIVE_WIN32=1 there.
func requireLiveWin32(t *testing.T) {
	t.Helper()
	if os.Getenv("FAZAI_LIVE_WIN32") != "1" {
		t.Skip("installs real input hooks; set FAZAI_LIVE_WIN32=1 in a disposable Windows VM")
	}
}

// TestLiveHooks installs the real hooks twice in a row, checks they report healthy with a
// heartbeat and come off cleanly, so a restart works.
func TestLiveHooks(t *testing.T) {
	requireLiveWin32(t)
	for round := 0; round < 2; round++ {
		ctx, cancel := context.WithTimeout(context.Background(), 650*time.Millisecond)
		var reports []Health
		err := New().Run(ctx, func(Event) {}, func(h Health) { reports = append(reports, h) })
		cancel()
		if err != context.DeadlineExceeded {
			t.Fatalf("round %d: run returned %v, want a clean deadline", round, err)
		}
		if len(reports) < 2 {
			t.Fatalf("round %d: reports %+v, want a start report and a heartbeat", round, reports)
		}
		for _, h := range reports {
			if !h.OK() {
				t.Fatalf("round %d: unhealthy report %+v", round, h)
			}
		}
		if activeHooks.Load() != nil {
			t.Fatalf("round %d: the hooks are still owned", round)
		}
	}
}

// TestLiveHookLoopObservesQuitWithoutWMQuit checks the fallback for a failed PostThreadMessage:
// with quit set and no WM_QUIT posted, the pulse timer still ends the loop and the hooks come off.
func TestLiveHookLoopObservesQuitWithoutWMQuit(t *testing.T) {
	requireLiveWin32(t)
	sink := newHookSink(time.Now)
	if !activeHooks.CompareAndSwap(nil, sink) {
		t.Fatal("the hooks are already owned")
	}
	sess := winHooks{}.start(sink).(*winSession)
	// Whatever path the test leaves by, the session is stopped the way production stops it:
	// WM_QUIT with retries, a bounded wait, and the hooks owned until the thread has exited.
	defer func() {
		if err := newHookRunner(winHooks{}).release(sess, sink); err != nil {
			t.Errorf("release: %v", err)
		}
	}()
	select {
	case err := <-sess.ready():
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(hookStartTimeout):
		t.Fatal("the hooks didn't start")
	}
	sess.mu.Lock()
	sess.quit = true // as stop does, minus the post
	sess.mu.Unlock()
	select {
	case <-sess.done():
	case <-time.After(10 * hookPulse):
		t.Fatal("the loop ignored quit until WM_QUIT")
	}
	if err := sess.err(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
}

// TestRunnerCanRearm pins what the daemon looks for to renew the hooks as a turn starts, and that
// every user32 entry point the hook thread calls resolves. Nothing is installed.
func TestRunnerCanRearm(t *testing.T) {
	var r interface{ Rearm() } = New()
	r.Rearm() // no watcher runs: nothing happens
	if err := findHookProcs(); err != nil {
		t.Fatal(err)
	}
}
