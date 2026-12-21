package uia

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

// Vtable slots, in declaration order of UIAutomationClient.idl (IUnknown is 0-2).
const (
	// IUIAutomation
	slotGetRootElement              = 5
	slotElementFromHandleBuildCache = 10
	slotControlViewWalker           = 14
	slotCreateCacheRequest          = 20
	// IUIAutomation2 (after IUIAutomation's 58 slots)
	slotPutConnectionTimeout  = 61
	slotPutTransactionTimeout = 63
	// IUIAutomationCacheRequest
	slotCacheAddProperty = 3
	// IUIAutomationTreeWalker
	slotFirstChildBuildCache  = 10
	slotNextSiblingBuildCache = 12
	// IUIAutomationElement
	slotSetFocus                   = 3
	slotGetCurrentPropertyValue    = 10
	slotGetCachedPropertyValueEx   = 13
	slotGetCurrentPatternAs        = 14
	slotCurrentProcessID           = 20
	slotCurrentControlType         = 21
	slotCurrentName                = 23
	slotCurrentIsEnabled           = 28
	slotCurrentIsPassword          = 35
	slotCurrentIsOffscreen         = 38
	slotCachedControlType          = 53
	slotCachedLocalizedControlType = 54
	slotCachedName                 = 55
	slotCachedHasKeyboardFocus     = 58
	slotCachedIsKeyboardFocusable  = 59
	slotCachedIsEnabled            = 60
	slotCachedIsPassword           = 67
	slotCachedIsOffscreen          = 70
	slotCachedBoundingRectangle    = 75
	// Patterns
	slotInvoke   = 3 // IUIAutomationInvokePattern.Invoke
	slotToggle   = 3 // IUIAutomationTogglePattern.Toggle
	slotSelect   = 3 // IUIAutomationSelectionItemPattern.Select
	slotExpand   = 3 // IUIAutomationExpandCollapsePattern.Expand
	slotCollapse = 4 // IUIAutomationExpandCollapsePattern.Collapse
	slotSetValue = 3 // IUIAutomationValuePattern.SetValue
)

// Property and pattern IDs (UIA_*PropertyId, UIA_*PatternId) and status codes.
const (
	propBoundingRectangle    = 30001
	propControlType          = 30003
	propLocalizedControlType = 30004
	propName                 = 30005
	propHasKeyboardFocus     = 30008
	propIsKeyboardFocusable  = 30009
	propIsEnabled            = 30010
	propIsPassword           = 30019
	propIsOffscreen          = 30022
	propValueValue           = 30045
	patternInvoke            = 10000
	patternValue             = 10002
	patternExpandCollapse    = 10005
	patternSelectionItem     = 10010
	patternToggle            = 10015
	uiaElementNotAvailable   = 0x80040201 // UIA_E_ELEMENTNOTAVAILABLE
	rpcServerUnavailable     = 0x800706BA // HRESULT_FROM_WIN32(RPC_S_SERVER_UNAVAILABLE)
	rpcCallFailed            = 0x800706BE // HRESULT_FROM_WIN32(RPC_S_CALL_FAILED)
	ignoreDefault            = 1          // TRUE for GetCachedPropertyValueEx
	connectionTimeoutMs      = 2000
	transactionTimeoutMs     = 5000
)

