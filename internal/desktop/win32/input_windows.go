package win32

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

var (
	procSendInput       = user32.NewProc("SendInput")
	procGetCursorPos    = user32.NewProc("GetCursorPos")
	procSetCursorPos    = user32.NewProc("SetCursorPos")
	procMapVirtualKeyEx = user32.NewProc("MapVirtualKeyExW")
	procVkKeyScanEx     = user32.NewProc("VkKeyScanExW")
)

const (
	inputTypeMouse    = 0 // INPUT_MOUSE
	inputTypeKeyboard = 1 // INPUT_KEYBOARD

	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
	smSwapButton      = 23

	mapvkVKToVSC = 0 // MAPVK_VK_TO_VSC
)

// mouseInputABI is MOUSEINPUT: LONG dx, dy; DWORD mouseData, dwFlags, time; ULONG_PTR
// dwExtraInfo. 32 bytes on 64-bit (4 bytes of padding before the pointer), 24 on 32-bit.
type mouseInputABI struct {
	dx, dy                 int32
	mouseData, flags, time uint32
	extraInfo              uintptr
}

// keybdInputABI is KEYBDINPUT: WORD wVk, wScan; DWORD dwFlags, time; ULONG_PTR dwExtraInfo.
// 24 bytes on 64-bit, 16 on 32-bit.
type keybdInputABI struct {
	vk, scan    uint16
	flags, time uint32
	extraInfo   uintptr
}

// mouseINPUT and keyINPUT are INPUT { DWORD type; union { MOUSEINPUT; KEYBDINPUT; HARDWAREINPUT } }
// with the union as one member. The union is pointer aligned, so it starts at 8 on 64-bit and 4
// on 32-bit, and is as large as MOUSEINPUT: KEYBDINPUT is padded with 8 bytes on both.
// SendInput rejects any cbSize but sizeof(INPUT): 40 bytes on 64-bit, 28 on 32-bit.
type mouseINPUT struct {
	typ uint32
	mi  mouseInputABI
}

type keyINPUT struct {
	typ uint32
	ki  keybdInputABI
	_   [8]byte
}

const (
	inputPtrSize = unsafe.Sizeof(uintptr(0))
	inputSize    = 28 + 12*(inputPtrSize/8) // sizeof(INPUT)
)

// The build fails if the INPUT layouts drift from winuser.h.
var (
	_ [inputSize - unsafe.Sizeof(mouseINPUT{})]struct{}
	_ [unsafe.Sizeof(mouseINPUT{}) - inputSize]struct{}
	_ [inputSize - unsafe.Sizeof(keyINPUT{})]struct{}
	_ [unsafe.Sizeof(keyINPUT{}) - inputSize]struct{}
	_ [unsafe.Offsetof(mouseINPUT{}.mi) - inputPtrSize]struct{}
	_ [inputPtrSize - unsafe.Offsetof(mouseINPUT{}.mi)]struct{}
	_ [unsafe.Offsetof(keyINPUT{}.ki) - inputPtrSize]struct{}
	_ [inputPtrSize - unsafe.Offsetof(keyINPUT{}.ki)]struct{}
)

// NewInput returns the SendInput backend.
func NewInput() *Input { return newInput(nativeInput{}) }

type nativeInput struct{}

// toMouseINPUT and toKeyINPUT convert a batch to the INPUT records SendInput takes; a batch is
// one device only.
func toMouseINPUT(evs []inputEvent) ([]mouseINPUT, error) {
	out := make([]mouseINPUT, len(evs))
	for i, ev := range evs {
		if !ev.mouse {
			return nil, errors.New("win32: mixed mouse and keyboard batch")
		}
		out[i] = mouseINPUT{typ: inputTypeMouse, mi: mouseInputABI{dx: ev.dx, dy: ev.dy,
			mouseData: uint32(ev.mouseData), flags: ev.flags}}
	}
	return out, nil
}

func toKeyINPUT(evs []inputEvent) ([]keyINPUT, error) {
	out := make([]keyINPUT, len(evs))
	for i, ev := range evs {
		if ev.mouse {
			return nil, errors.New("win32: mixed mouse and keyboard batch")
		}
		out[i] = keyINPUT{typ: inputTypeKeyboard, ki: keybdInputABI{vk: ev.vk, scan: ev.scan, flags: ev.flags}}
	}
	return out, nil
}

