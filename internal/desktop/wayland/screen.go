//go:build linux

package wayland

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// Screen implements desktop.Screen with wl_output/xdg-output for the layout and
// zwlr_screencopy_manager_v1 for pixels (niri, sway, Hyprland, river).
type Screen struct {
	// FocusedOutput, when set, names the compositor's focused output (niri IPC). Without it the
	// first output counts as focused.
	FocusedOutput func(ctx context.Context) (string, error)

	mu sync.Mutex
}

var _ desktop.Screen = (*Screen)(nil)

// Outputs lists monitors in registry order.
func (s *Screen) Outputs(ctx context.Context) ([]desktop.Output, error) {
	sess, err := s.open(ctx)
	if err != nil {
		return nil, err
	}
	defer sess.Close()
	return s.describe(ctx, sess), nil
}

func (s *Screen) open(ctx context.Context) (*waylandSession, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	sess, err := openWaylandSession(ctx)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = sess.conn.SetDeadline(dl.Add(5 * time.Second))
	}
	return sess, nil
}

func (s *Screen) describe(ctx context.Context, sess *waylandSession) []desktop.Output {
	focused := ""
	if s.FocusedOutput != nil {
		focused, _ = s.FocusedOutput(ctx)
	}
	out := make([]desktop.Output, 0, len(sess.outputs))
	for _, o := range sess.outputs {
		lr := o.logicalRect()
		w, _ := o.orientedMode()
		scale := float64(o.Scale)
		if lr.W > 0 {
			scale = float64(w) / lr.W
		}
		out = append(out, desktop.Output{
			Name:    o.Name,
			Label:   o.outputLabel(),
			Logical: lr,
			Scale:   scale,
			Focused: focused != "" && o.Name == focused,
		})
	}
	if focused == "" && len(out) > 0 {
		out[0].Focused = true
	}
	return out
}

// Capture grabs one output. name "" selects the focused output.
func (s *Screen) Capture(ctx context.Context, name string) (desktop.Capture, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, err := s.open(ctx)
	if err != nil {
		return desktop.Capture{}, err
	}
	defer sess.Close()
	if sess.screencopy == 0 {
		return desktop.Capture{}, fmt.Errorf("%w: %v", desktop.ErrUnsupported, errScreencopyUnsupported)
	}
	outs := s.describe(ctx, sess)
	for i, o := range outs {
		if (name == "" && o.Focused) || (name != "" && o.Name == name) {
			img, err := sess.captureOutput(sess.outputs[i])
			if err != nil {
				return desktop.Capture{}, err
			}
			return desktop.Capture{Output: o, Image: img}, nil
		}
	}
	return desktop.Capture{}, fmt.Errorf("wayland: no output named %q", name)
}