// Class and interface IDs from UIAutomationClient.h.
var (
	clsidCUIAutomation8 = windows.GUID{Data1: 0xe22ad333, Data2: 0xb25f, Data3: 0x460c, Data4: [8]byte{0x83, 0xd0, 0x05, 0x81, 0x10, 0x73, 0x95, 0xc9}}
	clsidCUIAutomation  = windows.GUID{Data1: 0xff48dba4, Data2: 0x60ef, Data3: 0x4201, Data4: [8]byte{0xaa, 0x87, 0x54, 0x10, 0x3e, 0xef, 0x59, 0x4e}}
	iidIUIAutomation    = windows.GUID{Data1: 0x30cbe57d, Data2: 0xd9d0, Data3: 0x452a, Data4: [8]byte{0xab, 0x13, 0x7a, 0xc5, 0xac, 0x48, 0x25, 0xee}}
	iidIUIAutomation2   = windows.GUID{Data1: 0x34723aff, Data2: 0x0c9d, Data3: 0x49d0, Data4: [8]byte{0x98, 0x96, 0x7a, 0xb5, 0x2d, 0xf8, 0xcd, 0x8a}}

	iidInvokePattern         = windows.GUID{Data1: 0xfb377fbe, Data2: 0x8ea6, Data3: 0x46d5, Data4: [8]byte{0x9c, 0x73, 0x64, 0x99, 0x64, 0x2d, 0x30, 0x59}}
	iidValuePattern          = windows.GUID{Data1: 0xa94cd8b1, Data2: 0x0844, Data3: 0x4cd6, Data4: [8]byte{0x9d, 0x2d, 0x64, 0x05, 0x37, 0xab, 0x39, 0xe9}}
	iidTogglePattern         = windows.GUID{Data1: 0x94cf8058, Data2: 0x9b8d, Data3: 0x4ab9, Data4: [8]byte{0x8b, 0xfd, 0x4c, 0xd0, 0xa3, 0x3c, 0x8c, 0x70}}
	iidSelectionItemPattern  = windows.GUID{Data1: 0xa8efa66a, Data2: 0x0fda, Data3: 0x421a, Data4: [8]byte{0x91, 0x94, 0x38, 0x02, 0x1f, 0x35, 0x78, 0xea}}
	iidExpandCollapsePattern = windows.GUID{Data1: 0x619be086, Data2: 0x1f4e, Data3: 0x4ee4, Data4: [8]byte{0xba, 0xfa, 0x21, 0x01, 0x28, 0x73, 0x87, 0x30}}
)

// cachedProps is everything one element fetch brings over in a single cross-process call. The
// Value pattern's text is deliberately absent: it is read live, and only after the element says
// it is not a password field, so protected text never crosses into fazai.
var cachedProps = []uintptr{
	propBoundingRectangle, propControlType, propLocalizedControlType, propName,
	propHasKeyboardFocus, propIsKeyboardFocusable, propIsEnabled, propIsPassword, propIsOffscreen,
	propIsExpandCollapse, propIsInvoke, propIsSelectionItem, propIsToggle, propIsValue,
	propValueIsReadOnly, propExpandCollapseState, propSelectionItemSelected, propToggleState,
}

// rect is RECT.
type rect struct {
	// ABI (windef.h): four LONGs, 16 bytes on every architecture.
	Left, Top, Right, Bottom int32
}

// The build fails if rect drifts from RECT's size.
var (
	_ [unsafe.Sizeof(rect{}) - 16]struct{}
	_ [16 - unsafe.Sizeof(rect{})]struct{}
)

// automation is the UI Automation client: the root object, the control-view walker and the cache
// request every fetch uses. It belongs to the worker thread and implements client.
type automation struct {
	auto, walker, cache winsys.Object
}

var _ client[winsys.Object] = (*automation)(nil)

// openAutomation initializes COM on the worker thread (locked by the engine) and creates the
// client.
func openAutomation() (client[winsys.Object], func(), error) {
	uninit, err := winsys.InitCOM()
	if err != nil {
		return nil, nil, fmt.Errorf("uia: %w", err)
	}
	a, err := newAutomation()
	if err != nil {
		uninit()
		return nil, nil, err
	}
	return a, uninit, nil
}

func newAutomation() (*automation, error) {
	auto, err := winsys.CreateInstance(&clsidCUIAutomation8, &iidIUIAutomation)
	if err != nil {
		if auto, err = winsys.CreateInstance(&clsidCUIAutomation, &iidIUIAutomation); err != nil {
			return nil, fmt.Errorf("uia: UI Automation is unavailable: %w", err)
		}
	}
	a := &automation{auto: auto}
	// A hung application must not hang fazai: bound every cross-process call. IUIAutomation2
	// exists from Windows 8; without it the engine's deadlines still bound each request.
	if a2, err := winsys.QueryInterface(auto, &iidIUIAutomation2); err == nil {
		// ABI: put_ConnectionTimeout(DWORD) and put_TransactionTimeout(DWORD), milliseconds.
		err := errors.Join(
			winsys.Check("uia: connection timeout", winsys.Call(a2, slotPutConnectionTimeout, connectionTimeoutMs)),
			winsys.Check("uia: transaction timeout", winsys.Call(a2, slotPutTransactionTimeout, transactionTimeoutMs)))
		winsys.Release(a2)
		if err != nil {
			a.close()
			return nil, err
		}
	}
	// ABI: get_ControlViewWalker(IUIAutomationTreeWalker**); the out word is Go memory kept alive
	// by Call for the call and receives an AddRef'ed pointer.
	if err := winsys.Check("uia: control view walker", winsys.Call(auto, slotControlViewWalker, uintptr(unsafe.Pointer(&a.walker)))); err != nil {
		a.close()
		return nil, err
	}
	if a.walker == 0 {
		a.close()
		return nil, errors.New("uia: control view walker: no object")
	}
	// ABI: CreateCacheRequest(IUIAutomationCacheRequest**); as above.
	if err := winsys.Check("uia: cache request", winsys.Call(auto, slotCreateCacheRequest, uintptr(unsafe.Pointer(&a.cache)))); err != nil {
		a.close()
		return nil, err
	}
	if a.cache == 0 {
		a.close()
		return nil, errors.New("uia: cache request: no object")
	}
	for _, p := range cachedProps {
		// ABI: AddProperty(PROPERTYID), a 32-bit int passed in a full argument word.
		if err := winsys.Check(fmt.Sprintf("uia: cache property %d", p), winsys.Call(a.cache, slotCacheAddProperty, p)); err != nil {
			a.close()
			return nil, err
		}
	}
	return a, nil
}

