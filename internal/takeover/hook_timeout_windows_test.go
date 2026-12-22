package takeover

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys/wintest"
)

// keybdInput mirrors INPUT holding a KEYBDINPUT. ABI (winuser.h): DWORD type, then the union at
// offset 8 on 64-bit (MOUSEINPUT, its largest member, is 32 bytes): WORD wVk, WORD wScan, DWORD
// dwFlags, DWORD time, ULONG_PTR dwExtraInfo. 40 bytes on amd64 and arm64.
type keybdInput struct {
	typ   uint32
	_     uint32
	vk    uint16
	scan  uint16
	flags uint32
	time  uint32
	_     uint32
	extra uintptr
	_     [8]byte
}

const (
	inputKeyboard  = 1
	keyeventfKeyUp = 0x0002
	vkF24          = 0x87 // no default action anywhere
)

var procSendInput = user32.NewProc("SendInput")

func sendProbeKey(t *testing.T) {
	t.Helper()
	in := [2]keybdInput{
		{typ: inputKeyboard, vk: vkF24},
		{typ: inputKeyboard, vk: vkF24, flags: keyeventfKeyUp},
	}
	// ABI: &in is a live array of two INPUTs of the size passed; SendInput returns how many it queued.
	n, _, err := procSendInput.Call(uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
	if n != uintptr(len(in)) {
		t.Fatalf("SendInput queued %d of %d: %v", n, len(in), err)
	}
}

// capturingHooks is the real backend, keeping each session so a test can reach its hooks.
type capturingHooks struct{ sess *atomic.Pointer[winSession] }

func (c capturingHooks) start(sink *hookSink) hookSession {
	s := winHooks{}.start(sink).(*winSession)
	c.sess.Store(s)
	return s
}

// TestLiveHooksComeBack checks the watcher gets a working keyboard hook back after losing it, with
// the real hooks: after Windows removes it (simulated by unhooking it from its own callback, which
// is what Windows does to a hook that timed out), both within the rearm period and at once when a
// turn asks; and after a callback stalls past LowLevelHooksTimeout, at once. It injects F24 presses
// (FAZAI_LIVE_WIN32_INPUT=1, in a disposable VM only) and counts them in a wrapper around the real
// callback, since the sink drops injected input. The callbacks are created once per process, so
// run this test in its own `go test -run`.
func TestLiveHooksComeBack(t *testing.T) {
	requireLiveWin32(t)
	wintest.RequireLiveInput(t)
	if unsafe.Sizeof(uintptr(0)) == 8 && unsafe.Sizeof(keybdInput{}) != 40 {
		t.Fatalf("INPUT is %d bytes, want 40", unsafe.Sizeof(keybdInput{}))
	}
	var sess atomic.Pointer[winSession]
	var probes, stall atomic.Int64
	var drop atomic.Bool
	wrapped := false
	callbacksOnce.Do(func() {
		wrapped = true
		keyboardCallback = windows.NewCallback(func(code, wParam uintptr, info *kbdLLHookStruct) uintptr {
			if d := stall.Swap(0); d > 0 {
				time.Sleep(time.Duration(d))
			}
			if drop.Swap(false) {
				// On the hook thread, the only one that may touch its hooks.
				procUnhookWindowsHookEx.Call(sess.Load().hooks.keyboard)
			}
			if int32(code) == hcAction && info != nil && info.vkCode == vkF24 {
				probes.Add(1)
			}
			return keyboardProc(code, wParam, info)
		})
		mouseCallback = windows.NewCallback(mouseProc)
	})
	if !wrapped {
		t.Skip("the hook callbacks already exist in this process; run this test on its own")
	}
	// A replacement that can't remove the old hook says so: that is how the test knows the hook
	// had really been removed.
	var gone atomic.Int64
	prev := slog.Default()
	// Not over prev's handler: while a custom default is set, that one writes back through it.
	slog.SetDefault(slog.New(warnCounter{&gone, slog.NewTextHandler(os.Stderr, nil)}))
	defer slog.SetDefault(prev)

	h := newHookRunner(capturingHooks{&sess})
	h.stall = time.Minute // the stall is on purpose: the watchdog must not end the run
	ctx, cancel := context.WithCancel(context.Background())
	healthy := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- h.run(ctx, func(Event) {}, func(hl Health) {
			if hl.OK() {
				select {
				case healthy <- struct{}{}:
				default:
				}
			}
		})
	}()
	defer func() {
		cancel()
		if err := <-done; err != context.Canceled {
			t.Errorf("run: %v, want a clean stop", err)
		}
	}()
	select {
	case <-healthy:
	case err := <-done:
		t.Fatalf("run ended: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the hooks didn't start")
	}

	// heard presses F24 every 50 ms until the hook sees one or within ends.
	heard := func(within time.Duration) (time.Duration, bool) {
		start := time.Now()
		before := probes.Load()
		for time.Since(start) < within {
			sendProbeKey(t)
			time.Sleep(50 * time.Millisecond)
			if probes.Load() > before {
				return time.Since(start), true
			}
		}
		return within, false
	}
	// lose has the next callback unhook its own hook and checks the hook is gone.
	lose := func() {
		t.Helper()
		if _, ok := heard(time.Second); !ok {
			t.Fatal("the hook doesn't see injected keys")
		}
		drop.Store(true)
		sendProbeKey(t)
		if after, ok := heard(150 * time.Millisecond); ok {
			t.Fatalf("the hook still sees keys %v after it was removed", after)
		}
	}

	// As a turn starts, with the hook in: the fresh hooks work, the old ones came off cleanly.
	New().Rearm()
	time.Sleep(3 * hookPulse)
	if _, ok := heard(time.Second); !ok || gone.Load() != 0 {
		t.Fatalf("after a requested rearm: heard %v, %d old hooks already gone", ok, gone.Load())
	}

	lose()
	after, ok := heard(hookRearm + 2*time.Second)
	if !ok {
		t.Fatalf("a removed hook didn't come back within %v", hookRearm+2*time.Second)
	}
	if gone.Load() != 1 {
		t.Fatalf("%d replaced hooks were found gone, want 1", gone.Load())
	}
	t.Logf("a removed hook was back %v later, on the periodic rearm", after)

	lose()
	New().Rearm()
	if after, ok = heard(time.Second); !ok {
		t.Fatal("a requested rearm didn't bring a removed hook back within 1s")
	}
	t.Logf("a requested rearm brought a removed hook back %v later", after)

	stall.Store(int64(2 * time.Second))
	sendProbeKey(t) // blocks while the callback stalls, until the system gives up on it
	time.Sleep(2 * time.Second)
	if after, ok = heard(time.Second); !ok {
		t.Fatal("the hook didn't work within 1s of the end of a 2s stall")
	}
	t.Logf("the hook worked %v after a 2s stall (Windows had removed it: %v)", after, gone.Load() > 2)
}

// warnCounter counts the warnings about a replaced hook that was already gone.
type warnCounter struct {
	n *atomic.Int64
	slog.Handler
}

func (w warnCounter) Handle(ctx context.Context, r slog.Record) error {
	if strings.Contains(r.Message, "couldn't remove the replaced hook") {
		w.n.Add(1)
	}
	return w.Handler.Handle(ctx, r)
}
