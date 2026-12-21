package wintest

import (
	"errors"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

func TestABISizes(t *testing.T) {
	want := map[string]struct{ wndClass, msg, pt uintptr }{
		"amd64": {80, 48, 36},
		"arm64": {80, 48, 36},
		"386":   {48, 28, 20},
		"arm":   {48, 28, 20},
	}[runtime.GOARCH]
	if want.msg == 0 {
		t.Skipf("no documented sizes for %s", runtime.GOARCH)
	}
	if got := unsafe.Sizeof(wndClassEx{}); got != want.wndClass {
		t.Errorf("sizeof(WNDCLASSEXW) = %d, want %d", got, want.wndClass)
	}
	if got := unsafe.Sizeof(msg{}); got != want.msg {
		t.Errorf("sizeof(MSG) = %d, want %d", got, want.msg)
	}
	if got := unsafe.Offsetof(msg{}.pt); got != want.pt {
		t.Errorf("offsetof(MSG.pt) = %d, want %d", got, want.pt)
	}
	if got := unsafe.Sizeof(rect{}); got != 16 {
		t.Errorf("sizeof(RECT) = %d, want 16", got)
	}
}

func TestDecode(t *testing.T) {
	// x = -5, y = 300 packed as GET_X_LPARAM / GET_Y_LPARAM expect.
	lp := uintptr(uint16(0xFFFB)) | uintptr(300)<<16
	e, ok := decode(WMLButtonDown, 1, lp)
	if !ok || e.X != -5 || e.Y != 300 || e.WParam != 1 || e.Msg != WMLButtonDown {
		t.Fatalf("got %+v %v", e, ok)
	}
	e, ok = decode(WMMouseMove, 0, uintptr(uint16(0x8000))<<16|0x7FFF)
	if !ok || e.X != 32767 || e.Y != -32768 {
		t.Fatalf("extremes: %+v", e)
	}
	if e, ok := decode(WMChar, 'é', 0x1234); !ok || e.WParam != 'é' || e.X != 0 {
		t.Fatalf("char: %+v %v", e, ok)
	}
	if _, ok := decode(0x000F /* WM_PAINT */, 0, 0); ok {
		t.Fatal("WM_PAINT recorded")
	}
}

func TestRecordNeverBlocks(t *testing.T) {
	w := &Window{Events: make(chan Event, 1)}
	w.record(Event{Msg: 1})
	done := make(chan struct{})
	go func() { w.record(Event{Msg: 2}); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("record blocked on a full queue")
	}
	if e, err := w.Wait(time.Second, func(e Event) bool { return e.Msg == 1 }); err != nil || e.Msg != 1 {
		t.Fatalf("Wait: %+v %v", e, err)
	}
	if _, err := w.Wait(10*time.Millisecond, func(Event) bool { return true }); err == nil {
		t.Fatal("Wait on an empty queue succeeded")
	}
}

// TestOpenRefusesWithoutOptIn: with the opt-in off no window ever opens, on any machine. The
// opt-in is never turned on here; the environment half of the gate is covered by winsys' pure
// gate tests.
func TestOpenRefusesWithoutOptIn(t *testing.T) {
	for _, v := range []string{"", "0", "true"} {
		t.Setenv(winsys.LiveInputEnv, v)
		w, err := Open("fazai wintest", 0, 0, 100, 100)
		if w != nil || !errors.Is(err, winsys.ErrLiveInputNotEnabled) {
			if w != nil {
				w.Close()
			}
			t.Fatalf("opt-in %q: got %v, %v; want ErrLiveInputNotEnabled", v, w, err)
		}
	}
}

func TestSandboxWindow(t *testing.T) {
	RequireLiveInput(t)
	w, err := Open("fazai wintest", 100, 100, 400, 300,
		Child{Class: "BUTTON", Text: "Go 😀", ID: 1, Style: BSPushButton, X: 10, Y: 10, W: 120, H: 30},
		Child{Class: "BUTTON", Text: "Check", ID: 2, Style: BSAutoCheckBox, X: 10, Y: 50, W: 120, H: 30},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if w.Hwnd == 0 || w.Children[1] == 0 || w.Children[2] == 0 {
		t.Fatalf("missing handles: %+v", w)
	}
	if got := Text(w.Children[1]); got != "Go 😀" {
		t.Errorf("Text = %q", got)
	}
	if Checked(w.Children[2]) {
		t.Error("new check box is checked")
	}
	x, y, width, height, err := Rect(w.Hwnd)
	if err != nil || width <= 0 || height <= 0 {
		t.Errorf("Rect = %d %d %d %d %v", x, y, width, height, err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, _, _, _, err := Rect(w.Hwnd); err == nil {
		t.Error("Rect of a destroyed window succeeded")
	}
}

func TestOpenRejectsBadText(t *testing.T) {
	RequireLiveInput(t)
	if _, err := Open("a\x00b", 0, 0, 10, 10); err == nil {
		t.Fatal("NUL in the title accepted")
	}
	if _, err := Open("ok", 0, 0, 10, 10, Child{Class: "NOSUCHCLASS-fazai", ID: 3}); err == nil {
		t.Fatal("unknown child class accepted")
	}
}
