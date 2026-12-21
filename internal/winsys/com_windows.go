package winsys

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// COM without cgo: an interface pointer points at an object whose first word is the address of
// its vtable, a table of function pointers in interface declaration order (IUnknown's three
// first). Callers take slot numbers from the interface's IDL, never by guessing.
//
// Go never holds a pointer into COM memory and never turns a uintptr back into a pointer: COM
// objects and strings are opaque addresses (Object, BSTR), and their contents are copied into
// Go memory with RtlMoveMemory, bounded by a length COM reports.

var (
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	ole32    = windows.NewLazySystemDLL("ole32.dll")
	oleaut32 = windows.NewLazySystemDLL("oleaut32.dll")

	procRtlMoveMemory     = kernel32.NewProc("RtlMoveMemory")
	procCoInitializeEx    = ole32.NewProc("CoInitializeEx")
	procCoUninitialize    = ole32.NewProc("CoUninitialize")
	procCoCreateInstance  = ole32.NewProc("CoCreateInstance")
	procSysAllocStringLen = oleaut32.NewProc("SysAllocStringLen")
	procSysFreeString     = oleaut32.NewProc("SysFreeString")
	procSysStringLen      = oleaut32.NewProc("SysStringLen")
	procVariantClear      = oleaut32.NewProc("VariantClear")
)

const (
	coinitMultithreaded = 0x0
	clsctxInprocServer  = 0x1

	sFalse = 1
	// rpcEChangedMode: the thread already runs another apartment. It is usable, but this caller
	// did not initialize it and must not uninitialize it.
	rpcEChangedMode = 0x80010106
	eInvalidArg     = 0x80070057
	ePointer        = 0x80004003
	// eProcNotFound is HRESULT_FROM_WIN32(ERROR_PROC_NOT_FOUND).
	eProcNotFound = 0x8007007F
)

const ptrSize = unsafe.Sizeof(uintptr(0))

// callProc calls a system DLL function, returning an error instead of panicking when the DLL or
// the function is missing (LazyProc.Call panics). It is uintptrescapes like LazyProc.Call: a Go
// pointer converted to uintptr in the call expression stays alive until the call returns.
//
//go:uintptrescapes
func callProc(p *windows.LazyProc, args ...uintptr) (uintptr, error) {
	if err := p.Find(); err != nil {
		return 0, err
	}
	r, _, _ := syscall.SyscallN(p.Addr(), args...)
	return r, nil
}

// readWord copies the pointer-sized word at the COM address addr.
func readWord(addr uintptr) (uintptr, error) {
	if addr == 0 {
		return 0, errors.New("read COM memory: nil address")
	}
	var w uintptr
	// ABI: RtlMoveMemory(void* dst, const void* src, SIZE_T n); dst is Go memory kept alive by
	// uintptrescapes for the call, src is COM memory valid while the caller holds its reference.
	_, err := callProc(procRtlMoveMemory, uintptr(unsafe.Pointer(&w)), addr, ptrSize)
	return w, err
}

// maxReadUnits caps one copy out of foreign memory (32 MiB): it bounds the Go allocation and
// keeps n*2 far below a 32-bit SIZE_T's range on 386.
const maxReadUnits = 1 << 24

// readUnits copies n UTF-16 units from the COM or global-memory address addr.
func readUnits(addr uintptr, n int) ([]uint16, error) {
	switch {
	case n < 0:
		return nil, fmt.Errorf("read COM memory: negative length %d", n)
	case n == 0:
		return nil, nil
	case n > maxReadUnits:
		return nil, fmt.Errorf("read COM memory: %d units is over the %d limit", n, maxReadUnits)
	case addr == 0:
		return nil, errors.New("read COM memory: nil address")
	}
	buf := make([]uint16, n)
	// ABI: as readWord; the length is n*2 bytes, which the caller bounded by what the owner of
	// addr reported (SysStringLen, GlobalSize).
	if _, err := callProc(procRtlMoveMemory, uintptr(unsafe.Pointer(&buf[0])), addr, uintptr(n)*2); err != nil {
		return nil, fmt.Errorf("read COM memory: %w", err)
	}
	return buf, nil
}

