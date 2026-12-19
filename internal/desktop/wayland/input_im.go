//go:build linux

package wayland

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/wl/wire"
)

// Text through zwp_input_method_v2, as an IME commits it.
//
// The compositor activates a new input method only when the focused client next reports its text
// field, which Chromium does on its own schedule (a second or two). So fazai creates the input
// method when an action starts, typically the click into the field before typing, and keeps it
// until imHold passes without input, so an IME the user starts later is not locked out for long.
// With an IME already running the compositor answers unavailable and typing uses key events.

const (
	imGetInputMethod = 0 // zwp_input_method_manager_v2.get_input_method

	imCommitString = 0 // zwp_input_method_v2 requests
	imCommit       = 3
	imDestroy      = 6

	imEvActivate    = 0 // zwp_input_method_v2 events
	imEvDeactivate  = 1
	imEvDone        = 5
	imEvUnavailable = 6

	imHold = 45 * time.Second

	// imChunkBytes keeps each commit_string well inside a Wayland message.
	imChunkBytes = 1024
)

type inputMethod struct {
	obj           uint32
	pendingActive bool
	active        bool   // as of the last done
	dones         uint32 // serial for commit: the number of done events seen
	unavailable   bool
}

func (e *Input) handleInputMethodEvent(m wire.Message) {
	im := e.im
	switch m.Opcode {
	case imEvActivate:
		im.pendingActive = true
	case imEvDeactivate:
		im.pendingActive = false
	case imEvDone:
		im.dones++
		im.active = im.pendingActive
	case imEvUnavailable:
		im.unavailable = true
		im.active = false
	}
}

// ensureInputMethod creates the input method if the compositor offers one, and (re)arms its
// release after imHold.
func (e *Input) ensureInputMethod() error {
	if e.imManager == 0 {
		return nil
	}
	if e.im == nil {
		im := &inputMethod{obj: e.conn.NewID()}
		if err := e.conn.Send(e.imManager, imGetInputMethod, (&wire.Args{}).U32(e.seat).U32(im.obj)); err != nil {
			return err
		}
		e.im = im
	}
	if e.imTimer == nil {
		e.imTimer = time.AfterFunc(imHold, e.releaseInputMethod)
	} else {
		e.imTimer.Reset(imHold)
	}
	return nil
}

// releaseInputMethod gives the input method back after imHold without input.
func (e *Input) releaseInputMethod() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.im != nil && e.conn != nil {
		if err := e.conn.Send(e.im.obj, imDestroy, nil); err != nil {
			e.reset()
			return
		}
	}
	e.im = nil
}

// commitText sends text through the input method when the focused client has a text field
// active, and returns what is left to type with keys: all of it when there is no active field,
// or the tail from where the field went away.
func (e *Input) commitText(ctx context.Context, text string) (rest string, err error) {
	if e.im == nil || e.im.unavailable {
		return text, nil
	}
	if !e.im.active {
		// A field focused by the action just before may have been announced since.
		if err := e.conn.Roundtrip(e.handleEvent); err != nil {
			return text, err
		}
	}
	for rest = text; rest != ""; {
		if err := ctx.Err(); err != nil {
			return rest, err
		}
		if !e.im.active {
			return rest, nil
		}
		if r, _ := utf8.DecodeRuneInString(rest); r == '\n' || r == '\t' {
			k, _ := baseRuneKeycode(r)
			if err := e.tap(k.kc, false); err != nil {
				return rest, err
			}
			rest = rest[1:]
		} else {
			n := strings.IndexAny(rest, "\n\t")
			if n < 0 {
				n = len(rest)
			}
			n = chunkEnd(rest[:n], imChunkBytes)
			if err := e.conn.Send(e.im.obj, imCommitString, (&wire.Args{}).Str(rest[:n])); err != nil {
				return rest, err
			}
			if err := e.conn.Send(e.im.obj, imCommit, (&wire.Args{}).U32(e.im.dones)); err != nil {
				return rest, err
			}
			rest = rest[n:]
		}
		// The client has the text before the next key, and a field that went away is noticed.
		if err := e.conn.Roundtrip(e.handleEvent); err != nil {
			return rest, err
		}
	}
	return "", nil
}

// chunkEnd returns the byte length of the longest prefix of s within max bytes that ends on a
// rune boundary.
func chunkEnd(s string, max int) int {
	if len(s) <= max {
		return len(s)
	}
	n := max
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}
