//go:build linux

package wayland

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/wl/wire"
)

// fakeCompositor speaks just enough Wayland to stand in for niri/sway: it advertises a seat, the
// virtual input managers and two outputs, and records every virtual input request.
type fakeCompositor struct {
	t       *testing.T
	mu      sync.Mutex
	ifaces  map[uint32]string // client object id -> interface
	outputs map[uint32]int    // wl_output object id -> output index
	ptrOut  map[uint32]int    // virtual pointer id -> output index
	events  []string
	keymaps []string
	vpVer   uint32
	stall   atomic.Bool // stop answering wl_display.sync (a wedged compositor)
	// imMode, when set, advertises zwp_input_method_manager_v2: "active" activates a new input
	// method at once (a text field has focus), "idle" never does, "unavailable" refuses it.
	imMode  string      // guarded by mu
	hotplug atomic.Bool // announce hotplugOutput (global 9) before answering the next sync
}

// hotplugOutput is plugged in at runtime by setting fakeCompositor.hotplug.
var hotplugOutput = fakeOutput{"HDMI-A-1", -1920, 0, 1920, 1080}

type fakeOutput struct {
	name       string
	x, y, w, h int32
}

var fakeOutputs = []fakeOutput{
	{"eDP-1", 0, 0, 1536, 960},
	{"DP-7", 1536, -26, 3440, 1440},
}

func startFakeCompositor(t *testing.T, vpVersion uint32) *fakeCompositor {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "wayland-test")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	t.Setenv("WAYLAND_DISPLAY", path)
	fc := &fakeCompositor{t: t, ifaces: map[uint32]string{}, outputs: map[uint32]int{}, ptrOut: map[uint32]int{}, vpVer: vpVersion}
	go func() {
		for {
			c, err := l.AcceptUnix()
			if err != nil {
				return
			}
			go fc.serve(c)
		}
	}()
	return fc
}

func (fc *fakeCompositor) log(format string, args ...any) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.events = append(fc.events, strings.TrimSpace(sprintf(format, args...)))
}

func (fc *fakeCompositor) setIMMode(mode string) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.imMode = mode
}

func (fc *fakeCompositor) Events() []string {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return append([]string(nil), fc.events...)
}