func (a *automation) close() {
	winsys.Release(a.cache)
	winsys.Release(a.walker)
	winsys.Release(a.auto)
	*a = automation{}
}

// classify marks the failures that mean the element or its application went away.
func classify(what string, hr winsys.HRESULT) error {
	if !hr.Failed() {
		return nil
	}
	switch uint32(hr) {
	case uiaElementNotAvailable, rpcServerUnavailable, rpcCallFailed:
		return fmt.Errorf("%s: %w: %w", what, errGone, hr)
	}
	return fmt.Errorf("%s: %w", what, hr)
}

func (a *automation) ping() error {
	var root winsys.Object
	// ABI: GetRootElement(IUIAutomationElement**); the out word is Go memory kept alive by Call.
	if err := winsys.Check("uia: desktop root element", winsys.Call(a.auto, slotGetRootElement, uintptr(unsafe.Pointer(&root)))); err != nil {
		return err
	}
	if root == 0 {
		return errors.New("uia: desktop root element: no object")
	}
	winsys.Release(root)
	return nil
}

// fromWindow returns the element of a top-level window with its properties cached.
func (a *automation) fromWindow(hwnd uintptr) (winsys.Object, error) {
	var el winsys.Object
	// ABI: ElementFromHandleBuildCache(UIA_HWND, IUIAutomationCacheRequest*,
	// IUIAutomationElement**); the out word is Go memory kept alive by Call.
	if err := classify("uia: element of the window", winsys.Call(a.auto, slotElementFromHandleBuildCache, hwnd, uintptr(a.cache), uintptr(unsafe.Pointer(&el)))); err != nil {
		return 0, err
	}
	if el == 0 {
		return 0, errors.New("uia: the window has no accessible element")
	}
	return el, nil
}

// The tree methods implement tree[winsys.Object] for the walker.

func (a *automation) firstChild(e winsys.Object) (winsys.Object, bool, error) {
	var c winsys.Object
	// ABI: GetFirstChildElementBuildCache(IUIAutomationElement*, IUIAutomationCacheRequest*,
	// IUIAutomationElement**); NULL with S_OK means no child. Out word kept alive by Call.
	if err := classify("uia: first child", winsys.Call(a.walker, slotFirstChildBuildCache, uintptr(e), uintptr(a.cache), uintptr(unsafe.Pointer(&c)))); err != nil {
		return 0, false, err
	}
	return c, c != 0, nil
}

func (a *automation) nextSibling(e winsys.Object) (winsys.Object, bool, error) {
	var c winsys.Object
	// ABI: GetNextSiblingElementBuildCache, same shape as the first child call.
	if err := classify("uia: next sibling", winsys.Call(a.walker, slotNextSiblingBuildCache, uintptr(e), uintptr(a.cache), uintptr(unsafe.Pointer(&c)))); err != nil {
		return 0, false, err
	}
	return c, c != 0, nil
}

func (a *automation) release(e winsys.Object) { winsys.Release(e) }

