package winsys

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

// fakeClipboard is clipboardOS over Go memory. It records the calls in order, checks every read
// stays inside its block, and tracks who owns each block.
type fakeClipboard struct {
	calls []string

	clock time.Time

	busyOpens int // open fails this many times before succeeding
	ownerHwnd uintptr
	opened    bool
	openOwner uintptr
	owner     uintptr // clipboard owner set by EmptyClipboard

	format  bool
	content uintptr // handle the clipboard holds, 0 when empty

	blocks   map[uintptr][]uint16
	sizes    map[uintptr]uintptr // byte size override
	freed    map[uintptr]bool
	locks    map[uintptr]int
	nextH    uintptr
	threadIn int

	failOwner, failOpen, failEmpty, failSet, failAlloc, failClose, failSize, failLock, failCopy, failData bool

	// onSleep, onOpened and onEmpty run inside sleep, a successful open and empty: a test cancels
	// from there.
	onSleep, onOpened, onEmpty func()
}

func newFake() *fakeClipboard {
	return &fakeClipboard{
		clock:     time.Unix(1000, 0),
		ownerHwnd: 0x5150,
		blocks:    map[uintptr][]uint16{},
		sizes:     map[uintptr]uintptr{},
		freed:     map[uintptr]bool{},
		locks:     map[uintptr]int{},
		nextH:     0x1000,
	}
}

var errFake = errors.New("fake failure")

func (f *fakeClipboard) log(s string, args ...any) {
	f.calls = append(f.calls, fmt.Sprintf(s, args...))
}

func (f *fakeClipboard) lockThread() func() {
	f.log("lockThread")
	f.threadIn++
	return func() { f.log("unlockThread"); f.threadIn-- }
}
func (f *fakeClipboard) now() time.Time { return f.clock }
func (f *fakeClipboard) sleep(d time.Duration) {
	f.clock = f.clock.Add(d)
	if f.onSleep != nil {
		f.onSleep()
	}
}

func (f *fakeClipboard) newOwner() (uintptr, func(), error) {
	f.log("newOwner")
	if f.failOwner {
		return 0, nil, errFake
	}
	return f.ownerHwnd, func() {
		if f.opened {
			panic("owner destroyed while the clipboard is open")
		}
		f.log("destroyOwner")
	}, nil
}

func (f *fakeClipboard) open(owner uintptr) (bool, error) {
	f.log("open(%#x)", owner)
	if f.failOpen {
		return false, errFake
	}
	if f.busyOpens > 0 {
		f.busyOpens--
		return false, nil
	}
	f.opened, f.openOwner = true, owner
	if f.onOpened != nil {
		f.onOpened()
	}
	return true, nil
}

func (f *fakeClipboard) close() error {
	f.log("close")
	f.opened = false
	if f.failClose {
		return errFake
	}
	return nil
}

func (f *fakeClipboard) empty() error {
	f.log("empty")
	if f.onEmpty != nil {
		f.onEmpty()
	}
	if f.failEmpty {
		return errFake
	}
	if f.content != 0 {
		f.release(f.content)
	}
	f.content, f.format = 0, false
	// Win32: EmptyClipboard makes the open owner the clipboard owner; NULL makes SetClipboardData fail.
	f.owner = f.openOwner
	return nil
}

func (f *fakeClipboard) available(uint32) (bool, error) { f.log("available"); return f.format, nil }

func (f *fakeClipboard) data(uint32) (uintptr, error) {
	f.log("data")
	if f.failData {
		return 0, errFake
	}
	return f.content, nil
}

func (f *fakeClipboard) setData(format uint32, h uintptr) error {
	f.log("setData")
	if format != cfUnicodeText {
		return errFake
	}
	if f.failSet || f.owner == 0 {
		return errFake
	}
	if f.locks[h] != 0 {
		return errors.New("setData of a locked block")
	}
	f.content, f.format = h, true
	return nil
}

func (f *fakeClipboard) globalText(units []uint16) (uintptr, error) {
	f.log("globalText")
	if f.failAlloc {
		return 0, errFake
	}
	return f.put(units), nil
}

func (f *fakeClipboard) put(units []uint16) uintptr {
	f.nextH += 0x1000000 // far apart: blocks never overlap
	f.blocks[f.nextH] = slices.Clone(units)
	return f.nextH
}

func (f *fakeClipboard) release(h uintptr) {
	if f.freed[h] {
		panic("double free")
	}
	f.freed[h] = true
}

func (f *fakeClipboard) free(h uintptr) {
	f.log("free")
	if h == f.content {
		panic("freed memory the clipboard owns")
	}
	f.release(h)
}

func (f *fakeClipboard) size(h uintptr) (uintptr, error) {
	f.log("size")
	if f.failSize {
		return 0, errFake
	}
	if s, ok := f.sizes[h]; ok {
		return s, nil
	}
	return uintptr(len(f.blocks[h])) * 2, nil
}