func (fc *fakeCompositor) serve(c *net.UnixConn) {
	defer c.Close()
	var buf []byte
	var fds []int
	var registry uint32
	plugged := false
	send := func(obj uint32, op uint16, a *wire.Args) {
		var p []byte
		if a != nil {
			p = a.Bytes()
		}
		_, _ = c.Write(wire.Encode(obj, op, p))
	}
	for {
		b := make([]byte, 4096)
		oob := make([]byte, 256)
		n, oobn, _, _, err := c.ReadMsgUnix(b, oob)
		if err != nil {
			return
		}
		if oobn > 0 {
			msgs, _ := syscall.ParseSocketControlMessage(oob[:oobn])
			for _, m := range msgs {
				got, _ := syscall.ParseUnixRights(&m)
				fds = append(fds, got...)
			}
		}
		buf = append(buf, b[:n]...)
		for {
			m, rest, ok, err := wire.Parse(buf)
			if err != nil || !ok {
				break
			}
			buf = rest
			r := wire.NewReader(m.Args)
			fc.mu.Lock()
			iface := fc.ifaces[m.Obj]
			fc.mu.Unlock()
			switch {
			case m.Obj == wire.DisplayID && m.Opcode == 1: // get_registry
				reg := r.U32()
				registry = reg
				fc.mu.Lock()
				fc.ifaces[reg] = "wl_registry"
				fc.mu.Unlock()
				globals := []struct {
					iface string
					ver   uint32
				}{{"wl_seat", 7}, {"zwlr_virtual_pointer_manager_v1", fc.vpVer}, {"zwp_virtual_keyboard_manager_v1", 1}, {"wl_output", 4}, {"wl_output", 4}, {"zxdg_output_manager_v1", 3}}
				fc.mu.Lock()
				imMode := fc.imMode
				fc.mu.Unlock()
				if imMode != "" {
					globals = append(globals, struct {
						iface string
						ver   uint32
					}{"zwp_input_method_manager_v2", 1})
				}
				for i, g := range globals {
					send(reg, 0, (&wire.Args{}).U32(uint32(i+1)).Str(g.iface).U32(g.ver))
				}
			case m.Obj == wire.DisplayID && m.Opcode == 0: // sync
				if fc.hotplug.Load() && !plugged && registry != 0 {
					plugged = true
					send(registry, 0, (&wire.Args{}).U32(9).Str("wl_output").U32(4))
				}
				if !fc.stall.Load() {
					send(r.U32(), 0, (&wire.Args{}).U32(0))
				}
			case iface == "wl_registry" && m.Opcode == 0: // bind
				name, ifc, _, id := r.U32(), r.Str(), r.U32(), r.U32()
				fc.mu.Lock()
				fc.ifaces[id] = ifc
				if ifc == "wl_output" {
					fc.outputs[id] = int(name) - 4 // globals 4 and 5; 9 is the hotplugged one
				}
				fc.mu.Unlock()
			case iface == "zxdg_output_manager_v1" && m.Opcode == 1: // get_xdg_output
				id, out := r.U32(), r.U32()
				fc.mu.Lock()
				idx := fc.outputs[out]
				fc.mu.Unlock()
				o := hotplugOutput
				if idx < len(fakeOutputs) {
					o = fakeOutputs[idx]
				}
				send(id, 0, (&wire.Args{}).I32(o.x).I32(o.y))
				send(id, 1, (&wire.Args{}).I32(o.w).I32(o.h))
				send(id, 3, (&wire.Args{}).Str(o.name))
				send(id, 2, nil)
			case iface == "zwlr_virtual_pointer_manager_v1" && m.Opcode == 2: // create with output
				_, out, id := r.U32(), r.U32(), r.U32()
				fc.mu.Lock()
				fc.ifaces[id] = "ptr"
				fc.ptrOut[id] = fc.outputs[out]
				fc.mu.Unlock()
			case iface == "zwlr_virtual_pointer_manager_v1" && m.Opcode == 0: // create (v1)
				_, id := r.U32(), r.U32()
				fc.mu.Lock()
				fc.ifaces[id] = "ptr"
				fc.ptrOut[id] = -1
				fc.mu.Unlock()
			case iface == "zwp_input_method_manager_v2" && m.Opcode == 0: // get_input_method
				_, id := r.U32(), r.U32()
				fc.mu.Lock()
				fc.ifaces[id] = "im"
				fc.mu.Unlock()
				fc.log("im create")
				fc.mu.Lock()
				imMode := fc.imMode
				fc.mu.Unlock()
				switch imMode {
				case "active":
					send(id, 0, nil) // activate
					send(id, 5, nil) // done
				case "unavailable":
					send(id, 6, nil)
				}
			case iface == "im":
				switch m.Opcode {
				case imCommitString:
					fc.log("im text %q", r.Str())
				case imCommit:
					fc.log("im commit %d", r.U32())
				case imDestroy:
					fc.log("im destroy")
				}
			case iface == "zwp_virtual_keyboard_manager_v1" && m.Opcode == 0:
				_, id := r.U32(), r.U32()
				fc.mu.Lock()
				fc.ifaces[id] = "kbd"
				fc.mu.Unlock()
			case iface == "ptr":
				fc.mu.Lock()
				out := fc.ptrOut[m.Obj]
				fc.mu.Unlock()
				switch m.Opcode {
				case vpMotionAbsolute:
					_, x, y, w, h := r.U32(), r.U32(), r.U32(), r.U32(), r.U32()
					fc.log("abs out=%d %.1f,%.1f of %.0fx%.0f", out, float64(x)/64, float64(y)/64, float64(w)/64, float64(h)/64)
				case vpButton:
					_, code, state := r.U32(), r.U32(), r.U32()
					fc.log("button out=%d %#x %d", out, code, state)
				case vpAxisDiscrete:
					_, axis, value, disc := r.U32(), r.U32(), r.I32(), r.I32()
					fc.log("axis %d value=%d discrete=%d", axis, value/256, disc)
				}
			case iface == "kbd":
				switch m.Opcode {
				case vkKeymap:
					_, size := r.U32(), r.U32()
					if len(fds) == 0 {
						fc.t.Errorf("keymap without fd")
						continue
					}
					fd := fds[0]
					fds = fds[1:]
					data := make([]byte, size)
					_, _ = syscall.Pread(fd, data, 0)
					_ = syscall.Close(fd)
					fc.mu.Lock()
					fc.keymaps = append(fc.keymaps, strings.TrimRight(string(data), "\x00"))
					fc.mu.Unlock()
					fc.log("keymap")
				case vkKey:
					_, key, state := r.U32(), r.U32(), r.U32()
					fc.log("key %d %d", key+evdevOffset, state)
				case vkModifiers:
					fc.log("mods %d", r.U32())
				}
			}
		}
	}
}

