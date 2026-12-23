//go:build linux

package wayland

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/wl/wire"
)

var _ desktop.Input = (*Input)(nil)

// NewInput returns an Input that connects lazily on first use.
func NewInput() *Input {
	return &Input{start: time.Now(), GlobalPointer: os.Getenv("NIRI_SOCKET") != ""}
}

func isFinite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// interpolatePath returns a short eased path so the pointer visibly glides (and so apps that need
// motion events before a click, like menus with hover state, see some).
func interpolatePath(from, to desktop.Point) ([]desktop.Point, time.Duration) {
	dist := math.Hypot(to.X-from.X, to.Y-from.Y)
	if !isFinite(dist) || dist < 1 {
		return []desktop.Point{to}, 0
	}
	totalMS := 35 + 26*math.Log1p(dist)
	steps := int(math.Round(totalMS / 12))
	steps = max(5, min(20, steps))
	pts := make([]desktop.Point, 0, steps)
	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		e := 1 - math.Pow(1-t, 3) // ease-out cubic
		pts = append(pts, desktop.Point{X: from.X + (to.X-from.X)*e, Y: from.Y + (to.Y-from.Y)*e})
	}
	pts[len(pts)-1] = to
	return pts, time.Duration(totalMS/float64(steps)) * time.Millisecond
}

// run opens the session, runs fn under a deadline, and confirms with a roundtrip so protocol
// errors surface as errors.
func (e *Input) run(ctx context.Context, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := e.session(ctx); err != nil {
		return err
	}
	if err := e.ensureInputMethod(); err != nil {
		e.reset()
		return err
	}
	deadline := time.Now().Add(2 * time.Minute)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	conn := e.conn
	if err := conn.SetDeadline(deadline); err != nil {
		e.reset()
		return err
	}
	// Wake blocked compositor I/O when a physical takeover cancels this action.
	// Wait for the callback before another operation can reuse the connection.
	cancelled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(cancelled)
		_ = conn.SetDeadline(time.Now())
	})
	unguard := sync.OnceFunc(func() {
		if !stop() {
			<-cancelled
		}
	})
	defer unguard()
	if err := ctx.Err(); err != nil {
		return err
	}
	if e.OnActive != nil {
		e.OnActive(true)
		defer e.OnActive(false)
	}
	// An earlier session may have ended with a button down.
	if err := e.releaseHeld(); err != nil {
		e.reset()
		return err
	}
	err := fn()
	if len(e.held) > 0 && (err != nil || ctx.Err() != nil) {
		// The action was cut short, so the connection's deadline may be over. Letting go of the
		// button must still reach the compositor, and closing right after sending could lose it.
		unguard()
		_ = conn.SetDeadline(time.Now().Add(releaseTimeout))
		err = errors.Join(err, e.releaseHeld())
	}
	if rtErr := e.conn.Roundtrip(e.handleEvent); rtErr != nil {
		e.reset()
		if err == nil {
			err = rtErr
		}
	} else {
		clear(e.held)
	}
	return err
}

func linuxButton(b desktop.Button) (uint32, error) {
	switch b {
	case desktop.ButtonLeft:
		return btnLeft, nil
	case desktop.ButtonRight:
		return btnRight, nil
	case desktop.ButtonMiddle:
		return btnMiddle, nil
	}
	return 0, fmt.Errorf("wayland: unknown mouse button %v", b)
}

// Move glides the pointer to p.
func (e *Input) Move(ctx context.Context, p desktop.Point) error {
	return e.run(ctx, func() error {
		_, err := e.moveTo(ctx, p)
		return err
	})
}

// Click moves to p and clicks count times.
func (e *Input) Click(ctx context.Context, p desktop.Point, b desktop.Button, count int) error {
	if count < 1 || count > 3 {
		return fmt.Errorf("wayland: click count %d out of range", count)
	}
	code, err := linuxButton(b)
	if err != nil {
		return err
	}
	return e.run(ctx, func() error {
		ptr, err := e.moveTo(ctx, p)
		if err != nil {
			return err
		}
		for i := 0; i < count; i++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := e.button(ptr, code, true); err != nil {
				return err
			}
			if err := e.button(ptr, code, false); err != nil {
				return err
			}
		}
		return nil
	})
}