func (nativeInput) send(evs []inputEvent) (int, error) {
	if len(evs) == 0 || len(evs) > maxBatch {
		return 0, fmt.Errorf("win32: batch of %d input events", len(evs))
	}
	var (
		r   uintptr
		err error
	)
	if evs[0].mouse {
		in, cerr := toMouseINPUT(evs)
		if cerr != nil {
			return 0, cerr
		}
		// ABI: SendInput(UINT cInputs, LPINPUT pInputs, int cbSize) reads cInputs INPUT records
		// of cbSize bytes during the call; in is Go heap memory kept alive across it.
		r, err = call(procSendInput, uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
		runtime.KeepAlive(in)
	} else {
		in, cerr := toKeyINPUT(evs)
		if cerr != nil {
			return 0, cerr
		}
		// ABI: as above, with keyboard INPUT records of the same size.
		r, err = call(procSendInput, uintptr(len(in)), uintptr(unsafe.Pointer(&in[0])), unsafe.Sizeof(in[0]))
		runtime.KeepAlive(in)
	}
	// SendInput returns a UINT count no larger than cInputs (at most maxBatch).
	n := int(uint32(r))
	if n > len(evs) {
		return 0, fmt.Errorf("win32: SendInput reported %d of %d events", n, len(evs))
	}
	return n, err
}

func (nativeInput) cursor() (int32, int32, error) {
	var p point
	// ABI: GetCursorPos(LPPOINT) writes one POINT (two LONGs) and returns a BOOL; p is Go memory
	// alive for the call.
	r, err := call(procGetCursorPos, uintptr(unsafe.Pointer(&p)))
	runtime.KeepAlive(&p)
	if r == 0 {
		return 0, 0, fmt.Errorf("win32: %w", failed("GetCursorPos", err))
	}
	return p.X, p.Y, nil
}

func (nativeInput) setCursor(x, y int32) error {
	// ABI: SetCursorPos(int X, int Y) returns a BOOL; the ints pass sign-extended.
	if r, err := call(procSetCursorPos, uintptr(x), uintptr(y)); r == 0 {
		return fmt.Errorf("win32: %w", failed("SetCursorPos", err))
	}
	return nil
}

func (nativeInput) monitorRects() ([]desktop.Rect, error) {
	ms, err := monitors()
	if err != nil {
		return nil, err
	}
	rs := make([]desktop.Rect, len(ms))
	for i, m := range ms {
		rs[i] = m.out.Logical
	}
	return rs, nil
}

func systemMetric(i uintptr) int32 {
	// ABI: GetSystemMetrics(int) returns an int; 0 is both failure and a real value.
	r, _ := call(procGetSystemMetrics, i)
	return int32(uint32(r))
}

func (nativeInput) virtualScreen() (x, y, w, h int32, err error) {
	x, y = systemMetric(smXVirtualScreen), systemMetric(smYVirtualScreen)
	w, h = systemMetric(smCXVirtualScreen), systemMetric(smCYVirtualScreen)
	if w <= 0 || h <= 0 {
		return 0, 0, 0, 0, errors.New("win32: the virtual screen has no size")
	}
	return x, y, w, h, nil
}

func (nativeInput) buttonsSwapped() bool { return systemMetric(smSwapButton) != 0 }

// foregroundLayout is the keyboard layout of the thread that will receive the keys.
func foregroundLayout() windows.Handle {
	tid, _ := windows.GetWindowThreadProcessId(windows.GetForegroundWindow(), nil)
	return windows.GetKeyboardLayout(tid)
}

func (nativeInput) scanCode(vk uint16) uint16 {
	// ABI: MapVirtualKeyExW(UINT code, UINT mapType, HKL) returns a UINT scan code, 0 if none.
	r, _ := call(procMapVirtualKeyEx, uintptr(vk), mapvkVKToVSC, uintptr(foregroundLayout()))
	return uint16(r & 0xFF)
}

func (nativeInput) layoutKey(c rune) (layoutKey, bool) {
	if c <= 0 || c > 0xFFFF {
		return layoutKey{}, false
	}
	// ABI: VkKeyScanExW(WCHAR, HKL) returns a SHORT: key in the low byte, shift state in the high
	// byte, -1 when the layout has no key for the character.
	r, _ := call(procVkKeyScanEx, uintptr(c), uintptr(foregroundLayout()))
	return decodeVkKeyScan(int16(uint16(r)))
}
