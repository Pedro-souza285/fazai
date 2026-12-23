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

	"golang.org/x/sys/unix"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/wl/wire"
)

// Linux input executor for Wayland compositors that offer the wlroots virtual input protocols
// (niri, sway, Hyprland, river, ...):
//   - pointer: zwlr_virtual_pointer_v1, one device per output (v2 create_virtual_pointer_with_output)
//     so absolute positions are output-relative desktop logical coordinates, the same space the
//     Linux observer reports;
//   - keyboard: zwp_virtual_keyboard_v1 with fazai's own XKB keymap (keymap.go);
//   - text: zwp_input_method_v2 when the focused field is active, keys otherwise (input_im.go);
//   - focus_window: niri IPC, verified against the broker-authoritative target PID.
//
// Synthetic Wayland input never passes through evdev, so the evdev takeover watcher only ever
// sees the user's own hands.

var (
	// ErrInputUnavailable means the compositor lacks the virtual input protocols.
	ErrInputUnavailable = errors.New("wayland: Wayland compositor offers no virtual pointer/keyboard (zwlr_virtual_pointer_manager_v1, zwp_virtual_keyboard_manager_v1)")
	errPointOffscreen   = desktop.ErrOffscreen
)

const (
	btnLeft   = 0x110
	btnRight  = 0x111
	btnMiddle = 0x112

	vpMotionAbsolute = 1
	vpButton         = 2
	vpAxis           = 3
	vpFrame          = 4
	vpAxisSource     = 5
	vpAxisDiscrete   = 7

	vkKeymap    = 0
	vkKey       = 1
	vkModifiers = 2

	xkbKeymapFormatV1 = 1
	axisVertical      = 0
	axisHorizontal    = 1
	axisSourceWheel   = 0
	scrollStepValue   = 15.0 // logical scroll distance per wheel detent, as libinput reports it

	textKeyDelay = 2 * time.Millisecond
	// releaseTimeout bounds letting go of a button after the action itself was canceled.
	releaseTimeout = time.Second
)

type wlOutput struct {
	global  uint32
	obj     uint32
	xdg     uint32
	name    string
	x, y    int32
	w, h    int32
	logical bool
	pointer uint32 // virtual pointer bound to this output, created lazily
}

func (o *wlOutput) contains(p desktop.Point) bool {
	return o.logical && o.w > 0 && o.h > 0 &&
		p.X >= float64(o.x) && p.X < float64(o.x+o.w) && p.Y >= float64(o.y) && p.Y < float64(o.y+o.h)
}

type Input struct {
	// OnActive, when set, is told when fazai starts and stops sending input.
	OnActive func(active bool)
	// GlobalPointer forces the version-1 virtual pointer, whose absolute motion maps over the
	// bounding box of all outputs. niri applies the output's transform to absolute motion of an
	// output-bound (v2) pointer, so clicks mirror on flipped or rotated outputs; its global
	// mapping has no such step. NewInput sets it under niri.
	GlobalPointer bool
	mu            sync.Mutex

	conn       *wire.Conn
	registry   uint32
	seat       uint32
	vpManager  uint32
	vpVersion  uint32
	vkManager  uint32
	xdgManager uint32
	outputs    map[uint32]*wlOutput // by registry global name
	anyPointer uint32               // v1 fallback: one pointer over the whole layout
	keyboard   uint32
	keymapText string
	imManager  uint32       // zwp_input_method_manager_v2, 0 when the compositor has none
	im         *inputMethod // held while fazai acts, released imHold after the last action
	imTimer    *time.Timer
	mods       uint32
	start      time.Time
	// held are the buttons fazai pressed whose release the compositor has not confirmed. It
	// survives reset: the next session must still let go of them.
	held map[uint32]struct{}

	// StepDelay overrides the pause between path points (tests).
	StepDelay time.Duration

	cursor    desktop.Point
	hasCursor bool
}

func (e *Input) now() uint32 { return uint32(time.Since(e.start).Milliseconds()) }