// info reads the cached properties of e. A property that decides what fazai may read or do
// (control type, name, password, enabled, offscreen) fails the read rather than defaulting.
func (a *automation) info(e winsys.Object) (info, error) {
	var n info
	var err error
	if n.ctype, err = getInt32(e, slotCachedControlType, "control type"); err != nil {
		return info{}, err
	}
	if n.localized, err = getString(e, slotCachedLocalizedControlType, "control type name"); err != nil {
		return info{}, err
	}
	if n.name, err = getString(e, slotCachedName, "name"); err != nil {
		return info{}, err
	}
	if n.password, err = getBool(e, slotCachedIsPassword, "password"); err != nil {
		return info{}, err
	}
	if n.enabled, err = getBool(e, slotCachedIsEnabled, "enabled"); err != nil {
		return info{}, err
	}
	if n.offscreen, err = getBool(e, slotCachedIsOffscreen, "offscreen"); err != nil {
		return info{}, err
	}
	if n.focused, err = getBool(e, slotCachedHasKeyboardFocus, "keyboard focus"); err != nil {
		return info{}, err
	}
	if n.focusable, err = getBool(e, slotCachedIsKeyboardFocusable, "focusable"); err != nil {
		return info{}, err
	}
	var r rect
	// ABI: get_CachedBoundingRectangle(RECT*); r is Go memory kept alive by Call. A failure or an
	// empty rectangle leaves the bounds unknown.
	if hr := winsys.Call(e, slotCachedBoundingRectangle, uintptr(unsafe.Pointer(&r))); !hr.Failed() && r.Right > r.Left && r.Bottom > r.Top {
		// Physical screen pixels: the desktop layout of the win32 backend under per-monitor DPI
		// awareness. Widths in int64 so no LONG subtraction overflows.
		n.bounds = desktop.Rect{X: float64(r.Left), Y: float64(r.Top),
			W: float64(int64(r.Right) - int64(r.Left)), H: float64(int64(r.Bottom) - int64(r.Top))}
	}
	if err := readPatterns(cached(e), &n); err != nil {
		return info{}, err
	}
	return n, nil
}

// value reads the Value pattern's text live, after checking live that e is not a password field.
func (a *automation) value(e winsys.Object) (string, error) {
	pw, err := getBool(e, slotCurrentIsPassword, "password")
	if err != nil {
		return "", err
	}
	if pw {
		return "", errProtected
	}
	var v winsys.Variant
	// ABI: GetCurrentPropertyValue(PROPERTYID, VARIANT*); v is Go memory kept alive by Call and
	// owns what COM put in it until Clear.
	if err := classify("uia: value", winsys.Call(e, slotGetCurrentPropertyValue, propValueValue, uintptr(unsafe.Pointer(&v)))); err != nil {
		return "", err
	}
	s, _, ok, err := v.Text(textUnits)
	err = errors.Join(err, v.Clear())
	if err != nil {
		return "", fmt.Errorf("uia: value: %w", err)
	}
	if !ok {
		return "", nil // not a string: no value to show
	}
	return s, nil
}

func getString(e winsys.Object, slot int, what string) (string, error) {
	var b winsys.BSTR
	// ABI: a BSTR* getter; b is Go memory kept alive by Call and receives a BSTR the caller frees.
	if err := classify("uia: "+what, winsys.Call(e, slot, uintptr(unsafe.Pointer(&b)))); err != nil {
		return "", err
	}
	s, _, err := winsys.TakeBSTR(b, textUnits)
	if err != nil {
		return "", fmt.Errorf("uia: %s: %w", what, err)
	}
	return s, nil
}

func getBool(e winsys.Object, slot int, what string) (bool, error) {
	var v int32
	// ABI: a BOOL* getter (32-bit); v is Go memory kept alive by Call.
	if err := classify("uia: "+what, winsys.Call(e, slot, uintptr(unsafe.Pointer(&v)))); err != nil {
		return false, err
	}
	return v != 0, nil
}

func getInt32(e winsys.Object, slot int, what string) (int32, error) {
	var v int32
	// ABI: an int*/CONTROLTYPEID* getter (32-bit); v is Go memory kept alive by Call.
	if err := classify("uia: "+what, winsys.Call(e, slot, uintptr(unsafe.Pointer(&v)))); err != nil {
		return 0, err
	}
	return v, nil
}

// cached reads e's cached properties for readPatterns.
type cached winsys.Object