func sprintf(format string, args ...any) string {
	return strings.TrimSpace(fmtSprintf(format, args...))
}

func newTestExecutor() *Input {
	e := NewInput()
	e.StepDelay = time.Microsecond
	e.GlobalPointer = false // tests pick the pointer path explicitly, whatever NIRI_SOCKET says
	return e
}

func filterEvents(evs []string, prefix ...string) []string {
	var out []string
	for _, e := range evs {
		for _, p := range prefix {
			if strings.HasPrefix(e, p) {
				out = append(out, e)
				break
			}
		}
	}
	return out
}

func TestLinuxExecutorClickLandsOnTheRightOutput(t *testing.T) {
	fc := startFakeCompositor(t, 2)
	e := newTestExecutor()
	var automation []bool
	e.OnActive = func(a bool) { automation = append(automation, a) }

	err := e.Click(context.Background(), desktop.Point{X: 2000, Y: 400}, desktop.ButtonLeft, 1)
	if err != nil {
		t.Fatalf("click: %v", err)
	}
	evs := fc.Events()
	abs := filterEvents(evs, "abs")
	if len(abs) != 1 || abs[0] != "abs out=1 464.0,426.0 of 3440x1440" {
		t.Fatalf("pointer motion %v, want one absolute move to DP-7 at (464,426) output-relative", abs)
	}
	if got := filterEvents(evs, "button"); len(got) != 2 || got[0] != "button out=1 0x110 1" || got[1] != "button out=1 0x110 0" {
		t.Fatalf("buttons %v", got)
	}
	if len(automation) != 2 || !automation[0] || automation[1] {
		t.Fatalf("automation state %v, want [true false]", automation)
	}

	// A later move glides from where Dive left the pointer, crossing to eDP-1.
	if err := e.Move(context.Background(), desktop.Point{X: 100, Y: 100}); err != nil {
		t.Fatal(err)
	}
	abs = filterEvents(fc.Events(), "abs")
	if len(abs) < 3 || abs[len(abs)-1] != "abs out=0 100.0,100.0 of 1536x960" {
		t.Fatalf("glide %v", abs)
	}
}

func TestLinuxExecutorRejectsOffscreenTargets(t *testing.T) {
	startFakeCompositor(t, 2)
	e := newTestExecutor()
	err := e.Click(context.Background(), desktop.Point{X: 100, Y: 1000}, desktop.ButtonLeft, 1)
	if !errors.Is(err, desktop.ErrOffscreen) {
		t.Fatalf("got %v, want offscreen (below eDP-1)", err)
	}
}

