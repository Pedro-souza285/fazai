package win32

import (
	"context"
	"errors"
	"testing"
)

type fakeProbe struct {
	inputErr, captureErr error
	calls                []string
	onInput              func()
}

func (p *fakeProbe) inputDesktop() error {
	p.calls = append(p.calls, "input")
	if p.onInput != nil {
		p.onInput()
	}
	return p.inputErr
}

func (p *fakeProbe) captureSample() error {
	p.calls = append(p.calls, "capture")
	return p.captureErr
}

func TestProbeCapabilitiesReportsBoth(t *testing.T) {
	p := &fakeProbe{inputErr: errors.New("locked"), captureErr: errors.New("no dc")}
	in, cp := probeCapabilities(context.Background(), p)
	if in != p.inputErr || cp != p.captureErr {
		t.Errorf("probe = %v, %v", in, cp)
	}
	ok := &fakeProbe{}
	if in, cp := probeCapabilities(context.Background(), ok); in != nil || cp != nil {
		t.Errorf("healthy probe = %v, %v", in, cp)
	}
}

func TestProbeCapabilitiesHonoursCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := &fakeProbe{}
	in, cp := probeCapabilities(ctx, p)
	if !errors.Is(in, context.Canceled) || !errors.Is(cp, context.Canceled) || len(p.calls) != 0 {
		t.Errorf("cancelled probe = %v, %v, calls %v", in, cp, p.calls)
	}
	ctx, cancel = context.WithCancel(context.Background())
	p = &fakeProbe{onInput: cancel}
	in, cp = probeCapabilities(ctx, p)
	if in != nil || !errors.Is(cp, context.Canceled) || len(p.calls) != 1 {
		t.Errorf("probe cancelled after the input check = %v, %v, calls %v", in, cp, p.calls)
	}
}
