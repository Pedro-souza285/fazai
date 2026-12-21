package winsys

import (
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestCOMABISizes(t *testing.T) {
	want := map[string]struct{ variant, word uintptr }{
		"amd64": {24, 8},
		"arm64": {24, 8},
		"386":   {16, 4},
		"arm":   {16, 4},
	}[runtime.GOARCH]
	if want.word == 0 {
		t.Skipf("no documented sizes for %s", runtime.GOARCH)
	}
	if got := unsafe.Sizeof(Variant{}); got != want.variant {
		t.Errorf("sizeof(VARIANT) = %d, want %d", got, want.variant)
	}
	if got := unsafe.Offsetof(Variant{}.val); got != 8 {
		t.Errorf("VARIANT union offset = %d, want 8", got)
	}
	if got := unsafe.Sizeof(Object(0)); got != want.word {
		t.Errorf("sizeof(Object) = %d, want %d", got, want.word)
	}
	if got := unsafe.Sizeof(BSTR(0)); got != want.word {
		t.Errorf("sizeof(BSTR) = %d, want %d", got, want.word)
	}
	if got := unsafe.Sizeof(windows.GUID{}); got != 16 {
		t.Errorf("sizeof(GUID) = %d, want 16", got)
	}
}

func TestHRESULT(t *testing.T) {
	if HRESULT(0).Failed() || HRESULT(sFalse).Failed() {
		t.Error("success codes reported as failures")
	}
	if HRESULT(0).Err() != nil || HRESULT(sFalse).Err() != nil {
		t.Error("success codes returned an error")
	}
	hr := HRESULT(eInvalidArg)
	if !hr.Failed() {
		t.Fatal("E_INVALIDARG not a failure")
	}
	err := Check("do it", hr)
	var got HRESULT
	if !errors.As(err, &got) || got != hr {
		t.Fatalf("Check lost the HRESULT: %v", err)
	}
	if !strings.Contains(err.Error(), "do it: HRESULT 0x80070057") {
		t.Errorf("message %q", err)
	}
	if Check("ok", 0) != nil {
		t.Error("Check of S_OK returned an error")
	}
}

func TestCallRefusesBadObjects(t *testing.T) {
	if hr := Call(0, 0); uint32(hr) != ePointer {
		t.Errorf("zero object: got %#x, want E_POINTER", uint32(hr))
	}
	if hr := Call(fakeObject(), -1); uint32(hr) != eInvalidArg {
		t.Errorf("negative slot: got %#x, want E_INVALIDARG", uint32(hr))
	}
	if _, err := QueryInterface(0, &iidFake); err == nil {
		t.Error("query interface on a zero object succeeded")
	}
	if _, err := QueryInterface(fakeObject(), nil); err == nil {
		t.Error("query interface without an IID succeeded")
	}
	Release(0) // ignored
	AddRef(0)
	keepFake()
}

// A COM object implemented in Go: a static object whose first word is a static vtable of
// callbacks. Package-level variables live in the binary's data segment: they never move and are
// never collected, so their addresses, stored as uintptr below, stay valid for the whole test
// binary. runtime.KeepAlive after each use documents that anyway.
type fakeCOM struct {
	// ABI: an IUnknown-derived object's first word is its vtable address.
	vtbl *[4]uintptr
}

var (
	fakeOnce  sync.Once
	fakeVtbl  [4]uintptr
	fakeObj   fakeCOM
	iidFake   = windows.GUID{Data1: 0x12345678, Data2: 0x9abc, Data3: 0xdef0, Data4: [8]byte{1, 2, 3, 4, 5, 6, 7, 8}}
	iidOther  = windows.GUID{Data1: 1}
	fakeMu    sync.Mutex
	fakeRefs  int
	fakeArgs  [2]uintptr
	fakeIIDAt uintptr // address of iidFake, a static: the IID QueryInterface accepts
)

func fakeObject() Object {
	fakeOnce.Do(func() {
		fakeVtbl = [4]uintptr{
			windows.NewCallback(func(this, riid, ppv uintptr) uintptr {
				fakeMu.Lock()
				defer fakeMu.Unlock()
				out := uintptr(0)
				hr := uintptr(0x80004002) // E_NOINTERFACE
				if riid == fakeIIDAt {
					out, hr = this, 0
					fakeRefs++
				}
				// ABI: QueryInterface stores void* into *ppv. ppv is the caller's out variable, kept
				// alive by Call's uintptrescapes; RtlMoveMemory writes it without turning ppv into a
				// Go pointer. out is Go memory alive for the call.
				callProc(procRtlMoveMemory, ppv, uintptr(unsafe.Pointer(&out)), ptrSize)
				return hr
			}),
			windows.NewCallback(func(this uintptr) uintptr {
				fakeMu.Lock()
				defer fakeMu.Unlock()
				fakeRefs++
				return uintptr(fakeRefs)
			}),
			windows.NewCallback(func(this uintptr) uintptr {
				fakeMu.Lock()
				defer fakeMu.Unlock()
				fakeRefs--
				return uintptr(fakeRefs)
			}),
			windows.NewCallback(func(this, a, b uintptr) uintptr {
				fakeMu.Lock()
				defer fakeMu.Unlock()
				fakeArgs = [2]uintptr{a, b}
				if a == 0xdead {
					return 0x80004005 // E_FAIL
				}
				return 1 // S_FALSE
			}),
		}
		fakeObj.vtbl = &fakeVtbl
	})
	// ABI: the address of the static fakeObj stands in for a COM interface pointer; Call reads
	// its first word as the vtable address.
	return Object(uintptr(unsafe.Pointer(&fakeObj)))
}

// keepFake keeps the fake object, its vtable and the accepted IID alive past a test's last
// uintptr use of them.
func keepFake() {
	runtime.KeepAlive(&fakeObj)
	runtime.KeepAlive(&fakeVtbl)
	runtime.KeepAlive(&iidFake)
}

func TestCallDispatchesThroughVtable(t *testing.T) {
	o := fakeObject()
	if hr := Call(o, 3, 7, 9); uint32(hr) != sFalse {
		t.Fatalf("slot 3 returned %#x, want S_FALSE", uint32(hr))
	}
	fakeMu.Lock()
	args := fakeArgs
	fakeMu.Unlock()
	if args != [2]uintptr{7, 9} {
		t.Fatalf("slot 3 got args %v", args)
	}
	if hr := Call(o, 3, 0xdead, 0); !hr.Failed() || uint32(hr) != 0x80004005 {
		t.Fatalf("failure not reported: %#x", uint32(hr))
	}
	fakeMu.Lock()
	before := fakeRefs
	fakeMu.Unlock()
	AddRef(o)
	Release(o)
	fakeMu.Lock()
	after := fakeRefs
	fakeMu.Unlock()
	if after != before {
		t.Fatalf("AddRef/Release unbalanced: %d -> %d", before, after)
	}
	keepFake()
}

func TestQueryInterface(t *testing.T) {
	o := fakeObject()
	fakeMu.Lock()
	// ABI: REFIID is passed as the GUID's address; the fake compares addresses, and iidFake is a
	// static, so the stored uintptr stays valid.
	fakeIIDAt = uintptr(unsafe.Pointer(&iidFake))
	before := fakeRefs
	fakeMu.Unlock()
	got, err := QueryInterface(o, &iidFake)
	if err != nil || got != o {
		t.Fatalf("got %#x, %v", uintptr(got), err)
	}
	Release(got)
	other, err := QueryInterface(o, &iidOther)
	var hr HRESULT
	if other != 0 || !errors.As(err, &hr) || uint32(hr) != 0x80004002 {
		t.Fatalf("unsupported interface: got %#x, %v, want E_NOINTERFACE", uintptr(other), err)
	}
	fakeMu.Lock()
	defer fakeMu.Unlock()
	if fakeRefs != before {
		t.Fatalf("references leaked: %d -> %d", before, fakeRefs)
	}
	keepFake()
}

func TestInitCOM(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	uninit, err := InitCOM()
	if err != nil {
		t.Fatal(err)
	}
	// A second initialization on the same thread is S_FALSE and needs its own uninitialize.
	uninit2, err := InitCOM()
	if err != nil {
		t.Fatal(err)
	}
	uninit2()
	uninit2() // once only: a second call must not unbalance the first initialization
	// The apartment is still initialized: creating an unknown class fails as unregistered, not as
	// CO_E_NOTINITIALIZED.
	bogus := windows.GUID{Data1: 0xfa2a1, Data4: [8]byte{0xfa, 0x2a, 0x1}}
	_, err = CreateInstance(&bogus, &iidFake)
	var hr HRESULT
	if !errors.As(err, &hr) || uint32(hr) == 0x800401F0 {
		t.Fatalf("CreateInstance after a double uninitialize: %v", err)
	}
	uninit()
}

func TestCreateInstanceErrors(t *testing.T) {
	if _, err := CreateInstance(nil, &iidFake); err == nil {
		t.Fatal("nil CLSID accepted")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	uninit, err := InitCOM()
	if err != nil {
		t.Fatal(err)
	}
	defer uninit()
	bogus := windows.GUID{Data1: 0xfa2a1, Data4: [8]byte{0xfa, 0x2a, 0x2}}
	o, err := CreateInstance(&bogus, &iidFake)
	if err == nil || o != 0 {
		t.Fatalf("unknown class created %#x, %v", uintptr(o), err)
	}
}

func TestBSTRRoundTrip(t *testing.T) {
	for _, s := range []string{"", "a", "héllo", "😀 x 😀", strings.Repeat("ç", 5000)} {
		b, err := NewBSTR(s)
		if err != nil {
			t.Fatalf("%.20q: %v", s, err)
		}
		if n, err := b.Len(); s == "" && (err != nil || n != 0) {
			t.Fatalf("empty string has %d units, %v", n, err)
		}
		got, cut, err := TakeBSTR(b, 1<<20)
		if err != nil || got != s || cut {
			t.Fatalf("round trip of %.20q: got %.20q cut %v, %v", s, got, cut, err)
		}
	}
}

func TestBSTRBounded(t *testing.T) {
	b, err := NewBSTR("ab😀c")
	if err != nil {
		t.Fatal(err)
	}
	defer FreeBSTR(b)
	if n, err := b.Len(); err != nil || n != 5 {
		t.Fatalf("Len %d, %v; want 5", n, err)
	}
	for max, want := range map[int]string{-1: "", 0: "", 2: "ab", 3: "ab", 4: "ab😀"} {
		got, cut, err := b.Text(max)
		if err != nil || got != want || !cut {
			t.Errorf("max %d: got %q cut %v, %v; want %q cut", max, got, cut, err, want)
		}
	}
	for _, max := range []int{5, MaxTextUnits, int(^uint(0) >> 1)} {
		if got, cut, err := b.Text(max); err != nil || got != "ab😀c" || cut {
			t.Errorf("max %d: got %q cut %v, %v", max, got, cut, err)
		}
	}
	if got, cut, err := BSTR(0).Text(10); err != nil || got != "" || cut {
		t.Errorf("zero BSTR: got %q cut %v, %v", got, cut, err)
	}
	FreeBSTR(0) // ignored
}

func TestNewBSTRRefuses(t *testing.T) {
	for _, s := range []string{"a\x00b", "\xff"} {
		if b, err := NewBSTR(s); err == nil || b != 0 {
			t.Errorf("%q: got %#x, %v", s, uintptr(b), err)
		}
	}
}

func TestVariant(t *testing.T) {
	var v Variant
	if _, ok := v.Bool(); ok {
		t.Error("VT_EMPTY read as bool")
	}
	v.VT, v.val[0] = VTBool, 0xFFFF // VARIANT_TRUE
	if b, ok := v.Bool(); !ok || !b {
		t.Errorf("VARIANT_TRUE: %v %v", b, ok)
	}
	if _, ok := v.Int(); ok {
		t.Error("VT_BOOL read as int")
	}
	v.VT, v.val[0] = VTI4, uintptr(0xFFFFFFFE) // -2 in the low 32 bits
	if i, ok := v.Int(); !ok || i != -2 {
		t.Errorf("VT_I4: %d %v", i, ok)
	}
	if err := v.Clear(); err != nil {
		t.Fatal(err)
	}
	if v.VT != VTEmpty {
		t.Fatalf("Clear left VT %d", v.VT)
	}

	// VariantClear frees the BSTR a VT_BSTR variant owns.
	b, err := NewBSTR("value 😀")
	if err != nil {
		t.Fatal(err)
	}
	v.VT, v.val[0] = VTBSTR, uintptr(b)
	if s, cut, ok, err := v.Text(100); err != nil || !ok || cut || s != "value 😀" {
		t.Fatalf("VT_BSTR: %q %v %v %v", s, cut, ok, err)
	}
	if s, cut, ok, err := v.Text(5); err != nil || !ok || !cut || s != "value" {
		t.Fatalf("VT_BSTR bounded: %q %v %v %v", s, cut, ok, err)
	}
	if got, ok := v.BSTR(); !ok || got != b {
		t.Fatalf("BSTR() = %#x %v", uintptr(got), ok)
	}
	if err := v.Clear(); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := v.Text(10); ok || err != nil {
		t.Fatal("cleared variant still reads as a string")
	}
}

func TestReadUnitsBounds(t *testing.T) {
	src := []uint16{'a', 'b'}
	// ABI: src is Go memory standing in for foreign memory. It is pinned so the uintptr stays
	// valid across calls (a stack-backed slice could move), and kept alive by KeepAlive below.
	var pin runtime.Pinner
	pin.Pin(&src[0])
	defer pin.Unpin()
	addr := uintptr(unsafe.Pointer(&src[0]))
	if got, err := readUnits(addr, 2); err != nil || len(got) != 2 || got[0] != 'a' || got[1] != 'b' {
		t.Fatalf("got %v, %v", got, err)
	}
	if got, err := readUnits(addr, 0); err != nil || got != nil {
		t.Fatalf("zero length: %v, %v", got, err)
	}
	for _, n := range []int{-1, maxReadUnits + 1, int(^uint(0) >> 1)} {
		if _, err := readUnits(addr, n); err == nil {
			t.Errorf("length %d accepted", n)
		}
	}
	if _, err := readUnits(0, 1); err == nil {
		t.Error("nil address accepted")
	}
	runtime.KeepAlive(src)
}