func TestLinuxExecutorV1PointerUsesLayoutBox(t *testing.T) {
	fc := startFakeCompositor(t, 1)
	e := newTestExecutor()
	if err := e.Move(context.Background(), desktop.Point{X: 2000, Y: 400}); err != nil {
		t.Fatal(err)
	}
	// Layout box: x 0..4976, y -26..1414.
	if abs := filterEvents(fc.Events(), "abs"); len(abs) != 1 || abs[0] != "abs out=-1 2000.0,426.0 of 4976x1440" {
		t.Fatalf("v1 motion %v", abs)
	}
}

func TestLinuxExecutorScrollDirections(t *testing.T) {
	fc := startFakeCompositor(t, 2)
	e := newTestExecutor()
	if err := e.Scroll(context.Background(), desktop.Point{X: 10, Y: 10}, -2, -3); err != nil {
		t.Fatal(err)
	}
	got := filterEvents(fc.Events(), "axis")
	want := []string{"axis 0 value=-45 discrete=-3", "axis 1 value=-30 discrete=-2"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("axis %v, want %v (negative dy scrolls up)", got, want)
	}
}

func TestLinuxExecutorHotkeyModifiers(t *testing.T) {
	fc := startFakeCompositor(t, 2)
	e := newTestExecutor()
	if err := e.Keys(context.Background(), []string{"ctrl", "shift", "t"}); err != nil {
		t.Fatal(err)
	}
	ctrl, _, _ := baseKeycode("ctrl")
	shift, _, _ := baseKeycode("shift")
	tk, _, _ := baseKeycode("t")
	got := filterEvents(fc.Events(), "key ", "mods")
	want := []string{
		sprintf("key %d 1", ctrl), "mods 4",
		sprintf("key %d 1", shift), "mods 5",
		sprintf("key %d 1", tk), sprintf("key %d 0", tk),
		sprintf("key %d 0", shift), "mods 4",
		sprintf("key %d 0", ctrl), "mods 0",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("hotkey\n got %v\nwant %v", got, want)
	}
}

func TestLinuxExecutorTypesTextInOrderAcrossKeymaps(t *testing.T) {
	fc := startFakeCompositor(t, 2)
	e := newTestExecutor()
	// More distinct characters than one keymap holds, with an early character repeated at the end.
	var b strings.Builder
	b.WriteString("Olá ")
	for r := rune(0x4e00); r < 0x4e00+200; r++ {
		b.WriteRune(r)
	}
	b.WriteString(" é \"Hi!\" ~ok\n")
	text := b.String()
	if err := e.Type(context.Background(), text); err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	keymaps := append([]string(nil), fc.keymaps...)
	fc.mu.Unlock()
	if len(keymaps) < 3 {
		t.Fatalf("expected base + two text keymaps, got %d", len(keymaps))
	}
	// Replay the key presses through the keymaps actually uploaded and compare with the text.
	shiftKC, _, _ := baseKeycode("shift")
	cur := map[uint32][]string{}
	shifted := false
	var typed []string
	for _, ev := range fc.Events() {
		var kc uint32
		switch {
		case ev == "keymap":
			cur = keycodeSyms(keymaps[0])
			keymaps = keymaps[1:]
		case strings.HasPrefix(ev, "mods "):
			var m uint32
			_, _ = sscanf(ev, "mods %d", &m)
			shifted = m&modShift != 0
		case strings.HasPrefix(ev, "key ") && strings.HasSuffix(ev, " 1"):
			_, _ = sscanf(ev, "key %d 1", &kc)
			if kc == shiftKC {
				continue
			}
			syms := cur[kc]
			if shifted && len(syms) > 1 {
				typed = append(typed, syms[1])
			} else if len(syms) > 0 {
				typed = append(typed, syms[0])
			}
		}
	}
	var want []string
	for _, r := range text {
		want = append(want, symForTest(r))
	}
	if strings.Join(typed, " ") != strings.Join(want, " ") {
		t.Fatalf("typed sequence differs from text:\n got %v\nwant %v", typed[:min(12, len(typed))], want[:min(12, len(want))])
	}
}

