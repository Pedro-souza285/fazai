package win32

import (
	"errors"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// fakeInput is a Windows input system in memory: it records batches, moves its cursor the way
// Windows scales absolute coordinates, and lets a test fail or cancel at any call.
type fakeInput struct {
	batches  [][]inputEvent
	rects    []desktop.Rect
	vx, vy   int32
	vw, vh   int32
	cx, cy   int32
	setCalls int

	cursorErr error
	swapped   bool
	offByOne  bool // Windows lands absolute moves one pixel right
	limit     int  // >0: insert at most this many events per batch
	blockAll  bool // insert nothing

	scans   map[uint16]uint16
	layout  map[rune]layoutKey
	onSend  func(evs []inputEvent)
	onCur   func(n int)
	onScan  func()
	onLay   func()
	curCall int
}

func newFakeInput() *fakeInput {
	return &fakeInput{
		rects:  []desktop.Rect{{X: 0, Y: 0, W: 1920, H: 1080}},
		vw:     1920,
		vh:     1080,
		cx:     10,
		cy:     10,
		scans:  map[uint16]uint16{},
		layout: map[rune]layoutKey{},
	}
}

func (f *fakeInput) send(evs []inputEvent) (int, error) {
	if f.onSend != nil {
		f.onSend(evs)
	}
	n := len(evs)
	if f.blockAll {
		n = 0
	} else if f.limit > 0 && n > f.limit {
		n = f.limit
	}
	f.batches = append(f.batches, append([]inputEvent(nil), evs[:n]...))
	for _, ev := range evs[:n] {
		if ev.mouse && ev.flags&mouseeventfAbsolute != 0 {
			f.cx = f.vx + int32(int64(ev.dx)*int64(f.vw)/65536)
			f.cy = f.vy + int32(int64(ev.dy)*int64(f.vh)/65536)
			if f.offByOne {
				f.cx++
			}
		}
	}
	return n, nil
}

func (f *fakeInput) cursor() (int32, int32, error) {
	f.curCall++
	if f.onCur != nil {
		f.onCur(f.curCall)
	}
	if f.cursorErr != nil {
		return 0, 0, f.cursorErr
	}
	return f.cx, f.cy, nil
}

func (f *fakeInput) setCursor(x, y int32) error {
	f.setCalls++
	f.cx, f.cy = x, y
	return nil
}

func (f *fakeInput) monitorRects() ([]desktop.Rect, error) { return f.rects, nil }

func (f *fakeInput) virtualScreen() (int32, int32, int32, int32, error) {
	if f.vw <= 0 || f.vh <= 0 {
		return 0, 0, 0, 0, errors.New("no virtual screen")
	}
	return f.vx, f.vy, f.vw, f.vh, nil
}

func (f *fakeInput) buttonsSwapped() bool { return f.swapped }

func (f *fakeInput) scanCode(vk uint16) uint16 {
	if f.onScan != nil {
		f.onScan()
	}
	return f.scans[vk]
}

func (f *fakeInput) layoutKey(r rune) (layoutKey, bool) {
	if f.onLay != nil {
		f.onLay()
	}
	k, ok := f.layout[r]
	return k, ok
}

// all returns every inserted event in order.
func (f *fakeInput) all() []inputEvent {
	var out []inputEvent
	for _, b := range f.batches {
		out = append(out, b...)
	}
	return out
}

// pressed returns the button and key events (no moves or wheel), in order.
func (f *fakeInput) pressed() []inputEvent {
	var out []inputEvent
	for _, ev := range f.all() {
		if !ev.mouse || ev.flags&^(mouseeventfMove|mouseeventfAbsolute|mouseeventfVirtualDesk|mouseeventfWheel|mouseeventfHWheel) != 0 {
			out = append(out, ev)
		}
	}
	return out
}