func (f *fakeClipboard) lock(h uintptr) (uintptr, error) {
	f.log("lock")
	if f.failLock {
		return 0, errFake
	}
	f.locks[h]++
	return h, nil // the fake's address of a block is its handle
}

func (f *fakeClipboard) unlock(h uintptr) {
	f.log("unlock")
	f.locks[h]--
}

func (f *fakeClipboard) copyUnits(p uintptr, n int) ([]uint16, error) {
	if f.failCopy {
		return nil, errFake
	}
	for base, b := range f.blocks {
		end := base + uintptr(len(b))*2
		if p >= base && p < end {
			if f.locks[base] <= 0 {
				return nil, errors.New("read of an unlocked block")
			}
			off := (p - base) / 2
			if n <= 0 || off+uintptr(n) > uintptr(len(b)) {
				return nil, fmt.Errorf("read past the block: offset %d + %d > %d", off, n, len(b))
			}
			return slices.Clone(b[off : off+uintptr(n)]), nil
		}
	}
	return nil, fmt.Errorf("read of unknown address %#x", p)
}

func (f *fakeClipboard) balanced(t *testing.T) {
	t.Helper()
	if f.threadIn != 0 {
		t.Errorf("thread locks unbalanced: %d", f.threadIn)
	}
	if f.opened {
		t.Error("clipboard left open")
	}
	for h, n := range f.locks {
		if n != 0 {
			t.Errorf("block %#x lock count %d", h, n)
		}
	}
}

// leaked reports blocks neither freed nor held by the clipboard.
func (f *fakeClipboard) leaked() []uintptr {
	var out []uintptr
	for h := range f.blocks {
		if !f.freed[h] && h != f.content {
			out = append(out, h)
		}
	}
	return out
}

func (f *fakeClipboard) setText(s string) {
	units := append(utf16.Encode([]rune(s)), 0)
	f.content, f.format = f.put(units), true
}

func TestWriteClipboardUsesOwnedWindow(t *testing.T) {
	f := newFake()
	if err := writeClipboard(f, time.Second, "héllo 😀"); err != nil {
		t.Fatal(err)
	}
	want := []string{"globalText", "lockThread", "newOwner", "open(0x5150)", "empty", "setData", "close", "destroyOwner", "unlockThread"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls\n got %v\nwant %v", f.calls, want)
	}
	if got := f.blocks[f.content]; !slices.Equal(got, append(utf16.Encode([]rune("héllo 😀")), 0)) {
		t.Fatalf("clipboard holds %x", got)
	}
	if l := f.leaked(); len(l) != 0 {
		t.Fatalf("leaked %v", l)
	}
	f.balanced(t)
}

// TestWriteClipboardNullOwnerFails pins why the owner window exists: the fake, like Win32, refuses
// SetClipboardData after EmptyClipboard with a NULL owner. A write that opened with 0 would fail.
func TestWriteClipboardNullOwnerFails(t *testing.T) {
	f := newFake()
	f.ownerHwnd = 0
	err := writeClipboard(f, time.Second, "x")
	if err == nil {
		t.Fatal("write without an owner window succeeded")
	}
	if slices.Contains(f.calls, "open(0x0)") {
		t.Fatalf("opened the clipboard with a NULL owner: %v", f.calls)
	}
	if l := f.leaked(); len(l) != 0 {
		t.Fatalf("leaked %v", l)
	}
	f.balanced(t)
}

func TestWriteClipboardFailures(t *testing.T) {
	cases := []struct {
		name    string
		set     func(*fakeClipboard)
		touched bool // the clipboard was opened
		emptied bool
	}{
		{"alloc", func(f *fakeClipboard) { f.failAlloc = true }, false, false},
		{"owner", func(f *fakeClipboard) { f.failOwner = true }, false, false},
		{"open", func(f *fakeClipboard) { f.failOpen = true }, false, false},
		{"busy", func(f *fakeClipboard) { f.busyOpens = 1 << 30 }, false, false},
		{"empty", func(f *fakeClipboard) { f.failEmpty = true }, true, false},
		{"set", func(f *fakeClipboard) { f.failSet = true }, true, true},
		{"close", func(f *fakeClipboard) { f.failClose = true }, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake()
			f.setText("previous")
			prev := f.content
			c.set(f)
			err := writeClipboard(f, 100*time.Millisecond, "new")
			if err == nil {
				t.Fatal("no error")
			}
			if c.name == "busy" && !errors.Is(err, ErrClipboardBusy) {
				t.Fatalf("got %v, want ErrClipboardBusy", err)
			}
			if got := slices.Contains(f.calls, "close"); got != c.touched {
				t.Fatalf("closed %v, want %v: %v", got, c.touched, f.calls)
			}
			if !c.emptied && f.content != prev {
				t.Fatalf("previous clipboard content lost: %v", f.calls)
			}
			if l := f.leaked(); len(l) != 0 {
				t.Fatalf("leaked %v: %v", l, f.calls)
			}
			if c.name != "alloc" && c.name != "owner" && slices.Contains(f.calls, "newOwner") && !slices.Contains(f.calls, "destroyOwner") {
				t.Fatalf("owner window not destroyed: %v", f.calls)
			}
			f.balanced(t)
		})
	}
}

