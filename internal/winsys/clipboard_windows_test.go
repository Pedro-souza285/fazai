package winsys

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

// These run the real global-memory and window calls without opening the clipboard.

func TestWin32GlobalTextRoundTrip(t *testing.T) {
	c := win32Clipboard{}
	units := append(utf16.Encode([]rune("héllo 😀")), 0)
	h, err := c.globalText(units)
	if err != nil {
		t.Fatal(err)
	}
	defer c.free(h)
	size, err := c.size(h)
	if err != nil || size < uintptr(len(units))*2 {
		t.Fatalf("size %d, %v; want at least %d", size, err, len(units)*2)
	}
	d := newBoundedText(100)
	if err := readGlobal(c, h, d); err != nil {
		t.Fatal(err)
	}
	if got, dropped := d.result(); got != "héllo 😀" || dropped != 0 {
		t.Fatalf("got %q dropped %d", got, dropped)
	}
}

func TestWin32GlobalTextLarge(t *testing.T) {
	// More than two chunks, read back through the bounded chunk loop.
	c := win32Clipboard{}
	text := strings.Repeat("ab😀", clipboardChunkUnits)
	units, err := encodeClipboardText(text)
	if err != nil {
		t.Fatal(err)
	}
	h, err := c.globalText(units)
	if err != nil {
		t.Fatal(err)
	}
	defer c.free(h)
	d := newBoundedText(len(text))
	if err := readGlobal(c, h, d); err != nil {
		t.Fatal(err)
	}
	if got, dropped := d.result(); got != text || dropped != 0 {
		t.Fatalf("got %d bytes dropped %d, want %d", len(got), dropped, len(text))
	}
	d = newBoundedText(10)
	if err := readGlobal(c, h, d); err != nil {
		t.Fatal(err)
	}
	if got, dropped := d.result(); got != "ab😀ab" || dropped != int64(len(text)-8) {
		t.Fatalf("bounded: got %q dropped %d", got, dropped)
	}
}

func TestWin32GlobalErrors(t *testing.T) {
	c := win32Clipboard{}
	if _, err := c.globalText(nil); err == nil {
		t.Fatal("empty units allocated")
	}
	if _, err := c.copyUnits(0, 4); err == nil {
		t.Fatal("copy from address 0 succeeded")
	}
	if got, err := c.copyUnits(0, 0); err != nil || got != nil {
		t.Fatalf("zero-length copy: %v %v", got, err)
	}
}

// TestWin32ClipboardOwner checks the owner window the write path opens the clipboard with: a
// real, nonzero message-only window, destroyed on its own thread.
func TestWin32ClipboardOwner(t *testing.T) {
	c := win32Clipboard{}
	unlock := c.lockThread()
	defer unlock()
	owner, destroy, err := c.newOwner()
	if err != nil {
		t.Fatal(err)
	}
	if owner == 0 {
		t.Fatal("owner window is NULL: SetClipboardData would fail after EmptyClipboard")
	}
	r, _ := callProc(procIsWindow, owner)
	if r == 0 {
		t.Fatal("owner is not a window")
	}
	destroy()
	if r, _ := callProc(procIsWindow, owner); r != 0 {
		t.Fatal("owner window survived destroy")
	}
}

var procIsWindow = user32.NewProc("IsWindow")

// TestSandboxClipboardRoundTrip uses the real clipboard, so only inside Windows Sandbox or a marked
// disposable VM, with the live-input opt-in.
func TestSandboxClipboardRoundTrip(t *testing.T) {
	if err := LiveInputAllowed(); err != nil {
		t.Skipf("real clipboard test skipped: %v", err)
	}
	for _, text := range []string{"fazai 😀 çã", "x"} {
		if err := WriteClipboardText(2*time.Second, text); err != nil {
			t.Fatalf("write %q: %v", text, err)
		}
		got, dropped, err := ReadClipboardText(2*time.Second, 1<<20)
		if err != nil || got != text || dropped != 0 {
			t.Fatalf("read back %q, %d, %v; want %q", got, dropped, err, text)
		}
	}
	got, dropped, err := ReadClipboardText(2*time.Second, 3)
	if err != nil || got != "x" || dropped != 0 {
		t.Fatalf("bounded read %q %d %v", got, dropped, err)
	}
	if err := WriteClipboardText(2*time.Second, "aé"); err != nil {
		t.Fatal(err)
	}
	if got, dropped, err := ReadClipboardText(2*time.Second, 2); err != nil || got != "a" || dropped != 2 {
		t.Fatalf("cut between runes: %q %d %v", got, dropped, err)
	}
	if err := WriteClipboardText(2*time.Second, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadClipboardText(2*time.Second, 10); !errors.Is(err, ErrClipboardEmpty) {
		t.Fatalf("after emptying: %v", err)
	}
	if err := WriteClipboardText(time.Second, "a\x00b"); err == nil {
		t.Fatal("NUL accepted")
	}
}