// keycodeSyms maps keycodes to their keysym names per level from a rendered keymap.
func keycodeSyms(km string) map[uint32][]string {
	out := map[uint32][]string{}
	for _, line := range strings.Split(km, "\n") {
		line = strings.TrimSpace(line)
		var kc uint32
		if n, _ := sscanf(line, "key <K%d>", &kc); n != 1 {
			continue
		}
		i, j := strings.Index(line, "[ "), strings.Index(line, " ]")
		if i < 0 || j < i {
			continue
		}
		out[kc] = strings.Split(line[i+2:j], ", ")
	}
	return out
}

func symForTest(r rune) string {
	if k, ok := baseRuneKeycode(r); ok {
		for _, bk := range xkbBaseKeys {
			if bk.keycode() == k.kc {
				if k.shift {
					return bk.syms[1]
				}
				return bk.syms[0]
			}
		}
	}
	return textKeysymName(r)
}

func TestLinuxExecutorNoVirtualInput(t *testing.T) {
	t.Setenv("WAYLAND_DISPLAY", filepath.Join(t.TempDir(), "missing"))
	e := newTestExecutor()
	if err := e.Move(context.Background(), desktop.Point{X: 1, Y: 1}); err == nil {
		t.Fatal("want an error without a compositor")
	}
}

func fmtSprintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }

func sscanf(s, format string, args ...any) (int, error) { return fmt.Sscanf(s, format, args...) }

func TestScrollRejectsStepsThatWouldOverflow(t *testing.T) {
	t.Setenv("WAYLAND_DISPLAY", filepath.Join(t.TempDir(), "missing")) // must fail before connecting
	e := newTestExecutor()
	for _, n := range []int{1 << 20, -(1 << 20)} {
		err := e.Scroll(context.Background(), desktop.Point{X: 1, Y: 1}, 0, n)
		if err == nil || !strings.Contains(err.Error(), "out of range") {
			t.Fatalf("steps %d: %v", n, err)
		}
	}
}

// A takeover cancels the action's context; a compositor that stopped answering must not keep the
// action (and the input lock) alive for the 2-minute I/O deadline.
func TestCancelWakesBlockedCompositorIO(t *testing.T) {
	fc := startFakeCompositor(t, 2)
	e := newTestExecutor()
	if err := e.Move(context.Background(), desktop.Point{X: 10, Y: 10}); err != nil {
		t.Fatal(err)
	}
	fc.stall.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	err := e.Click(ctx, desktop.Point{X: 20, Y: 20}, desktop.ButtonLeft, 1)
	if err == nil {
		t.Fatal("click on a wedged compositor must fail once cancelled")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("cancelled click took %v", d)
	}
	// The lock is free again and a fresh session works once the compositor answers.
	fc.stall.Store(false)
	if err := e.Move(context.Background(), desktop.Point{X: 30, Y: 30}); err != nil {
		t.Fatalf("input unusable after a cancelled action: %v", err)
	}
	// An already-cancelled context never sends anything.
	before := len(fc.Events())
	if err := e.Keys(ctx, []string{"ctrl", "a"}); err == nil {
		t.Fatal("keys with a cancelled context must fail")
	}
	if got := filterEvents(fc.Events()[before:], "key "); len(got) != 0 {
		t.Fatalf("keys sent after cancel: %v", got)
	}
}

// Under niri the global (v1) pointer is used even when v2 is offered: niri mirrors output-bound
// absolute motion on transformed outputs.
func TestGlobalPointerUsesBoundingBox(t *testing.T) {
	fc := startFakeCompositor(t, 2)
	e := newTestExecutor()
	e.GlobalPointer = true
	if err := e.Move(context.Background(), desktop.Point{X: 10, Y: 10}); err != nil {
		t.Fatal(err)
	}
	abs := filterEvents(fc.Events(), "abs ")
	if len(abs) == 0 {
		t.Fatal("no motion sent")
	}
	for _, ev := range abs {
		if !strings.HasPrefix(ev, "abs out=-1 ") {
			t.Fatalf("motion through an output-bound pointer under GlobalPointer: %v", abs)
		}
	}
}

