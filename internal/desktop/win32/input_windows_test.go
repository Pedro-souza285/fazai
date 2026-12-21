package win32

import (
	"testing"
	"unsafe"
)

// These tests read layouts and convert records only: nothing here calls SendInput or any other
// Windows function that acts on the desktop.

func TestInputABISizes(t *testing.T) {
	// winuser.h on 64-bit: MOUSEINPUT 32, KEYBDINPUT 24, INPUT 40 with the union at 8.
	// On 32-bit: 24, 16, 28 and 4.
	mouse, keybd, input, union := uintptr(32), uintptr(24), uintptr(40), uintptr(8)
	if unsafe.Sizeof(uintptr(0)) == 4 {
		mouse, keybd, input, union = 24, 16, 28, 4
	}
	for _, c := range []struct {
		name      string
		got, want uintptr
	}{
		{"MOUSEINPUT", unsafe.Sizeof(mouseInputABI{}), mouse},
		{"KEYBDINPUT", unsafe.Sizeof(keybdInputABI{}), keybd},
		{"mouse INPUT", unsafe.Sizeof(mouseINPUT{}), input},
		{"keyboard INPUT", unsafe.Sizeof(keyINPUT{}), input},
	} {
		if c.got != c.want {
			t.Errorf("%s is %d bytes, want %d", c.name, c.got, c.want)
		}
	}
	if o := unsafe.Offsetof(mouseINPUT{}.mi); o != union {
		t.Errorf("MOUSEINPUT at offset %d, want %d", o, union)
	}
	if o := unsafe.Offsetof(keyINPUT{}.ki); o != union {
		t.Errorf("KEYBDINPUT at offset %d, want %d", o, union)
	}
	// KEYBDINPUT: wVk 0, wScan 2, dwFlags 4, time 8, dwExtraInfo pointer aligned.
	var k keybdInputABI
	if unsafe.Offsetof(k.scan) != 2 || unsafe.Offsetof(k.flags) != 4 || unsafe.Offsetof(k.time) != 8 {
		t.Errorf("KEYBDINPUT offsets scan %d flags %d time %d", unsafe.Offsetof(k.scan), unsafe.Offsetof(k.flags), unsafe.Offsetof(k.time))
	}
	// MOUSEINPUT: dx 0, dy 4, mouseData 8, dwFlags 12, time 16.
	var m mouseInputABI
	if unsafe.Offsetof(m.mouseData) != 8 || unsafe.Offsetof(m.flags) != 12 || unsafe.Offsetof(m.time) != 16 {
		t.Errorf("MOUSEINPUT offsets mouseData %d flags %d time %d", unsafe.Offsetof(m.mouseData), unsafe.Offsetof(m.flags), unsafe.Offsetof(m.time))
	}
}

func TestINPUTConversion(t *testing.T) {
	ms, err := toMouseINPUT([]inputEvent{{mouse: true, dx: 7, dy: 9, mouseData: -240, flags: mouseeventfWheel}})
	if err != nil {
		t.Fatal(err)
	}
	if m := ms[0]; m.typ != inputTypeMouse || m.mi.dx != 7 || m.mi.dy != 9 || m.mi.mouseData != 0xFFFFFF10 || m.mi.flags != mouseeventfWheel {
		t.Errorf("mouse record %+v", m)
	}
	ks, err := toKeyINPUT([]inputEvent{{vk: vkReturn, scan: 0x1C, flags: keyeventfKeyUp}})
	if err != nil {
		t.Fatal(err)
	}
	if k := ks[0]; k.typ != inputTypeKeyboard || k.ki.vk != vkReturn || k.ki.scan != 0x1C || k.ki.flags != keyeventfKeyUp {
		t.Errorf("key record %+v", k)
	}
	if _, err := toMouseINPUT([]inputEvent{{mouse: true}, {}}); err == nil {
		t.Error("mixed batch accepted as mouse")
	}
	if _, err := toKeyINPUT([]inputEvent{{}, {mouse: true}}); err == nil {
		t.Error("mixed batch accepted as keyboard")
	}
}

func TestGetWindowLongName(t *testing.T) {
	want := "GetWindowLongPtrW"
	if unsafe.Sizeof(uintptr(0)) == 4 {
		want = "GetWindowLongW" // 32-bit user32 has no GetWindowLongPtrW export
	}
	if got := getWindowLongName(); got != want {
		t.Errorf("getWindowLongName() = %q, want %q", got, want)
	}
}

func TestSignedArgSignExtends(t *testing.T) {
	if got := signedArg(-20); got != ^uintptr(19) {
		t.Errorf("signedArg(-20) = %#x", got)
	}
}
