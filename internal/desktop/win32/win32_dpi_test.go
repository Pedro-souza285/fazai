package win32

import (
	"errors"
	"testing"
)

func TestDPIAwarenessResult(t *testing.T) {
	denied := errors.New("access denied")
	other := errors.New("invalid parameter")
	if err := dpiAwarenessResult(true, denied, dpiAwarenessPerMonitorAware, nil); err != nil {
		t.Errorf("already per-monitor aware: %v", err)
	}
	for _, c := range []struct {
		name      string
		denied    bool
		setErr    error
		awareness int
		qerr      error
		want      error
	}{
		{"set failed otherwise", false, other, 0, nil, other},
		{"set failed without detail", false, nil, 0, nil, nil},
		{"already system aware", true, denied, 1, nil, nil},
		{"already unaware", true, denied, 0, nil, nil},
		{"invalid awareness", true, denied, -1, nil, nil},
		{"mode cannot be read", true, denied, 0, other, other},
	} {
		err := dpiAwarenessResult(c.denied, c.setErr, c.awareness, c.qerr)
		if err == nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		if c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: %v does not wrap %v", c.name, err, c.want)
		}
	}
}