// HRESULT is a COM status code; values with the top bit set are failures.
type HRESULT uint32

// Failed reports whether hr is a failure code.
func (hr HRESULT) Failed() bool { return int32(hr) < 0 }

// Err returns hr as an error, or nil for a success code (S_OK, S_FALSE, …).
func (hr HRESULT) Err() error {
	if hr.Failed() {
		return hr
	}
	return nil
}

func (hr HRESULT) Error() string {
	return fmt.Sprintf("HRESULT 0x%08X: %s", uint32(hr), syscall.Errno(hr).Error())
}

// Check turns a failure HRESULT into an error wrapped with what, and a success into nil.
func Check(what string, hr HRESULT) error {
	if hr.Failed() {
		return fmt.Errorf("%s: %w", what, hr)
	}
	return nil
}

// Object is a COM interface pointer: an address in COM's memory, never Go's. One is received
// from COM (an out parameter, CreateInstance, QueryInterface) together with one reference, which
// its holder gives back with Release. Zero is no object.
type Object uintptr

// Call invokes vtable slot i of o with args after the object pointer and returns the HRESULT. A
// zero object or vtable returns E_POINTER and a negative slot E_INVALIDARG, without calling.
// Like LazyProc.Call it is uintptrescapes: a Go pointer converted to uintptr in the call
// expression (an out parameter) stays alive until Call returns.
//
//go:uintptrescapes
func Call(o Object, i int, args ...uintptr) HRESULT {
	if i < 0 {
		return eInvalidArg
	}
	fn, hr := o.slot(i)
	if hr.Failed() {
		return hr
	}
	all := make([]uintptr, 0, len(args)+1)
	all = append(all, uintptr(o))
	all = append(all, args...)
	r, _, _ := syscall.SyscallN(fn, all...)
	// ABI: HRESULT is a 32-bit LONG returned in the low half of the result register.
	return HRESULT(uint32(r))
}

// slot returns the function address in vtable entry i of o.
func (o Object) slot(i int) (uintptr, HRESULT) {
	if o == 0 {
		return 0, ePointer
	}
	if procRtlMoveMemory.Find() != nil {
		return 0, eProcNotFound
	}
	// ABI: the object's first word is its vtable address; entry i is the i-th pointer-sized word
	// of the vtable, which lives at least as long as the reference the caller holds.
	vtbl, err := readWord(uintptr(o))
	if err != nil || vtbl == 0 {
		return 0, ePointer
	}
	fn, err := readWord(vtbl + uintptr(i)*ptrSize)
	if err != nil || fn == 0 {
		return 0, ePointer
	}
	return fn, 0
}

// AddRef takes one more reference to o; zero is ignored.
func AddRef(o Object) {
	if o != 0 {
		Call(o, 1) // IUnknown::AddRef returns the new count, not an HRESULT
	}
}

// Release drops one reference to o; zero is ignored. The caller must not use o afterwards.
func Release(o Object) {
	if o != 0 {
		Call(o, 2) // IUnknown::Release returns the new count, not an HRESULT
	}
}

// QueryInterface asks o for the interface iid and returns a new reference to it.
func QueryInterface(o Object, iid *windows.GUID) (Object, error) {
	if iid == nil {
		return 0, errors.New("query interface: no interface ID")
	}
	var out Object
	// ABI: IUnknown::QueryInterface(REFIID, void**) is slot 0; on success out holds an AddRef'ed
	// pointer. On failure it must be NULL; it is never released, since a misbehaving object could
	// leave garbage there.
	if hr := Call(o, 0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out))); hr.Failed() {
		return 0, fmt.Errorf("query interface %s: %w", iid, hr)
	}
	if out == 0 {
		return 0, fmt.Errorf("query interface %s: no object", iid)
	}
	return out, nil
}