// An output plugged in between two actions is usable by the very next action: its geometry is
// collected on the reused connection, not only on a fresh session.
func TestHotpluggedOutputUsableOnNextAction(t *testing.T) {
	fc := startFakeCompositor(t, 2)
	e := newTestExecutor()
	if err := e.Move(context.Background(), desktop.Point{X: 10, Y: 10}); err != nil {
		t.Fatal(err)
	}
	fc.hotplug.Store(true)
	if err := e.Click(context.Background(), desktop.Point{X: -100, Y: 50}, desktop.ButtonLeft, 1); err != nil {
		t.Fatalf("click on the hotplugged output: %v", err)
	}
}

func TestTypeCommitsTextThroughAnActiveInputMethod(t *testing.T) {
	fc := startFakeCompositor(t, 2)
	fc.setIMMode("active")
	e := newTestExecutor()
	if err := e.Type(context.Background(), "Olá 🚀🎙️\nsecond\tline"); err != nil {
		t.Fatal(err)
	}
	enter, _, _ := baseKeycode("enter")
	tab, _, _ := baseKeycode("tab")
	got := filterEvents(fc.Events(), "im text", "im commit", "key ")
	want := []string{
		`im text "Olá 🚀🎙️"`, "im commit 1",
		sprintf("key %d 1", enter), sprintf("key %d 0", enter),
		`im text "second"`, "im commit 1",
		sprintf("key %d 1", tab), sprintf("key %d 0", tab),
		`im text "line"`, "im commit 1",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("input method typing\n got %v\nwant %v", got, want)
	}
}

func TestTypeFallsBackToKeysWithoutAnActiveField(t *testing.T) {
	for _, mode := range []string{"idle", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			fc := startFakeCompositor(t, 2)
			fc.setIMMode(mode)
			e := newTestExecutor()
			if err := e.Type(context.Background(), "ok"); err != nil {
				t.Fatal(err)
			}
			if got := filterEvents(fc.Events(), "im text"); len(got) != 0 {
				t.Fatalf("committed text without an active field: %v", got)
			}
			if got := filterEvents(fc.Events(), "key "); len(got) != 4 {
				t.Fatalf("want two key taps, got %v", got)
			}
		})
	}
}

func TestInputMethodIsHeldAcrossActions(t *testing.T) {
	fc := startFakeCompositor(t, 2)
	fc.setIMMode("active")
	e := newTestExecutor()
	for i := 0; i < 2; i++ {
		if err := e.Type(context.Background(), "x"); err != nil {
			t.Fatal(err)
		}
	}
	if got := filterEvents(fc.Events(), "im create", "im destroy"); len(got) != 1 || got[0] != "im create" {
		t.Fatalf("one input method for both actions, still held: %v", got)
	}
	e.releaseInputMethod()
	if err := e.conn.Roundtrip(e.handleEvent); err != nil {
		t.Fatal(err)
	}
	if got := filterEvents(fc.Events(), "im destroy"); len(got) != 1 {
		t.Fatalf("release must destroy the input method: %v", fc.Events())
	}
}

func TestChunkEndKeepsRunesWhole(t *testing.T) {
	s := strings.Repeat("é", 10) // 2 bytes each
	if n := chunkEnd(s, 5); n != 4 {
		t.Fatalf("chunkEnd = %d, want 4", n)
	}
	if n := chunkEnd("abc", 10); n != 3 {
		t.Fatalf("chunkEnd short = %d", n)
	}
}