// session returns a live connection with the virtual devices ready, reconnecting after errors.
func (e *Input) session(ctx context.Context) error {
	if e.conn != nil {
		release := guardConn(ctx, e.conn, 3*time.Second)
		err := e.conn.Roundtrip(e.handleEvent)
		// An output plugged in since the last action was bound by that roundtrip; its xdg_output
		// geometry arrives only on the next one.
		if err == nil && e.pendingGeometry() {
			err = e.conn.Roundtrip(e.handleEvent)
		}
		release()
		if err == nil {
			return nil
		}
		e.reset()
	}
	c, err := wire.Dial(ctx)
	if err != nil {
		return err
	}
	release := guardConn(ctx, c, 5*time.Second)
	defer release()
	e.conn = c
	e.outputs = map[uint32]*wlOutput{}
	e.registry = c.NewID()
	if err := c.Send(wire.DisplayID, 1, (&wire.Args{}).U32(e.registry)); err != nil {
		e.reset()
		return err
	}
	// First roundtrip binds globals, the second collects output geometry.
	for i := 0; i < 2; i++ {
		if err := c.Roundtrip(e.handleEvent); err != nil {
			e.reset()
			return err
		}
	}
	if e.seat == 0 || e.vpManager == 0 || e.vkManager == 0 {
		e.reset()
		return ErrInputUnavailable
	}
	if err := e.ensureKeyboard(); err != nil {
		e.reset()
		return err
	}
	return c.Roundtrip(e.handleEvent)
}

func (e *Input) reset() {
	if e.conn != nil {
		_ = e.conn.Close()
	}
	// Field by field: e.mu is held by the caller and must survive.
	e.conn, e.registry, e.seat = nil, 0, 0
	e.vpManager, e.vpVersion, e.vkManager, e.xdgManager = 0, 0, 0, 0
	e.outputs, e.anyPointer, e.keyboard, e.keymapText, e.mods = nil, 0, 0, "", 0
	e.imManager, e.im = 0, nil
}

func (e *Input) bind(name uint32, iface string, version uint32) (uint32, error) {
	id := e.conn.NewID()
	return id, e.conn.Send(e.registry, 0, (&wire.Args{}).U32(name).Str(iface).U32(version).U32(id))
}

func (e *Input) handleEvent(m wire.Message) error {
	switch {
	case m.Obj == e.registry && m.Opcode == 0: // global
		r := wire.NewReader(m.Args)
		name, iface, version := r.U32(), r.Str(), r.U32()
		if r.Err() != nil {
			return r.Err()
		}
		var err error
		switch iface {
		case "wl_seat":
			if e.seat == 0 {
				e.seat, err = e.bind(name, iface, 1)
			}
		case "zwlr_virtual_pointer_manager_v1":
			e.vpVersion = min(version, 2)
			if e.GlobalPointer {
				e.vpVersion = 1
			}
			e.vpManager, err = e.bind(name, iface, e.vpVersion)
		case "zwp_virtual_keyboard_manager_v1":
			e.vkManager, err = e.bind(name, iface, 1)
		case "zwp_input_method_manager_v2":
			e.imManager, err = e.bind(name, iface, 1)
		case "zxdg_output_manager_v1":
			e.xdgManager, err = e.bind(name, iface, min(version, 3))
			for _, o := range e.outputs {
				err = errors.Join(err, e.getXdgOutput(o))
			}
		case "wl_output":
			o := &wlOutput{global: name}
			if o.obj, err = e.bind(name, iface, min(version, 4)); err == nil {
				e.outputs[name] = o
				err = e.getXdgOutput(o)
			}
		}
		return err
	case m.Obj == e.registry && m.Opcode == 1: // global_remove
		name := wire.NewReader(m.Args).U32()
		if o, ok := e.outputs[name]; ok {
			delete(e.outputs, name)
			if o.pointer != 0 {
				_ = e.conn.Send(o.pointer, 8, nil) // destroy
			}
		}
	case e.im != nil && m.Obj == e.im.obj:
		e.handleInputMethodEvent(m)
	default:
		for _, o := range e.outputs {
			if m.Obj != o.xdg {
				continue
			}
			r := wire.NewReader(m.Args)
			switch m.Opcode {
			case 0: // logical_position
				o.x, o.y = r.I32(), r.I32()
			case 1: // logical_size
				o.w, o.h = r.I32(), r.I32()
				o.logical = true
			case 3: // name
				o.name = r.Str()
			}
		}
	}
	return nil
}

func (e *Input) getXdgOutput(o *wlOutput) error {
	if e.xdgManager == 0 || o.xdg != 0 {
		return nil
	}
	o.xdg = e.conn.NewID()
	return e.conn.Send(e.xdgManager, 1, (&wire.Args{}).U32(o.xdg).U32(o.obj))
}