// InitCOM initializes COM in the multithreaded apartment on the current OS thread. The caller
// must hold runtime.LockOSThread until it has called the returned function, on the same thread,
// after releasing every object it created. The function runs at most once and does nothing when
// the thread was already in another apartment (RPC_E_CHANGED_MODE).
func InitCOM() (func(), error) {
	// ABI: CoInitializeEx(LPVOID reserved, DWORD coinit) returns an HRESULT.
	r, err := callProc(procCoInitializeEx, 0, coinitMultithreaded)
	if err != nil {
		return nil, fmt.Errorf("initialize COM: %w", err)
	}
	switch hr := HRESULT(uint32(r)); {
	case hr == 0 || hr == sFalse:
		var once sync.Once
		return func() { once.Do(func() { callProc(procCoUninitialize) }) }, nil
	case hr == rpcEChangedMode:
		return func() {}, nil
	case hr.Failed():
		return nil, Check("initialize COM", hr)
	default:
		// An undocumented success code still initialized the thread: balance it, then refuse.
		callProc(procCoUninitialize)
		return nil, fmt.Errorf("initialize COM: unexpected status 0x%08X", uint32(hr))
	}
}

// CreateInstance creates an in-process COM object and returns its iid interface.
func CreateInstance(clsid, iid *windows.GUID) (Object, error) {
	if clsid == nil || iid == nil {
		return 0, errors.New("create COM object: no class or interface ID")
	}
	var out Object
	// ABI: CoCreateInstance(REFCLSID, LPUNKNOWN outer, DWORD ctx, REFIID, LPVOID* out); out is
	// Go memory kept alive for the call and receives an AddRef'ed pointer.
	r, err := callProc(procCoCreateInstance, uintptr(unsafe.Pointer(clsid)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	if err != nil {
		return 0, fmt.Errorf("create COM object %s: %w", clsid, err)
	}
	if err := Check("create COM object "+clsid.String(), HRESULT(uint32(r))); err != nil {
		return 0, err // out is NULL on failure and is never released, as in QueryInterface
	}
	if out == 0 {
		return 0, fmt.Errorf("create COM object %s: no object", clsid)
	}
	return out, nil
}

// BSTR is a COM string: the address of length-prefixed UTF-16 owned by the COM allocator. A
// BSTR from NewBSTR, or one an out parameter hands over, must be freed once with FreeBSTR or
// TakeBSTR. Zero is the empty string. Pass it by value as uintptr(b).
type BSTR uintptr

// NewBSTR allocates a BSTR holding s. A NUL or invalid UTF-8 is refused: either would reach the
// other side altered.
func NewBSTR(s string) (BSTR, error) {
	units, err := encodeBSTR(s)
	if err != nil {
		return 0, err
	}
	var src *uint16
	if len(units) > 0 {
		src = &units[0]
	}
	// ABI: SysAllocStringLen(const OLECHAR* src, UINT n) copies n units (src may be NULL for
	// n == 0) into a new BSTR; units stay alive for the call.
	r, err := callProc(procSysAllocStringLen, uintptr(unsafe.Pointer(src)), uintptr(len(units)))
	if err != nil {
		return 0, fmt.Errorf("allocate string: %w", err)
	}
	if r == 0 {
		return 0, errors.New("allocate string: out of memory")
	}
	return BSTR(r), nil
}

// Len returns the length of b in UTF-16 units; zero is the empty string.
func (b BSTR) Len() (int, error) {
	if b == 0 {
		return 0, nil
	}
	n, err := callProc(procSysStringLen, uintptr(b))
	if err != nil {
		return 0, fmt.Errorf("string length: %w", err)
	}
	// ABI: SysStringLen returns a UINT; on 386 one above MaxInt32 does not fit an int.
	l := uint64(uint32(n))
	if l > math.MaxInt {
		return 0, fmt.Errorf("string length %d does not fit an int", l)
	}
	return int(l), nil
}

// Text copies at most min(maxUnits, MaxTextUnits) UTF-16 units of b into a Go string, never
// splitting a surrogate pair, and reports whether it cut b short. b keeps its memory. A failure
// to read b is an error, never an empty or short string.
func (b BSTR) Text(maxUnits int) (string, bool, error) {
	n, err := b.Len()
	if err != nil {
		return "", false, err
	}
	if n == 0 {
		return "", false, nil
	}
	maxUnits = min(max(maxUnits, 0), MaxTextUnits)
	if maxUnits == 0 {
		return "", true, nil
	}
	k := n
	if maxUnits < n {
		k = maxUnits + 1 // one more unit tells clipUnits the string was cut; <= maxReadUnits
	}
	units, err := readUnits(uintptr(b), k)
	if err != nil {
		return "", false, fmt.Errorf("read string: %w", err)
	}
	s, cut := clipUnits(units, maxUnits)
	return s, cut, nil
}

// MaxTextUnits caps what Text copies whatever the caller asks: a string from another process
// cannot make fazai allocate more than this.
const MaxTextUnits = maxReadUnits - 1

// FreeBSTR frees b; zero is ignored.
func FreeBSTR(b BSTR) {
	if b != 0 {
		callProc(procSysFreeString, uintptr(b))
	}
}

// TakeBSTR copies up to maxUnits units of b, as Text does, and frees b, also on error.
func TakeBSTR(b BSTR, maxUnits int) (string, bool, error) {
	defer FreeBSTR(b)
	return b.Text(maxUnits)
}

// VARIANT types fazai reads.
const (
	VTEmpty = 0
	VTI4    = 3
	VTBSTR  = 8
	VTBool  = 11
)

// Variant is an OLE VARIANT: a type tag, three reserved words and a union.
type Variant struct {
	// ABI (oaidl.h): vt at offset 0, wReserved1..3, then the union at offset 8. The union is two
	// pointers wide (BRECORD) and at least 8 bytes: 24 bytes in all on 64-bit, 16 on 32-bit. On
	// 386 Go aligns this to 4 where MSVC uses 8; OLE reads VARIANTs through any alignment.
	VT  uint16
	_   [3]uint16
	val [2]uintptr
}

// The build fails if Variant or the handle types drift from the documented ABI sizes.
var (
	_ [unsafe.Sizeof(Variant{}) - (8 + 2*ptrSize)]struct{}
	_ [(8 + 2*ptrSize) - unsafe.Sizeof(Variant{})]struct{}
	_ [unsafe.Offsetof(Variant{}.val) - 8]struct{}
	_ [8 - unsafe.Offsetof(Variant{}.val)]struct{}
	_ [unsafe.Sizeof(windows.GUID{}) - 16]struct{}
	_ [16 - unsafe.Sizeof(windows.GUID{})]struct{}
)

// Clear frees what v holds (a BSTR, an interface, …) and resets it to VT_EMPTY.
func (v *Variant) Clear() error {
	// ABI: VariantClear(VARIANTARG*); v is Go memory kept alive for the call.
	r, err := callProc(procVariantClear, uintptr(unsafe.Pointer(v)))
	if err != nil {
		return fmt.Errorf("clear variant: %w", err)
	}
	return Check("clear variant", HRESULT(uint32(r)))
}

// Bool returns a VT_BOOL value; ok is false for any other type.
func (v *Variant) Bool() (val, ok bool) {
	if v.VT != VTBool {
		return false, false
	}
	// ABI: boolVal is a 16-bit VARIANT_BOOL at the union start (little-endian low bits).
	return uint16(v.val[0]) != 0, true
}

// Int returns a VT_I4 value.
func (v *Variant) Int() (int32, bool) {
	if v.VT != VTI4 {
		return 0, false
	}
	// ABI: lVal is a 32-bit LONG at the union start (little-endian low bits).
	return int32(uint32(v.val[0])), true
}

// BSTR returns a VT_BSTR value without copying it; v still owns it.
func (v *Variant) BSTR() (BSTR, bool) {
	if v.VT != VTBSTR {
		return 0, false
	}
	// ABI: bstrVal is the pointer-sized word at the union start.
	return BSTR(v.val[0]), true
}

// Text copies at most maxUnits units of a VT_BSTR value, as BSTR.Text does; ok is false for any
// other type. v still owns the BSTR.
func (v *Variant) Text(maxUnits int) (s string, truncated, ok bool, err error) {
	b, ok := v.BSTR()
	if !ok {
		return "", false, false, nil
	}
	s, truncated, err = b.Text(maxUnits)
	return s, truncated, true, err
}