func TestWriteClipboardBusyRetriesUntilTimeout(t *testing.T) {
	f := newFake()
	f.busyOpens = 3
	if err := writeClipboard(f, time.Second, "x"); err != nil {
		t.Fatalf("busy three times then free: %v", err)
	}
	f = newFake()
	f.busyOpens = 1 << 30
	start := f.clock
	if err := writeClipboard(f, 200*time.Millisecond, "x"); !errors.Is(err, ErrClipboardBusy) {
		t.Fatalf("got %v", err)
	}
	if waited := f.clock.Sub(start); waited < 200*time.Millisecond || waited > 200*time.Millisecond+clipboardRetry {
		t.Fatalf("waited %s", waited)
	}
}

func TestWriteClipboardEmptyText(t *testing.T) {
	f := newFake()
	f.setText("previous")
	if err := writeClipboard(f, time.Second, ""); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(f.calls, "globalText") || slices.Contains(f.calls, "setData") {
		t.Fatalf("empty text allocated or set data: %v", f.calls)
	}
	if f.content != 0 || !slices.Contains(f.calls, "empty") {
		t.Fatalf("clipboard not emptied: %v", f.calls)
	}
	f.balanced(t)
}

func TestWriteClipboardRefusesBeforeTouching(t *testing.T) {
	for _, text := range []string{"a\x00b", "\xff", strings.Repeat("a", MaxClipboardWriteBytes+1)} {
		f := newFake()
		if err := writeClipboard(f, time.Second, text); err == nil {
			t.Fatalf("%.10q accepted", text)
		}
		if len(f.calls) != 0 {
			t.Fatalf("%.10q touched the clipboard: %v", text, f.calls)
		}
	}
	f := newFake()
	if err := writeClipboard(f, -time.Second, "x"); err == nil {
		t.Fatal("negative timeout accepted")
	}
	if slices.Contains(f.calls, "empty") || len(f.leaked()) != 0 {
		t.Fatalf("negative timeout: %v, leaked %v", f.calls, f.leaked())
	}
	f.balanced(t)
}

func TestReadClipboard(t *testing.T) {
	f := newFake()
	f.setText("héllo 😀")
	got, dropped, err := readClipboard(f, time.Second, 100)
	if err != nil || got != "héllo 😀" || dropped != 0 {
		t.Fatalf("got %q %d %v", got, dropped, err)
	}
	want := []string{"lockThread", "open(0x0)", "available", "data", "size", "lock", "unlock", "close", "unlockThread"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls\n got %v\nwant %v", f.calls, want)
	}
	if f.freed[f.content] {
		t.Fatal("read freed the clipboard's memory")
	}
	f.balanced(t)
}

func TestReadClipboardBounded(t *testing.T) {
	f := newFake()
	f.setText("aé😀b")
	got, dropped, err := readClipboard(f, time.Second, 2)
	if err != nil || got != "a" || dropped != 7 {
		t.Fatalf("got %q %d %v", got, dropped, err)
	}
	f.balanced(t)
}

func TestReadClipboardChunks(t *testing.T) {
	// A surrogate pair straddles the first chunk boundary; the block has no NUL and an odd size.
	units := make([]uint16, 0, clipboardChunkUnits*2+3)
	for len(units) < clipboardChunkUnits-1 {
		units = append(units, 'a')
	}
	units = append(units, 0xD83D, 0xDE00) // units clipboardChunkUnits-1 and clipboardChunkUnits
	for len(units) < clipboardChunkUnits*2+3 {
		units = append(units, 'b')
	}
	f := newFake()
	h := f.put(units)
	f.content, f.format = h, true
	f.sizes[h] = uintptr(len(units))*2 + 1
	got, dropped, err := readClipboard(f, time.Second, 1<<30)
	if err != nil || dropped != 0 {
		t.Fatalf("err %v dropped %d", err, dropped)
	}
	want := strings.Repeat("a", clipboardChunkUnits-1) + "😀" + strings.Repeat("b", clipboardChunkUnits+2)
	if got != want {
		t.Fatalf("decoded %d bytes, want %d", len(got), len(want))
	}
	f.balanced(t)
}

