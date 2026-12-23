package win32

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// SendInput flags (winuser.h).
const (
	mouseeventfMove        = 0x0001
	mouseeventfLeftDown    = 0x0002
	mouseeventfLeftUp      = 0x0004
	mouseeventfRightDown   = 0x0008
	mouseeventfRightUp     = 0x0010
	mouseeventfMiddleDown  = 0x0020
	mouseeventfMiddleUp    = 0x0040
	mouseeventfWheel       = 0x0800
	mouseeventfHWheel      = 0x1000
	mouseeventfVirtualDesk = 0x4000
	mouseeventfAbsolute    = 0x8000

	keyeventfExtendedKey = 0x0001
	keyeventfKeyUp       = 0x0002
	keyeventfUnicode     = 0x0004

	wheelDelta = 120
	// maxScrollSteps keeps steps*wheelDelta inside a 32-bit wheel delta; checked before multiplying.
	maxScrollSteps = math.MaxInt32 / wheelDelta
)

const (
	textKeyDelay = 2 * time.Millisecond  // same pacing as the Wayland backend
	dragPause    = 40 * time.Millisecond // toolkits need a press before motion to start a drag
	maxBatch     = 64                    // events in one SendInput call; fazai's largest is a chord
)

// physicalButtons pairs each SendInput button's down flag with its up flag. SendInput's buttons
// are physical ones: what is pressed is tracked by these flags, never by the logical button.
var physicalButtons = [...][2]uint32{
	{mouseeventfLeftDown, mouseeventfLeftUp},
	{mouseeventfRightDown, mouseeventfRightUp},
	{mouseeventfMiddleDown, mouseeventfMiddleUp},
}

// errBlocked stands in for the missing error when SendInput inserts fewer events than asked
// without setting one, which is what User Interface Privilege Isolation does.
var errBlocked = errors.New("blocked by Windows (a higher-integrity window may be focused)")

// inputEvent is one INPUT record, kept platform neutral so the sequences are tested on Linux.
// A batch is all mouse or all keyboard events.
type inputEvent struct {
	mouse bool
	flags uint32

	// Mouse: absolute 0..65535 position, or the wheel delta.
	dx, dy    int32
	mouseData int32

	// Keyboard: virtual key, or the UTF-16 unit with keyeventfUnicode.
	vk, scan uint16
}

// inputSystem is what Input needs from Windows. The real one calls user32; tests fake it.
type inputSystem interface {
	// send inserts the events in one SendInput call and returns how many Windows inserted.
	send(evs []inputEvent) (int, error)
	cursor() (x, y int32, err error)
	setCursor(x, y int32) error
	// monitorRects are the monitors in desktop coordinates; points outside all of them are offscreen.
	monitorRects() ([]desktop.Rect, error)
	// virtualScreen is the bounding box of every monitor, the space of absolute mouse coordinates.
	virtualScreen() (x, y, w, h int32, err error)
	// buttonsSwapped reports the left-handed setting: SendInput's buttons are physical ones.
	buttonsSwapped() bool
	// scanCode returns the active layout's scan code for vk, 0 when unknown.
	scanCode(vk uint16) uint16
	// layoutKey returns the key and modifiers that type r on the active layout.
	layoutKey(r rune) (layoutKey, bool)
}

// keyID names a key Windows considers down after a key event, so it can be released the same way.
type keyID struct {
	vk, scan uint16
	flags    uint32 // keyeventfExtendedKey | keyeventfUnicode
}

// Input sends synthetic pointer and keyboard events with SendInput. Windows marks them injected,
// which is how the takeover hooks tell them from the user's. Every method returns with no key or
// button left down: what a failed or cancelled action pressed is released before it returns, and
// what Windows refused to release stays tracked for the next call and ReleaseAll.
type Input struct {
	mu      sync.Mutex
	sys     inputSystem
	held    map[keyID]bool
	buttons map[uint32]bool // physical down flags

	// StepDelay overrides the pause between glide steps (tests set it to keep runs short).
	StepDelay time.Duration
}

var _ desktop.Input = (*Input)(nil)

func newInput(sys inputSystem) *Input {
	return &Input{sys: sys, held: map[keyID]bool{}, buttons: map[uint32]bool{}}
}

