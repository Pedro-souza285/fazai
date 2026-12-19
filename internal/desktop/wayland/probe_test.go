//go:build linux

package wayland

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/wl/wire"
)

// probeCompositor advertises exactly the given interfaces and records every request it receives, so
// tests can prove the probe never binds a global.
type probeCompositor struct {
	mu       sync.Mutex
	requests []string
	stall    atomic.Bool
}

func (pc *probeCompositor) Requests() []string {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return append([]string(nil), pc.requests...)
}

func startProbeCompositor(t *testing.T, ifaces ...string) *probeCompositor {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wayland-probe")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	t.Setenv("WAYLAND_DISPLAY", path)
	pc := &probeCompositor{}
	go func() {
		for {
			c, err := l.AcceptUnix()
			if err != nil {
				return
			}
			go pc.serve(c, ifaces)
		}
	}()
	return pc
}

func (pc *probeCompositor) serve(c *net.UnixConn, ifaces []string) {
	defer func() { _ = c.Close() }()
	var buf []byte
	for {
		b := make([]byte, 4096)
		n, err := c.Read(b)
		if err != nil {
			return
		}
		buf = append(buf, b[:n]...)
		for {
			m, rest, ok, err := wire.Parse(buf)
			if err != nil || !ok {
				break
			}
			buf = rest
			pc.mu.Lock()
			pc.requests = append(pc.requests, fmt.Sprintf("obj=%d op=%d", m.Obj, m.Opcode))
			pc.mu.Unlock()
			r := wire.NewReader(m.Args)
			switch {
			case m.Obj == wire.DisplayID && m.Opcode == 1: // get_registry
				reg := r.U32()
				for i, iface := range ifaces {
					_, _ = c.Write(wire.Encode(reg, 0, (&wire.Args{}).U32(uint32(i+1)).Str(iface).U32(1).Bytes()))
				}
			case m.Obj == wire.DisplayID && m.Opcode == 0: // sync
				if !pc.stall.Load() {
					_, _ = c.Write(wire.Encode(r.U32(), 0, (&wire.Args{}).U32(0).Bytes()))
				}
			}
		}
	}
}

var (
	allInput   = []string{"wl_seat", "zwlr_virtual_pointer_manager_v1", "zwp_virtual_keyboard_manager_v1"}
	allCapture = []string{"wl_output", "wl_shm", "zwlr_screencopy_manager_v1", "zxdg_output_manager_v1"}
)

func join(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func TestProbeCapabilitiesFullCompositorIsBindFree(t *testing.T) {
	pc := startProbeCompositor(t, join(allInput, allCapture)...)
	input, capture := ProbeCapabilities(context.Background())
	if input != nil || capture != nil {
		t.Fatalf("input=%v capture=%v, want both available", input, capture)
	}
	// Only wl_display.get_registry (op 1) and wl_display.sync (op 0) may have been sent: a bind
	// goes to the registry object, a virtual device to a manager, a capture to screencopy.
	reqs := pc.Requests()
	if len(reqs) == 0 {
		t.Fatal("the compositor saw no requests")
	}
	for _, r := range reqs {
		if r != "obj=1 op=1" && r != "obj=1 op=0" {
			t.Fatalf("probe sent %q; requests: %v", r, reqs)
		}
	}
}

func TestProbeCapabilitiesReportsMissingProtocolsSeparately(t *testing.T) {
	t.Run("no screencopy", func(t *testing.T) {
		startProbeCompositor(t, join(allInput, []string{"wl_output", "wl_shm"})...)
		input, capture := ProbeCapabilities(context.Background())
		if input != nil {
			t.Fatalf("input: %v", input)
		}
		if !errors.Is(capture, desktop.ErrUnsupported) {
			t.Fatalf("capture: %v, want desktop.ErrUnsupported", capture)
		}
	})
	t.Run("no virtual input", func(t *testing.T) {
		startProbeCompositor(t, allCapture...)
		input, capture := ProbeCapabilities(context.Background())
		if !errors.Is(input, ErrInputUnavailable) {
			t.Fatalf("input: %v, want ErrInputUnavailable", input)
		}
		if capture != nil {
			t.Fatalf("capture: %v", capture)
		}
	})
	t.Run("keyboard manager only", func(t *testing.T) {
		startProbeCompositor(t, join([]string{"wl_seat", "zwp_virtual_keyboard_manager_v1"}, allCapture)...)
		input, _ := ProbeCapabilities(context.Background())
		if !errors.Is(input, ErrInputUnavailable) {
			t.Fatalf("input: %v, want ErrInputUnavailable without the pointer manager", input)
		}
	})
	t.Run("nothing advertised", func(t *testing.T) {
		startProbeCompositor(t)
		input, capture := ProbeCapabilities(context.Background())
		if input == nil || capture == nil {
			t.Fatalf("input=%v capture=%v, want both missing", input, capture)
		}
	})
}

func TestProbeCapabilitiesWithoutCompositor(t *testing.T) {
	t.Setenv("WAYLAND_DISPLAY", filepath.Join(t.TempDir(), "missing"))
	input, capture := ProbeCapabilities(context.Background())
	if input == nil || capture == nil {
		t.Fatalf("input=%v capture=%v, want both to carry the connection error", input, capture)
	}
}

func TestProbeCapabilitiesCancelWakesWedgedCompositor(t *testing.T) {
	pc := startProbeCompositor(t, join(allInput, allCapture)...)
	pc.stall.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	input, capture := ProbeCapabilities(ctx)
	if input == nil || capture == nil {
		t.Fatalf("input=%v capture=%v, a cancelled probe must not report availability", input, capture)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("cancelled probe took %v", d)
	}
}

func TestProbeCapabilitiesHonoursDeadline(t *testing.T) {
	pc := startProbeCompositor(t, join(allInput, allCapture)...)
	pc.stall.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	input, _ := ProbeCapabilities(ctx)
	if input == nil {
		t.Fatal("a probe past its deadline must fail")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("probe took %v past a 150 ms deadline", d)
	}
}