func (e *Input) ensureKeyboard() error {
	if e.keyboard != 0 {
		return nil
	}
	e.keyboard = e.conn.NewID()
	if err := e.conn.Send(e.vkManager, 0, (&wire.Args{}).U32(e.seat).U32(e.keyboard)); err != nil {
		return err
	}
	maps, _ := buildKeymaps("")
	return e.uploadKeymap(maps[0].text)
}

func (e *Input) uploadKeymap(text string) error {
	if text == e.keymapText {
		return nil
	}
	fd, err := unix.MemfdCreate("dive-keymap", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return fmt.Errorf("wayland: keymap memfd: %w", err)
	}
	f := os.NewFile(uintptr(fd), "dive-keymap")
	defer f.Close()
	data := append([]byte(text), 0)
	if _, err := f.Write(data); err != nil {
		return err
	}
	_, _ = unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_WRITE|unix.F_SEAL_SEAL)
	if err := e.conn.SendWithFD(e.keyboard, vkKeymap, (&wire.Args{}).U32(xkbKeymapFormatV1).U32(uint32(len(data))), int(f.Fd())); err != nil {
		return err
	}
	e.keymapText = text
	return nil
}

// pointerFor returns the virtual pointer and output-relative position for a desktop point.
func (e *Input) pointerFor(p desktop.Point) (ptr uint32, x, y, w, h float64, err error) {
	if !isFinite(p.X) || !isFinite(p.Y) {
		return 0, 0, 0, 0, 0, errors.New("wayland: non-finite target coordinates")
	}
	if e.vpVersion >= 2 {
		for _, o := range e.outputs {
			if !o.contains(p) {
				continue
			}
			if o.pointer == 0 {
				o.pointer = e.conn.NewID()
				if err := e.conn.Send(e.vpManager, 2, (&wire.Args{}).U32(e.seat).U32(o.obj).U32(o.pointer)); err != nil {
					return 0, 0, 0, 0, 0, err
				}
			}
			return o.pointer, p.X - float64(o.x), p.Y - float64(o.y), float64(o.w), float64(o.h), nil
		}
		return 0, 0, 0, 0, 0, errPointOffscreen
	}
	// v1: wlroots maps absolute motion over the bounding box of all outputs.
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	on := false
	for _, o := range e.outputs {
		if !o.logical {
			continue
		}
		on = on || o.contains(p)
		minX, minY = math.Min(minX, float64(o.x)), math.Min(minY, float64(o.y))
		maxX, maxY = math.Max(maxX, float64(o.x+o.w)), math.Max(maxY, float64(o.y+o.h))
	}
	if !on {
		return 0, 0, 0, 0, 0, errPointOffscreen
	}
	if e.anyPointer == 0 {
		e.anyPointer = e.conn.NewID()
		if err := e.conn.Send(e.vpManager, 0, (&wire.Args{}).U32(e.seat).U32(e.anyPointer)); err != nil {
			return 0, 0, 0, 0, 0, err
		}
	}
	return e.anyPointer, p.X - minX, p.Y - minY, maxX - minX, maxY - minY, nil
}

// absoluteFrame converts an output-relative position to motion_absolute arguments with 1/64 px
// precision, clamped inside the output.
func absoluteFrame(x, y, w, h float64) (ux, uy, ew, eh uint32) {
	const sub = 64
	ew, eh = uint32(math.Max(1, math.Round(w*sub))), uint32(math.Max(1, math.Round(h*sub)))
	cx := math.Min(math.Max(math.Round(x*sub), 0), float64(ew-1))
	cy := math.Min(math.Max(math.Round(y*sub), 0), float64(eh-1))
	return uint32(cx), uint32(cy), ew, eh
}

func (e *Input) warp(p desktop.Point) (uint32, error) {
	ptr, x, y, w, h, err := e.pointerFor(p)
	if err != nil {
		return 0, err
	}
	ux, uy, ew, eh := absoluteFrame(x, y, w, h)
	if err := e.conn.Send(ptr, vpMotionAbsolute, (&wire.Args{}).U32(e.now()).U32(ux).U32(uy).U32(ew).U32(eh)); err != nil {
		return 0, err
	}
	if err := e.conn.Send(ptr, vpFrame, nil); err != nil {
		return 0, err
	}
	e.cursor, e.hasCursor = p, true
	return ptr, nil
}