// run serializes an action. Anything still held from an earlier failure is released first, and
// the action does not start if that fails: typing with a stuck Ctrl would fire shortcuts.
func (e *Input) run(ctx context.Context, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.releaseLocked(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := fn()
	if rerr := e.releaseLocked(); rerr != nil {
		err = errors.Join(err, rerr)
	}
	return err
}

// send sends one batch of an action: nothing goes once ctx is done. Releases use sendLocked.
func (e *Input) send(ctx context.Context, evs []inputEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return e.sendLocked(evs)
}

// sendLocked sends one batch and records what it left pressed. A partial insert is an error; the
// caller's run releases whatever the inserted part pressed.
func (e *Input) sendLocked(evs []inputEvent) error {
	if len(evs) == 0 {
		return nil
	}
	if len(evs) > maxBatch {
		return fmt.Errorf("win32: %d input events in one batch, at most %d", len(evs), maxBatch)
	}
	n, err := e.sys.send(evs)
	n = max(0, min(n, len(evs)))
	for _, ev := range evs[:n] {
		e.note(ev)
	}
	if n == len(evs) {
		return nil
	}
	if err == nil {
		err = errBlocked
	}
	return fmt.Errorf("win32: Windows inserted %d of %d input events: %w", n, len(evs), err)
}

// note tracks the key and button state one inserted event leaves behind.
func (e *Input) note(ev inputEvent) {
	if !ev.mouse {
		id := keyID{vk: ev.vk, scan: ev.scan, flags: ev.flags & (keyeventfExtendedKey | keyeventfUnicode)}
		if ev.flags&keyeventfKeyUp != 0 {
			delete(e.held, id)
		} else {
			e.held[id] = true
		}
		return
	}
	for _, b := range physicalButtons {
		if ev.flags&b[0] != 0 {
			e.buttons[b[0]] = true
		}
		if ev.flags&b[1] != 0 {
			delete(e.buttons, b[0])
		}
	}
}

// releaseLocked releases every key and button fazai holds, in one batch per device.
func (e *Input) releaseLocked() error {
	keys := make([]keyID, 0, len(e.held))
	for id := range e.held {
		keys = append(keys, id)
	}
	// Deterministic order: modifiers last, so a held letter never goes up as a shortcut.
	slices.SortFunc(keys, func(a, b keyID) int {
		if ma, mb := slices.Contains(modifierVKs, a.vk), slices.Contains(modifierVKs, b.vk); ma != mb {
			if ma {
				return 1
			}
			return -1
		}
		if a.vk != b.vk {
			return int(a.vk) - int(b.vk)
		}
		return int(a.scan) - int(b.scan)
	})
	var kevs []inputEvent
	for _, id := range keys {
		kevs = append(kevs, inputEvent{vk: id.vk, scan: id.scan, flags: id.flags | keyeventfKeyUp})
	}
	var mevs []inputEvent
	for _, b := range physicalButtons {
		if e.buttons[b[0]] {
			mevs = append(mevs, inputEvent{mouse: true, flags: b[1]})
		}
	}
	kerr := e.sendLocked(kevs)
	merr := e.sendLocked(mevs)
	if err := errors.Join(kerr, merr); err != nil {
		return fmt.Errorf("win32: release held input: %w", err)
	}
	return nil
}

// physicalButton is the SendInput down and up flags for b under the current swap setting. The
// pair is read once per press and the up is never recomputed.
func (e *Input) physicalButton(b desktop.Button) (down, up uint32) {
	i := 0
	switch b {
	case desktop.ButtonRight:
		i = 1
	case desktop.ButtonMiddle:
		i = 2
	}
	if i < 2 && e.sys.buttonsSwapped() {
		i = 1 - i
	}
	return physicalButtons[i][0], physicalButtons[i][1]
}

// screenBox is the virtual screen at the time of an action.
type screenBox struct{ x, y, w, h int32 }

func (s screenBox) contains(x, y int32) bool {
	return int64(x) >= int64(s.x) && int64(y) >= int64(s.y) &&
		int64(x) < int64(s.x)+int64(s.w) && int64(y) < int64(s.y)+int64(s.h)
}

// target maps p to the pixel that holds it, rejecting points outside every monitor, including the
// gaps between monitors of different sizes, and points the current virtual screen does not cover
// (a monitor list from before a layout change): input never clamps.
func (e *Input) target(p desktop.Point) (x, y int32, vs screenBox, err error) {
	if !p.Finite() {
		return 0, 0, vs, fmt.Errorf("%w: (%v, %v)", desktop.ErrOffscreen, p.X, p.Y)
	}
	rects, err := e.sys.monitorRects()
	if err != nil {
		return 0, 0, vs, err
	}
	inside := false
	for _, r := range rects {
		if r.Contains(p) {
			inside = true
			break
		}
	}
	if !inside {
		return 0, 0, vs, fmt.Errorf("%w: (%.0f, %.0f)", desktop.ErrOffscreen, p.X, p.Y)
	}
	fx, fy := math.Floor(p.X), math.Floor(p.Y)
	if fx < math.MinInt32 || fx > math.MaxInt32 || fy < math.MinInt32 || fy > math.MaxInt32 {
		return 0, 0, vs, fmt.Errorf("%w: (%.0f, %.0f)", desktop.ErrOffscreen, p.X, p.Y)
	}
	x, y = int32(fx), int32(fy)
	vs.x, vs.y, vs.w, vs.h, err = e.sys.virtualScreen()
	if err != nil {
		return 0, 0, vs, err
	}
	if !vs.contains(x, y) {
		return 0, 0, vs, fmt.Errorf("%w: (%d, %d) is outside the current screen layout", desktop.ErrOffscreen, x, y)
	}
	return x, y, vs, nil
}

// normalize maps a virtual-desktop pixel to SendInput's absolute range, 0..65535 over the
// virtual desktop (MOUSEEVENTF_VIRTUALDESK). Windows scales back as origin + n*size/65536,
// truncated, so the smallest n at or past the pixel's left edge lands inside it.
func normalize(v, origin, size int32) int32 {
	if size <= 1 {
		return 0
	}
	n := ((int64(v)-int64(origin))*65536 + int64(size) - 1) / int64(size)
	return int32(max(0, min(n, 65535)))
}

// glidePath is a short eased path, like the Wayland backend's, so hover effects and drag
// thresholds see motion the way they do from a hand.
func glidePath(fx, fy, tx, ty int32) ([][2]int32, time.Duration) {
	ddx, ddy := float64(tx)-float64(fx), float64(ty)-float64(fy)
	dist := math.Hypot(ddx, ddy)
	if dist < 1 {
		return [][2]int32{{tx, ty}}, 0
	}
	totalMS := 35 + 26*math.Log1p(dist)
	steps := max(5, min(20, int(math.Round(totalMS/12))))
	pts := make([][2]int32, 0, steps)
	for i := 1; i < steps; i++ {
		t := 1 - math.Pow(1-float64(i)/float64(steps), 3) // ease-out cubic
		// Between the two int32 ends, so the conversion cannot overflow.
		pts = append(pts, [2]int32{
			int32(math.Round(float64(fx) + ddx*t)),
			int32(math.Round(float64(fy) + ddy*t)),
		})
	}
	pts = append(pts, [2]int32{tx, ty})
	return pts, time.Duration(totalMS/float64(steps)) * time.Millisecond
}

// moveTo glides to p and confirms the pointer is there. Windows may round an absolute position to
// a neighbouring pixel; SetCursorPos then puts it exactly. A pointer that still is not there (a
// cursor clip, or the user moving the mouse) fails the action rather than clicking elsewhere.
func (e *Input) moveTo(ctx context.Context, p desktop.Point) error {
	x, y, vs, err := e.target(p)
	if err != nil {
		return err
	}
	fx, fy, err := e.sys.cursor()
	if err != nil {
		return fmt.Errorf("win32: read the pointer position: %w", err)
	}
	path, delay := glidePath(fx, fy, x, y)
	if e.StepDelay > 0 {
		delay = e.StepDelay
	}
	for i, pt := range path {
		ev := inputEvent{mouse: true, dx: normalize(pt[0], vs.x, vs.w), dy: normalize(pt[1], vs.y, vs.h),
			flags: mouseeventfMove | mouseeventfAbsolute | mouseeventfVirtualDesk}
		if err := e.send(ctx, []inputEvent{ev}); err != nil {
			return err
		}
		if i < len(path)-1 {
			if err := sleep(ctx, delay); err != nil {
				return err
			}
		}
	}
	return e.confirmCursor(ctx, x, y)
}

func (e *Input) confirmCursor(ctx context.Context, x, y int32) error {
	cx, cy, err := e.sys.cursor()
	if err != nil {
		return fmt.Errorf("win32: read the pointer position: %w", err)
	}
	if cx == x && cy == y {
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := e.sys.setCursor(x, y); err != nil {
		return fmt.Errorf("win32: place the pointer at (%d, %d): %w", x, y, err)
	}
	if cx, cy, err = e.sys.cursor(); err != nil {
		return fmt.Errorf("win32: read the pointer position: %w", err)
	}
	if cx != x || cy != y {
		return fmt.Errorf("win32: the pointer is at (%d, %d), not (%d, %d)", cx, cy, x, y)
	}
	return ctx.Err()
}

// Move glides the pointer to p.
func (e *Input) Move(ctx context.Context, p desktop.Point) error {
	return e.run(ctx, func() error { return e.moveTo(ctx, p) })
}

// Click moves to p and clicks b count times (1 to 3), all clicks in one batch so nothing the
// user does lands between them.
func (e *Input) Click(ctx context.Context, p desktop.Point, b desktop.Button, count int) error {
	if count < 1 || count > 3 {
		return fmt.Errorf("win32: click count %d out of range", count)
	}
	if b != desktop.ButtonLeft && b != desktop.ButtonRight && b != desktop.ButtonMiddle {
		return fmt.Errorf("win32: unknown mouse button %d", b)
	}
	return e.run(ctx, func() error {
		if err := e.moveTo(ctx, p); err != nil {
			return err
		}
		down, up := e.physicalButton(b)
		evs := make([]inputEvent, 0, 2*count)
		for range count {
			evs = append(evs, inputEvent{mouse: true, flags: down}, inputEvent{mouse: true, flags: up})
		}
		return e.send(ctx, evs)
	})
}

// Drag presses the left button at from, glides to to and releases there. Both ends are checked
// before anything is pressed.
func (e *Input) Drag(ctx context.Context, from, to desktop.Point) error {
	return e.run(ctx, func() error {
		for _, p := range []desktop.Point{from, to} {
			if _, _, _, err := e.target(p); err != nil {
				return err
			}
		}
		if err := e.moveTo(ctx, from); err != nil {
			return err
		}
		down, up := e.physicalButton(desktop.ButtonLeft)
		if err := e.send(ctx, []inputEvent{{mouse: true, flags: down}}); err != nil {
			return err
		}
		if err := sleep(ctx, dragPause); err != nil {
			return err
		}
		if err := e.moveTo(ctx, to); err != nil {
			return err
		}
		return e.send(ctx, []inputEvent{{mouse: true, flags: up}})
	})
}

// Scroll moves to p and turns the wheel dy detents down and dx detents right.
func (e *Input) Scroll(ctx context.Context, p desktop.Point, dx, dy int) error {
	for _, s := range []int{dx, dy} {
		if s > maxScrollSteps || s < -maxScrollSteps {
			return fmt.Errorf("win32: scroll steps %d out of range", s)
		}
	}
	return e.run(ctx, func() error {
		if err := e.moveTo(ctx, p); err != nil {
			return err
		}
		var evs []inputEvent
		if dy != 0 {
			// Windows wheel data is positive away from the user (up); fazai's dy is positive down.
			evs = append(evs, inputEvent{mouse: true, flags: mouseeventfWheel, mouseData: int32(-dy) * wheelDelta})
		}
		if dx != 0 {
			evs = append(evs, inputEvent{mouse: true, flags: mouseeventfHWheel, mouseData: int32(dx) * wheelDelta})
		}
		return e.send(ctx, evs)
	})
}

// keyDown is the press of vk; its release is the same event with keyeventfKeyUp, so the scan
// code and flags match even if the layout changes in between.
func (e *Input) keyDown(vk uint16) inputEvent {
	ev := inputEvent{vk: vk, scan: e.sys.scanCode(vk)}
	if extendedVK(vk) {
		ev.flags |= keyeventfExtendedKey
	}
	return ev
}

func keyUp(down inputEvent) inputEvent {
	down.flags |= keyeventfKeyUp
	return down
}

// chordVKs resolves key tokens to the virtual keys to press, in order. A punctuation token adds
// the modifiers the active layout needs for it; a key already in the chord is pressed once.
func (e *Input) chordVKs(keys []string) ([]uint16, error) {
	if len(keys) == 0 {
		return nil, errors.New("win32: no keys")
	}
	var vks []uint16
	add := func(vk uint16) {
		if !slices.Contains(vks, vk) {
			vks = append(vks, vk)
		}
	}
	for _, k := range keys {
		t, ok := parseKey(k)
		if !ok {
			return nil, fmt.Errorf("win32: unknown key %q", k)
		}
		if t.char == 0 {
			add(t.vk)
			continue
		}
		lk, ok := e.sys.layoutKey(t.char)
		if !ok || lk.vk == 0 {
			return nil, fmt.Errorf("win32: the active keyboard layout has no key for %q", k)
		}
		if lk.ctrl {
			add(vkLControl)
		}
		if lk.alt {
			add(vkLMenu)
		}
		if lk.shift {
			add(vkLShift)
		}
		add(lk.vk)
	}
	if 2*len(vks) > maxBatch {
		return nil, fmt.Errorf("win32: chord of %d keys is too long", len(vks))
	}
	return vks, nil
}

// Keys presses a chord and releases it in reverse order, in one batch so the user's own typing
// cannot interleave with it.
func (e *Input) Keys(ctx context.Context, keys []string) error {
	if len(keys) == 0 {
		return errors.New("win32: no keys")
	}
	return e.run(ctx, func() error {
		vks, err := e.chordVKs(keys)
		if err != nil {
			return err
		}
		evs := make([]inputEvent, 0, 2*len(vks))
		for _, vk := range vks {
			evs = append(evs, e.keyDown(vk))
		}
		for i := len(vks) - 1; i >= 0; i-- {
			evs = append(evs, keyUp(evs[i]))
		}
		return e.send(ctx, evs)
	})
}

// checkText rejects text Type cannot enter faithfully: invalid UTF-8 (it would become U+FFFD)
// and control characters other than newline and tab (a VK_PACKET backspace erases text).
func checkText(text string) error {
	if !utf8.ValidString(text) {
		return errors.New("win32: text is not valid UTF-8")
	}
	for i, r := range text {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return fmt.Errorf("win32: text has control character %U at byte %d", r, i)
		}
	}
	return nil
}

// runeEvents is one character as key events. Newline and tab are Enter and Tab, so apps that
// read virtual keys see them; everything else goes as UTF-16 units with KEYEVENTF_UNICODE, which
// no keyboard layout or Caps Lock changes. Each unit goes down and up before the next, so a pair
// outside the BMP reaches the window as two WM_CHARs, high surrogate first.
func (e *Input) runeEvents(r rune) []inputEvent {
	switch r {
	case '\n':
		d := e.keyDown(vkReturn)
		return []inputEvent{d, keyUp(d)}
	case '\t':
		d := e.keyDown(vkTab)
		return []inputEvent{d, keyUp(d)}
	}
	var units [2]uint16
	us := units[:1]
	if r1, r2 := utf16.EncodeRune(r); r1 != unicode.ReplacementChar {
		units[0], units[1], us = uint16(r1), uint16(r2), units[:2]
	} else {
		units[0] = uint16(r)
	}
	evs := make([]inputEvent, 0, 2*len(us))
	for _, u := range us {
		d := inputEvent{scan: u, flags: keyeventfUnicode}
		evs = append(evs, d, keyUp(d))
	}
	return evs
}

// normalNewlines turns CRLF and lone CR into newlines.
func normalNewlines(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}

// CheckText reports whether Type can enter text.
func (e *Input) CheckText(text string) error { return checkText(normalNewlines(text)) }

// Type enters text exactly, independent of the keyboard layout. CRLF and lone CR are newlines.
func (e *Input) Type(ctx context.Context, text string) error {
	text = normalNewlines(text)
	if err := checkText(text); err != nil {
		return err
	}
	return e.run(ctx, func() error {
		first := true
		for _, r := range text {
			if !first {
				if err := sleep(ctx, textKeyDelay); err != nil {
					return err
				}
			}
			first = false
			if err := e.send(ctx, e.runeEvents(r)); err != nil {
				return err
			}
		}
		return nil
	})
}

// ReleaseAll releases every key and button fazai still holds. It runs even when ctx is done: it
// is the cleanup after a cancelled action.
func (e *Input) ReleaseAll(context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.releaseLocked()
}

// nudge sends an empty relative move. The process that sent the last input may set the foreground
// window, which is how Focus gets past Windows' foreground lock without pressing any key.
func (e *Input) nudge(ctx context.Context) error {
	return e.run(ctx, func() error {
		return e.send(ctx, []inputEvent{{mouse: true, flags: mouseeventfMove}})
	})
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
