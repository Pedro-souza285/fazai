package health

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/hexapi"
)

func hexWith(disc error, dialErr error, dialed *string) HexOptions {
	return HexOptions{
		Discover: func(context.Context) (hexapi.Info, error) {
			if disc != nil {
				return hexapi.Info{}, disc
			}
			return hexapi.Info{Port: 4321, APIVersion: "1"}, nil
		},
		Dial: func(_ context.Context, addr string) error {
			if dialed != nil {
				*dialed = addr
			}
			return dialErr
		},
	}
}

func TestHexReachable(t *testing.T) {
	var addr string
	r := checkHex(context.Background(), hexWith(nil, nil, &addr))
	if r.Status != OK || !r.Required {
		t.Fatalf("%+v", r)
	}
	if addr != "127.0.0.1:4321" {
		t.Fatalf("dialed %q", addr)
	}
	// Reachable is not authenticated: the wording must not claim more than a socket accepting.
	if r.Summary != "Hex API socket reachable" {
		t.Fatalf("summary %q: generic, no auth claim, no discovery metadata", r.Summary)
	}
}

// The version comes from a file Hex wrote; whatever it holds must not reach the report.
func TestHexDoesNotEchoDiscoveryMetadata(t *testing.T) {
	o := hexWith(nil, nil, nil)
	o.Discover = func(context.Context) (hexapi.Info, error) {
		return hexapi.Info{Port: 4321, APIVersion: "\x1b[31mmalformed version text"}, nil
	}
	r := checkHex(context.Background(), o)
	if r.Status != OK || strings.Contains(r.Summary+r.Fix+r.Detail, "malformed") {
		t.Fatalf("%+v", r)
	}
}

func TestHexFailures(t *testing.T) {
	cases := []struct {
		name string
		o    HexOptions
		want string
	}{
		{"not running", hexWith(fmt.Errorf("Hex discovery file not found: %w", hexapi.ErrNotRunning), nil, nil), "Hex isn't running"},
		{"invalid file", hexWith(fmt.Errorf("parse: %w", hexapi.ErrInvalidDiscovery), nil, nil), "file isn't valid"},
		{"unreadable file", hexWith(errors.New("open: permission denied"), nil, nil), "Couldn't read"},
		{"port closed", hexWith(nil, errors.New("connect: connection refused"), nil), "isn't answering"},
	}
	for _, c := range cases {
		r := checkHex(context.Background(), c.o)
		if r.Status != Failed || !r.Required || !strings.Contains(r.Summary, c.want) || r.Fix == "" {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

func TestHexTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	o := hexWith(nil, nil, nil)
	o.Dial = func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }
	r := checkHex(ctx, o)
	if r.Status != Failed || !strings.Contains(r.Summary, "didn't answer in time") {
		t.Fatalf("%+v", r)
	}
}

// Real discovery file and a real loopback listener: the probe connects and says nothing, so it can
// neither start a dictation nor send the token, and the token never reaches a Result.
func TestHexProbeConnectsWithoutSendingAnything(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback: %v", err)
	}
	defer func() { _ = l.Close() }()
	got := make(chan []byte, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			got <- nil
			return
		}
		defer func() { _ = c.Close() }()
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		b := make([]byte, 64)
		n, _ := c.Read(b) // returns 0 bytes on a clean close
		got <- b[:n]
	}()
	path := filepath.Join(t.TempDir(), "local-api.json")
	doc := fmt.Sprintf(`{"port": %d, "token": "tok-secret-value", "apiVersion": "1"}`, l.Addr().(*net.TCPAddr).Port)
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	o := HexOptions{Discover: hexapi.New(hexapi.Options{DiscoveryPath: path, DisableAutoStart: true}).Discover}
	rep := (&Checker{Probes: []Probe{HexProbe(o)}}).Run(context.Background())
	r, _ := rep.Result(Hex)
	if r.Status != OK {
		t.Fatalf("%+v", r)
	}
	if strings.Contains(r.Summary+r.Fix+r.Detail, "tok-secret-value") {
		t.Fatalf("token leaked: %+v", r)
	}
	if b := <-got; len(b) != 0 {
		t.Fatalf("probe sent %q to Hex", b)
	}
}

func TestHexProbeAbsentDiscoveryFile(t *testing.T) {
	o := HexOptions{Discover: hexapi.New(hexapi.Options{DiscoveryPath: filepath.Join(t.TempDir(), "missing.json"), DisableAutoStart: true}).Discover}
	r, _ := (&Checker{Probes: []Probe{HexProbe(o)}}).Run(context.Background()).Result(Hex)
	if r.Status != Failed || !strings.Contains(r.Summary, "Hex isn't running") {
		t.Fatalf("%+v", r)
	}
}