// Drag presses at from, glides to to, and releases.
func (e *Input) Drag(ctx context.Context, from, to desktop.Point) error {
	return e.run(ctx, func() error {
		if _, _, _, _, _, err := e.pointerFor(to); err != nil {
			return err
		}
		ptr, err := e.moveTo(ctx, from)
		if err != nil {
			return err
		}
		if err := e.button(ptr, btnLeft, true); err != nil {
			return err
		}
		// Small pause so toolkits register a press before motion (drag thresholds).
		_ = sleepContext(ctx, 40*time.Millisecond)
		end, err := e.moveTo(ctx, to)
		if err != nil {
			return err // run releases the button
		}
		return e.button(end, btnLeft, false)
	})
}

// Scroll moves to p and scrolls: positive dy down, positive dx right (Wayland's own convention).
func (e *Input) Scroll(ctx context.Context, p desktop.Point, dx, dy int) error {
	// axis values travel as signed 24.8 fixed point; reject what would saturate or wrap.
	for _, steps := range []int{dx, dy} {
		if delta := float64(steps) * scrollStepValue * 256; delta < math.MinInt32 || delta > math.MaxInt32 {
			return fmt.Errorf("wayland: scroll steps %d out of range", steps)
		}
	}
	return e.run(ctx, func() error {
		ptr, err := e.moveTo(ctx, p)
		if err != nil {
			return err
		}
		sent := false
		for _, s := range []struct {
			axis uint32
			n    int
		}{{axisVertical, dy}, {axisHorizontal, dx}} {
			if err := ctx.Err(); err != nil {
				return err
			}
			if s.n == 0 {
				continue
			}
			sent = true
			if err := e.conn.Send(ptr, vpAxisSource, (&wire.Args{}).U32(axisSourceWheel)); err != nil {
				return err
			}
			if err := e.conn.Send(ptr, vpAxisDiscrete, (&wire.Args{}).U32(e.now()).U32(s.axis).Fixed(float64(s.n)*scrollStepValue).I32(int32(s.n))); err != nil {
				return err
			}
		}
		if sent {
			return e.conn.Send(ptr, vpFrame, nil)
		}
		return nil
	})
}

// Keys presses a chord and releases it in reverse order.
func (e *Input) Keys(ctx context.Context, keys []string) error {
	if len(keys) == 0 {
		return errors.New("wayland: no keys")
	}
	type kk struct{ kc, mod uint32 }
	codes := make([]kk, 0, len(keys))
	for _, k := range keys {
		kc, mod, ok := baseKeycode(k)
		if !ok {
			return fmt.Errorf("wayland: unknown key %q", k)
		}
		codes = append(codes, kk{kc, mod})
	}
	return e.run(ctx, func() error {
		if err := e.uploadKeymap(e.baseKeymap()); err != nil {
			return err
		}
		pressed := 0
		var err error
		for _, k := range codes {
			if err = ctx.Err(); err != nil {
				break
			}
			if err = e.baseKey(k.kc, k.mod, true); err != nil {
				break
			}
			pressed++
		}
		for i := pressed - 1; i >= 0; i-- {
			if rerr := e.baseKey(codes[i].kc, codes[i].mod, false); rerr != nil && err == nil {
				err = rerr
			}
		}
		return err
	})
}

// CheckText reports whether Type can enter text.
func (e *Input) CheckText(text string) error {
	for _, r := range text {
		if textKeysymName(r) == "" {
			return fmt.Errorf("wayland: character %U cannot be typed", r)
		}
	}
	return nil
}