// cachedValue reads a cached property. It asks UI Automation not to substitute the property's
// default for an unsupported one (GetCachedPropertyValue would answer FALSE for a missing
// IsReadOnly, granting set_text): an unsupported property comes back as the "not supported"
// object or another type and is reported absent. A failed read or clear is an error.
func cachedValue[T any](e winsys.Object, prop uintptr, get func(*winsys.Variant) (T, bool)) (T, bool, error) {
	var zero T
	var v winsys.Variant
	// ABI: GetCachedPropertyValueEx(PROPERTYID, BOOL ignoreDefaultValue, VARIANT*); v is Go memory
	// kept alive by Call and owns what COM put in it until Clear.
	if err := classify("uia: cached property", winsys.Call(e, slotGetCachedPropertyValueEx, prop, ignoreDefault, uintptr(unsafe.Pointer(&v)))); err != nil {
		return zero, false, err
	}
	x, ok := get(&v)
	if err := v.Clear(); err != nil {
		return zero, false, err
	}
	if !ok {
		return zero, false, nil
	}
	return x, true, nil
}

func (c cached) boolProp(id uintptr) (bool, bool, error) {
	return cachedValue(winsys.Object(c), id, (*winsys.Variant).Bool)
}

func (c cached) intProp(id uintptr) (int32, bool, error) {
	return cachedValue(winsys.Object(c), id, (*winsys.Variant).Int)
}

// current reads what e is now, for the check before an action.
func (a *automation) current(e winsys.Object) (current, error) {
	var c current
	var pid int32
	var err error
	if pid, err = getInt32(e, slotCurrentProcessID, "process id"); err != nil {
		return current{}, err
	}
	if pid <= 0 {
		return current{}, fmt.Errorf("uia: process id %d is invalid", pid)
	}
	c.pid = int(pid)
	if c.ctype, err = getInt32(e, slotCurrentControlType, "control type"); err != nil {
		return current{}, err
	}
	if c.name, err = getString(e, slotCurrentName, "name"); err != nil {
		return current{}, err
	}
	if c.enabled, err = getBool(e, slotCurrentIsEnabled, "enabled"); err != nil {
		return current{}, err
	}
	if c.offscreen, err = getBool(e, slotCurrentIsOffscreen, "offscreen"); err != nil {
		return current{}, err
	}
	return c, nil
}

// pattern returns e's control pattern interface, or an error when it is not supported.
func pattern(e winsys.Object, id uintptr, iid *windows.GUID) (winsys.Object, error) {
	var p winsys.Object
	// ABI: GetCurrentPatternAs(PATTERNID, REFIID, void**); iid points at a package variable and p
	// is Go memory, both kept alive by Call; p receives an AddRef'ed pointer.
	if err := classify("uia: pattern", winsys.Call(e, slotGetCurrentPatternAs, id, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&p)))); err != nil {
		return 0, err
	}
	if p == 0 {
		return 0, errors.New("the element no longer supports this action")
	}
	return p, nil
}

func (a *automation) focus(e winsys.Object, ok func() error) error {
	if err := ok(); err != nil {
		return err
	}
	// ABI: SetFocus(void).
	return classify("uia: set focus", winsys.Call(e, slotSetFocus))
}

func (a *automation) act(e winsys.Object, action string, ok func() error) error {
	var id uintptr
	var iid *windows.GUID
	var slot int
	switch action {
	case "click":
		id, iid, slot = patternInvoke, &iidInvokePattern, slotInvoke
	case "toggle":
		id, iid, slot = patternToggle, &iidTogglePattern, slotToggle
	case "select":
		id, iid, slot = patternSelectionItem, &iidSelectionItemPattern, slotSelect
	case "expand":
		id, iid, slot = patternExpandCollapse, &iidExpandCollapsePattern, slotExpand
	case "collapse":
		id, iid, slot = patternExpandCollapse, &iidExpandCollapsePattern, slotCollapse
	default:
		return fmt.Errorf("unknown action %q", action)
	}
	p, err := pattern(e, id, iid)
	if err != nil {
		return err
	}
	defer winsys.Release(p)
	if err := ok(); err != nil {
		return err
	}
	// ABI: Invoke, Toggle, Select, Expand and Collapse take no argument.
	return classify("uia: "+action, winsys.Call(p, slot))
}

func (a *automation) setValue(e winsys.Object, text string, ok func() error) error {
	p, err := pattern(e, patternValue, &iidValuePattern)
	if err != nil {
		return err
	}
	defer winsys.Release(p)
	s, err := winsys.NewBSTR(text)
	if err != nil {
		return err
	}
	defer winsys.FreeBSTR(s)
	if err := ok(); err != nil {
		return err
	}
	// ABI: SetValue(BSTR) borrows s, which is freed after the call returns.
	return classify("uia: set value", winsys.Call(p, slotSetValue, uintptr(s)))
}