// moveTo glides from the last position Dive set (Wayland does not reveal the real cursor) to the
// target, and returns the pointer device that ended there.
func (e *Input) moveTo(ctx context.Context, to desktop.Point) (uint32, error) {
	if _, _, _, _, _, err := e.pointerFor(to); err != nil {
		return 0, err
	}
	from := to
	if e.hasCursor {
		from = e.cursor
	}
	pts, stepDelay := interpolatePath(from, to)
	if e.StepDelay > 0 {
		stepDelay = e.StepDelay
	}
	var ptr uint32
	for i, pt := range pts {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		p, err := e.warp(pt)
		if errors.Is(err, errPointOffscreen) && i < len(pts)-1 {
			continue // the path crosses a gap between outputs
		}
		if err != nil {
			return 0, err
		}
		ptr = p
		if i < len(pts)-1 && stepDelay > 0 {
			if err := sleepContext(ctx, stepDelay); err != nil {
				return 0, err
			}
		}
	}
	return ptr, nil
}

func (e *Input) button(ptr, code uint32, pressed bool) error {
	state := uint32(0)
	if pressed {
		state = 1
		if e.held == nil {
			e.held = map[uint32]struct{}{}
		}
		e.held[code] = struct{}{}
	}
	if err := e.conn.Send(ptr, vpButton, (&wire.Args{}).U32(e.now()).U32(code).U32(state)); err != nil {
		return err
	}
	return e.conn.Send(ptr, vpFrame, nil)
}

// releaseHeld lets go of every button in held. On a new session that takes a new virtual pointer:
// the compositor tracks buttons per seat, not per device.
func (e *Input) releaseHeld() error {
	if len(e.held) == 0 {
		return nil
	}
	ptr, err := e.somePointer()
	if err != nil {
		return err
	}
	for code := range e.held {
		if err := e.button(ptr, code, false); err != nil {
			return err
		}
	}
	return nil
}

// somePointer returns a virtual pointer without moving it, preferably the one last used.
func (e *Input) somePointer() (uint32, error) {
	if e.hasCursor {
		if ptr, _, _, _, _, err := e.pointerFor(e.cursor); !errors.Is(err, errPointOffscreen) {
			return ptr, err
		}
	}
	for _, o := range e.outputs {
		ptr, _, _, _, _, err := e.pointerFor(desktop.Point{X: float64(o.x), Y: float64(o.y)})
		if !errors.Is(err, errPointOffscreen) {
			return ptr, err
		}
	}
	return 0, errPointOffscreen
}

func (e *Input) key(keycode uint32, pressed bool) error {
	state := uint32(0)
	if pressed {
		state = 1
	}
	return e.conn.Send(e.keyboard, vkKey, (&wire.Args{}).U32(e.now()).U32(keycode-evdevOffset).U32(state))
}

// baseKey presses or releases a base-layout key, keeping the modifier state in step.
func (e *Input) baseKey(keycode, mod uint32, pressed bool) error {
	if err := e.key(keycode, pressed); err != nil {
		return err
	}
	if mod == 0 {
		return nil
	}
	if pressed {
		e.mods |= mod
	} else {
		e.mods &^= mod
	}
	return e.conn.Send(e.keyboard, vkModifiers, (&wire.Args{}).U32(e.mods).U32(0).U32(0).U32(0))
}

func buttonCode(name string) uint32 {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "right":
		return btnRight
	case "middle":
		return btnMiddle
	default:
		return btnLeft
	}
}

// guardConn bounds blocking I/O on c by d (or ctx's deadline) and wakes it as soon as ctx is
// cancelled. The returned function must be called before c is used under another context; it
// waits for a cancellation callback that is already running.
func guardConn(ctx context.Context, c *wire.Conn, d time.Duration) func() {
	dl := time.Now().Add(d)
	if cd, ok := ctx.Deadline(); ok && cd.Before(dl) {
		dl = cd
	}
	_ = c.SetDeadline(dl)
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		_ = c.SetDeadline(time.Now())
	})
	return func() {
		if !stop() {
			<-done
		}
	}
}

// pendingGeometry reports whether a bound output has not received its logical geometry yet.
func (e *Input) pendingGeometry() bool {
	for _, o := range e.outputs {
		if !o.logical {
			return true
		}
	}
	return false
}
