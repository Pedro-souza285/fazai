package uia

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// TestGUIDLiterals checks each literal against the registry form in UIAutomationClient.h.
func TestGUIDLiterals(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  windows.GUID
		want string
	}{
		{"CUIAutomation8", clsidCUIAutomation8, "{e22ad333-b25f-460c-83d0-0581107395c9}"},
		{"CUIAutomation", clsidCUIAutomation, "{ff48dba4-60ef-4201-aa87-54103eef594e}"},
		{"IUIAutomation", iidIUIAutomation, "{30cbe57d-d9d0-452a-ab13-7ac5ac4825ee}"},
		{"IUIAutomation2", iidIUIAutomation2, "{34723aff-0c9d-49d0-9896-7ab52df8cd8a}"},
		{"IUIAutomationInvokePattern", iidInvokePattern, "{fb377fbe-8ea6-46d5-9c73-6499642d3059}"},
		{"IUIAutomationValuePattern", iidValuePattern, "{a94cd8b1-0844-4cd6-9d2d-640537ab39e9}"},
		{"IUIAutomationTogglePattern", iidTogglePattern, "{94cf8058-9b8d-4ab9-8bfd-4cd0a33c8c70}"},
		{"IUIAutomationSelectionItemPattern", iidSelectionItemPattern, "{a8efa66a-0fda-421a-9194-38021f3578ea}"},
		{"IUIAutomationExpandCollapsePattern", iidExpandCollapsePattern, "{619be086-1f4e-4ee4-bafa-210128738730}"},
	} {
		want, err := windows.GUIDFromString(tc.want)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if tc.got != want {
			t.Errorf("%s = %s, want %s", tc.name, tc.got, tc.want)
		}
	}
}

func TestABISizes(t *testing.T) {
	// ABI (windef.h): RECT is four LONGs, 16 bytes on amd64 and 386 alike.
	if got := unsafe.Sizeof(rect{}); got != 16 {
		t.Errorf("sizeof(RECT) = %d, want 16", got)
	}
}

func TestClassify(t *testing.T) {
	if classify("x", 0) != nil || classify("x", 1) != nil {
		t.Error("success codes are errors")
	}
	for _, hr := range []winsys.HRESULT{uiaElementNotAvailable, rpcServerUnavailable, rpcCallFailed} {
		err := classify("x", hr)
		var got winsys.HRESULT
		if !errors.Is(err, errGone) || !errors.As(err, &got) || got != hr {
			t.Errorf("0x%08X: %v, want gone and the HRESULT", uint32(hr), err)
		}
	}
	if err := classify("x", 0x80004005); err == nil || errors.Is(err, errGone) {
		t.Errorf("E_FAIL: %v", err)
	}
}

// TestBackendClosedBeforeUse starts nothing and touches no window.
func TestBackendClosedBeforeUse(t *testing.T) {
	b := New(Config{})
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Ping(context.Background()); !errors.Is(err, errClosed) {
		t.Errorf("Ping after Close = %v", err)
	}
}

// A fake IUIAutomationElement whose vtable has GetCachedPropertyValue (slot 12) answer every
// property with VT_BOOL FALSE, as UI Automation does for an unsupported boolean property, and
// GetCachedPropertyValueEx (slot 13) answer IsValuePatternAvailable TRUE and, with
// ignoreDefaultValue set, every other property VT_EMPTY ("not supported").
var (
	elemOnce sync.Once
	elemVtbl [14]uintptr
	elemObj  struct{ vtbl *[14]uintptr }
	elemMu   sync.Mutex
	elemEx   []uintptr // ignoreDefaultValue of every slot 13 call
	elemOld  int       // slot 12 calls

	procMove = windows.NewLazySystemDLL("kernel32.dll").NewProc("RtlMoveMemory")
)

// writeVariant stores a VARIANT with type vt and a 16-bit boolVal into the caller's out
// parameter pv.
func writeVariant(pv uintptr, vt uint16, boolVal int16) {
	var buf [unsafe.Sizeof(winsys.Variant{})]byte
	// ABI (oaidl.h): vt is the first 16-bit word; boolVal sits at the union start, offset 8.
	buf[0], buf[1] = byte(vt), byte(vt>>8)
	buf[8], buf[9] = byte(uint16(boolVal)), byte(uint16(boolVal)>>8)
	// ABI: RtlMoveMemory(dst, src, n) writes the caller's VARIANT, which Call keeps alive, from
	// buf, Go memory alive for the call; pv never becomes a Go pointer.
	procMove.Call(pv, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	runtime.KeepAlive(&buf)
}

func fakeElement() winsys.Object {
	elemOnce.Do(func() {
		elemVtbl[12] = windows.NewCallback(func(this, prop, pv uintptr) uintptr {
			elemMu.Lock()
			elemOld++
			elemMu.Unlock()
			writeVariant(pv, winsys.VTBool, 0)
			return 0
		})
		elemVtbl[13] = windows.NewCallback(func(this, prop, ignore, pv uintptr) uintptr {
			elemMu.Lock()
			elemEx = append(elemEx, ignore)
			elemMu.Unlock()
			switch {
			case prop == propIsValue:
				writeVariant(pv, winsys.VTBool, -1) // VARIANT_TRUE
			case ignore != 0:
				writeVariant(pv, winsys.VTEmpty, 0)
			default:
				writeVariant(pv, winsys.VTBool, 0)
			}
			return 0
		})
		elemObj.vtbl = &elemVtbl
	})
	// ABI: the address of the static elemObj stands in for an interface pointer; Call reads its
	// first word as the vtable address. Slots left zero are refused by Call with E_POINTER.
	return winsys.Object(uintptr(unsafe.Pointer(&elemObj)))
}

// TestCachedPatternsIgnoreDefaults: pattern properties are read through
// GetCachedPropertyValueEx with ignoreDefaultValue TRUE, so a Value pattern whose IsReadOnly is
// unsupported stays read-only instead of becoming editable through a default FALSE.
func TestCachedPatternsIgnoreDefaults(t *testing.T) {
	e := fakeElement()
	n := info{ctype: ctEdit}
	if err := readPatterns(cached(e), &n); err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(&elemObj)
	runtime.KeepAlive(&elemVtbl)
	elemMu.Lock()
	ex, old := append([]uintptr(nil), elemEx...), elemOld
	elemMu.Unlock()
	if old != 0 {
		t.Errorf("GetCachedPropertyValue (defaults) was called %d times", old)
	}
	if len(ex) == 0 {
		t.Fatal("GetCachedPropertyValueEx was not called")
	}
	for _, f := range ex {
		if f != ignoreDefault {
			t.Errorf("ignoreDefaultValue = %d, want TRUE", f)
		}
	}
	if !n.valuePattern || !n.readOnly || n.editable() {
		t.Errorf("value pattern %v read-only %v editable %v, want true true false", n.valuePattern, n.readOnly, n.editable())
	}
}