func TestReadClipboardSizeSmallerThanText(t *testing.T) {
	// GlobalSize bounds the read even when the block's text would run on.
	f := newFake()
	f.setText("abcdef")
	f.sizes[f.content] = 6 // three units
	got, _, err := readClipboard(f, time.Second, 100)
	if err != nil || got != "abc" {
		t.Fatalf("got %q %v", got, err)
	}
}

func TestReadClipboardFailures(t *testing.T) {
	cases := map[string]func(*fakeClipboard){
		"size":  func(f *fakeClipboard) { f.failSize = true },
		"zero":  func(f *fakeClipboard) { f.sizes[f.content] = 0 },
		"lock":  func(f *fakeClipboard) { f.failLock = true },
		"copy":  func(f *fakeClipboard) { f.failCopy = true },
		"data":  func(f *fakeClipboard) { f.failData = true },
		"null":  func(f *fakeClipboard) { f.content = 0 },
		"close": func(f *fakeClipboard) { f.failClose = true },
		"open":  func(f *fakeClipboard) { f.failOpen = true },
		"busy":  func(f *fakeClipboard) { f.busyOpens = 1 << 30 },
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			f.setText("text")
			set(f)
			got, dropped, err := readClipboard(f, 50*time.Millisecond, 100)
			if err == nil || got != "" || dropped != 0 {
				t.Fatalf("got %q %d %v", got, dropped, err)
			}
			if errors.Is(err, ErrClipboardEmpty) {
				t.Fatalf("a failure reads as empty: %v", err)
			}
			f.balanced(t)
		})
	}
}

func TestReadClipboardEmpty(t *testing.T) {
	f := newFake()
	if _, _, err := readClipboard(f, time.Second, 10); !errors.Is(err, ErrClipboardEmpty) {
		t.Fatalf("got %v", err)
	}
	f.balanced(t)
	if _, _, err := readClipboard(newFake(), time.Second, -1); err == nil {
		t.Fatal("negative limit accepted")
	}
}

// A write canceled while another program holds the clipboard must give up without touching it:
// after a takeover the user's clipboard must not change behind their back.
func TestWriteClipboardCanceledWhileBusyKeepsContent(t *testing.T) {
	f := newFake()
	f.setText("previous")
	prev := f.content
	f.busyOpens = 1 << 30
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onSleep = func() {
		cancel()
		f.busyOpens = 0 // the clipboard frees up right after the cancel
	}
	err := writeClipboardContext(ctx, f, time.Second, "new")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	if f.content != prev || slices.Contains(f.calls, "empty") || slices.Contains(f.calls, "setData") {
		t.Fatalf("clipboard changed after the cancel: %v", f.calls)
	}
	if l := f.leaked(); len(l) != 0 {
		t.Fatalf("leaked %v: %v", l, f.calls)
	}
	if !slices.Contains(f.calls, "destroyOwner") {
		t.Fatalf("owner window not destroyed: %v", f.calls)
	}
	f.balanced(t)
}

func TestWriteClipboardCanceledBeforeStartTouchesNothing(t *testing.T) {
	f := newFake()
	f.setText("previous")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := writeClipboardContext(ctx, f, time.Second, "new"); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("touched the clipboard: %v", f.calls)
	}
}

// Once the clipboard is emptied the write finishes: stopping between EmptyClipboard and
// SetClipboardData would lose the old content and not set the new one.
func TestWriteClipboardCanceledAfterEmptyFinishes(t *testing.T) {
	f := newFake()
	f.setText("previous")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onEmpty = cancel
	if err := writeClipboardContext(ctx, f, time.Second, "new"); err != nil {
		t.Fatalf("got %v, want the started transfer to finish", err)
	}
	if got := f.blocks[f.content]; !slices.Equal(got, append(utf16.Encode([]rune("new")), 0)) {
		t.Fatalf("clipboard holds %x: %v", got, f.calls)
	}
	if l := f.leaked(); len(l) != 0 {
		t.Fatalf("leaked %v", l)
	}
	f.balanced(t)
}

// A cancel that lands just after the clipboard opened still stops before EmptyClipboard: the
// clipboard is closed again with its content intact.
func TestWriteClipboardCanceledAfterOpenKeepsContent(t *testing.T) {
	f := newFake()
	f.setText("previous")
	prev := f.content
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onOpened = cancel
	err := writeClipboardContext(ctx, f, time.Second, "new")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	if f.content != prev || slices.Contains(f.calls, "empty") || slices.Contains(f.calls, "setData") {
		t.Fatalf("clipboard changed after the cancel: %v", f.calls)
	}
	if !slices.Contains(f.calls, "close") || !slices.Contains(f.calls, "destroyOwner") {
		t.Fatalf("clipboard or owner left behind: %v", f.calls)
	}
	if l := f.leaked(); len(l) != 0 {
		t.Fatalf("leaked %v: %v", l, f.calls)
	}
	f.balanced(t)
}