// waitEvent waits until the compositor has seen an event with the prefix.
func waitEvent(t *testing.T, fc *fakeCompositor, prefix string) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		if len(filterEvents(fc.Events(), prefix)) > 0 {
			return
		}
	}
	t.Fatalf("no %q event: %v", prefix, fc.Events())
}

// A takeover or Esc in the middle of a drag must not leave the button down on the user's desktop.
func TestCanceledDragReleasesTheButton(t *testing.T) {
	for _, global := range []bool{false, true} {
		fc := startFakeCompositor(t, 2)
		e := newTestExecutor()
		e.GlobalPointer = global
		e.StepDelay = 50 * time.Millisecond
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- e.Drag(ctx, desktop.Point{X: 10, Y: 10}, desktop.Point{X: 900, Y: 600}) }()
		waitEvent(t, fc, "button ")
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("global %v: err %v, want canceled", global, err)
		}
		got := filterEvents(fc.Events(), "button ")
		if len(got) != 2 || !strings.HasSuffix(got[0], " 1") || !strings.HasSuffix(got[1], " 0") {
			t.Fatalf("global %v: buttons %v, want one press and one release", global, got)
		}
	}
}

// When the release cannot be confirmed the session is dropped, and ReleaseAll must let go of the
// button on the next one, where no virtual pointer exists yet.
func TestReleaseAllReleasesAButtonHeldByALostSession(t *testing.T) {
	for _, global := range []bool{false, true} {
		fc := startFakeCompositor(t, 2)
		e := newTestExecutor()
		e.GlobalPointer = global
		e.StepDelay = 50 * time.Millisecond
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- e.Drag(ctx, desktop.Point{X: 10, Y: 10}, desktop.Point{X: 900, Y: 600}) }()
		waitEvent(t, fc, "button ")
		fc.stall.Store(true)
		start := time.Now()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("global %v: err %v, want canceled", global, err)
		}
		if d := time.Since(start); d > 2*releaseTimeout {
			t.Fatalf("global %v: the canceled drag took %v", global, d)
		}
		fc.stall.Store(false)
		before := len(fc.Events())
		if err := e.ReleaseAll(context.Background()); err != nil {
			t.Fatal(err)
		}
		got := filterEvents(fc.Events()[before:], "button ")
		if len(got) == 0 || !strings.HasSuffix(got[0], " 0") {
			t.Fatalf("global %v: buttons %v, want a release", global, got)
		}
		if len(e.held) != 0 {
			t.Fatalf("global %v: still held after a confirmed release: %v", global, e.held)
		}
	}
}

func TestReleaseAllCoversTheLayoutWidePointer(t *testing.T) {
	fc := startFakeCompositor(t, 1)
	e := newTestExecutor()
	if err := e.Move(context.Background(), desktop.Point{X: 2000, Y: 400}); err != nil {
		t.Fatal(err)
	}
	if err := e.ReleaseAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ups := filterEvents(fc.Events(), "button"); len(ups) != 3 {
		t.Fatalf("button events %v, want left, right and middle released", ups)
	}
}

func TestUnknownButtonIsRefused(t *testing.T) {
	if err := newTestExecutor().Click(context.Background(), desktop.Point{}, desktop.Button(9), 1); err == nil {
		t.Fatal("an unknown button was clicked")
	}
}

func TestCheckTextMatchesWhatTypeAccepts(t *testing.T) {
	e := newTestExecutor()
	for text, ok := range map[string]bool{
		"héllo €\r\n\t😀": true, "no\u00a0break\u3000wide": true, "bell\a": false, "zero\u200bwidth": false,
	} {
		if err := e.CheckText(text); (err == nil) != ok {
			t.Errorf("CheckText(%q) = %v, want ok %v", text, err, ok)
		}
		if _, err := buildKeymaps(text); (err == nil) != ok {
			t.Errorf("buildKeymaps(%q) = %v, want ok %v", text, err, ok)
		}
	}
}