// Type types text exactly, independent of the user's keyboard layout. When the focused field takes
// input-method text it goes in that way, as an IME would send it: key events cannot carry
// characters outside the BMP to Chromium (its KeyEvent holds one UTF-16 unit, so emoji vanish).
// Newlines (LF, CRLF or a lone CR) and tabs are always real Return and Tab presses, so "url\n"
// still submits.
func (e *Input) Type(ctx context.Context, text string) error {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	maps, err := buildKeymaps(text)
	if err != nil {
		return err
	}
	return e.run(ctx, func() error {
		if e.mods != 0 {
			for _, k := range []string{"shift", "rshift", "ctrl", "rctrl", "alt", "ralt", "super", "rsuper"} {
				if kc, mod, ok := baseKeycode(k); ok {
					_ = e.baseKey(kc, mod, false)
				}
			}
		}
		rest, err := e.commitText(ctx, text)
		if err != nil || rest == "" {
			return err
		}
		if rest != text {
			if maps, err = buildKeymaps(rest); err != nil {
				return err
			}
		}
		_, err = e.typeText(ctx, rest, maps)
		return err
	})
}

// ReleaseAll releases every modifier and mouse button fazai could hold.
func (e *Input) ReleaseAll(ctx context.Context) error {
	return e.run(ctx, func() error {
		if err := e.uploadKeymap(e.baseKeymap()); err != nil {
			return err
		}
		for _, k := range []string{"shift", "rshift", "ctrl", "rctrl", "alt", "ralt", "super", "rsuper"} {
			if kc, mod, ok := baseKeycode(k); ok {
				if err := e.baseKey(kc, mod, false); err != nil {
					return err
				}
			}
		}
		pointers := []uint32{e.anyPointer}
		for _, o := range e.outputs {
			pointers = append(pointers, o.pointer)
		}
		for _, ptr := range pointers {
			if ptr == 0 {
				continue
			}
			for _, b := range []uint32{btnLeft, btnRight, btnMiddle} {
				if err := e.button(ptr, b, false); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// typeText types text in order. Base-layout characters have the same keycode in every keymap;
// other characters switch to the keymap that carries them, after a roundtrip so the focused
// client has applied the keys typed with the previous one.
func (e *Input) typeText(ctx context.Context, text string, maps []xkbKeymap) (int, error) {
	cur := -1
	for i, km := range maps {
		if km.text == e.keymapText {
			cur = i
		}
	}
	if cur < 0 {
		if err := e.uploadKeymap(maps[0].text); err != nil {
			return 0, err
		}
		cur = 0
	}
	typed := 0
	for _, r := range text {
		if err := ctx.Err(); err != nil {
			return typed, err
		}
		if k, base := baseRuneKeycode(r); base {
			if err := e.tap(k.kc, k.shift); err != nil {
				return typed, err
			}
			typed++
			if err := sleepContext(ctx, textKeyDelay); err != nil {
				return typed, err
			}
			continue
		}
		kc, ok := maps[cur].chars[r]
		if !ok {
			for i, km := range maps {
				if c, has := km.chars[r]; has {
					if err := e.conn.Roundtrip(e.handleEvent); err != nil {
						return typed, err
					}
					if err := e.uploadKeymap(km.text); err != nil {
						return typed, err
					}
					cur, kc, ok = i, c, true
					break
				}
			}
		}
		if !ok {
			return typed, fmt.Errorf("wayland: no keycode for %U", r)
		}
		if err := e.tap(kc, false); err != nil {
			return typed, err
		}
		typed++
		if err := sleepContext(ctx, textKeyDelay); err != nil {
			return typed, err
		}
	}
	return typed, nil
}

// tap presses and releases one key, holding Shift around it when asked.
func (e *Input) tap(kc uint32, shift bool) error {
	shiftKC, _, _ := baseKeycode("shift")
	if shift {
		if err := e.baseKey(shiftKC, modShift, true); err != nil {
			return err
		}
	}
	if err := e.key(kc, true); err != nil {
		return err
	}
	if err := e.key(kc, false); err != nil {
		return err
	}
	if shift {
		return e.baseKey(shiftKC, modShift, false)
	}
	return nil
}

func (e *Input) baseKeymap() string {
	maps, _ := buildKeymaps("")
	return maps[0].text
}
