package win32

import (
	"errors"
	"fmt"
	"image"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// DXGI Desktop Duplication: the compositor hands over its own copy of each monitor, so a capture is
// one GPU copy and one mapped read instead of a GDI blit through the screen DC. Vtable slots below
// come from dxgi.idl, dxgi1_2.idl and d3d11.idl (interface declaration order, IUnknown's three
// first).

var (
	dxgiDLL  = windows.NewLazySystemDLL("dxgi.dll")
	d3d11DLL = windows.NewLazySystemDLL("d3d11.dll")

	procCreateDXGIFactory1 = dxgiDLL.NewProc("CreateDXGIFactory1")
	procD3D11CreateDevice  = d3d11DLL.NewProc("D3D11CreateDevice")

	// {770AAE78-F26F-4DBA-A829-253C83D1B387}
	iidIDXGIFactory1 = windows.GUID{Data1: 0x770aae78, Data2: 0xf26f, Data3: 0x4dba,
		Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
	// {00CDDEA8-939B-4B83-A340-A685226666CC}
	iidIDXGIOutput1 = windows.GUID{Data1: 0x00cddea8, Data2: 0x939b, Data3: 0x4b83,
		Data4: [8]byte{0xa3, 0x40, 0xa6, 0x85, 0x22, 0x66, 0x66, 0xcc}}
	// {6F15AAF2-D208-4E89-9AB4-489535D34F9C}
	iidID3D11Texture2D = windows.GUID{Data1: 0x6f15aaf2, Data2: 0xd208, Data3: 0x4e89,
		Data4: [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}}
)

const (
	// IDXGIFactory1 : IDXGIFactory : IDXGIObject (3–6)
	slotFactoryEnumAdapters1 = 12
	// IDXGIAdapter : IDXGIObject
	slotAdapterEnumOutputs = 7
	// IDXGIOutput : IDXGIObject; IDXGIOutput1 adds 19–22
	slotOutputGetDesc          = 7
	slotOutput1DuplicateOutput = 22
	// IDXGIOutputDuplication : IDXGIObject
	slotDupGetDesc          = 7
	slotDupAcquireNextFrame = 8
	slotDupReleaseFrame     = 14
	// ID3D11Device : IUnknown
	slotDeviceCreateTexture2D = 5
	// ID3D11DeviceContext : ID3D11DeviceChild (3–6)
	slotCtxMap          = 14
	slotCtxUnmap        = 15
	slotCtxCopyResource = 47
	// ID3D11Texture2D : ID3D11Resource (7–9) : ID3D11DeviceChild
	slotTexGetDesc = 10

	d3d11SDKVersion      = 7
	d3dDriverTypeUnknown = 0
	d3d11UsageStaging    = 3
	d3d11CPUAccessRead   = 0x20000
	d3d11MapRead         = 1
	dxgiFormatB8G8R8A8   = 87 // DXGI_FORMAT_B8G8R8A8_UNORM, what duplication always hands out
	firstFrameTimeoutMs  = 500

	dxgiErrInvalidCall    = 0x887A0001
	dxgiErrNotFound       = 0x887A0002
	dxgiErrDeviceRemoved  = 0x887A0005
	dxgiErrDeviceReset    = 0x887A0007
	dxgiErrAccessLost     = 0x887A0026
	dxgiErrWaitTimeout    = 0x887A0027
	maxAdapters, maxOuts  = 16, 16 // bounds on enumeration against a misbehaving driver
	dxgiOutputDeviceChars = 32
)

// dxgiOutputDesc is DXGI_OUTPUT_DESC: DeviceName[32], DesktopCoordinates, AttachedToDesktop,
// Rotation, Monitor (an HMONITOR, pointer aligned).
type dxgiOutputDesc struct {
	device   [dxgiOutputDeviceChars]uint16
	coords   rect
	attached int32
	rotation uint32
	monitor  uintptr
}

// dxgiOutduplDesc is DXGI_OUTDUPL_DESC: a DXGI_MODE_DESC (seven UINT-sized fields), Rotation and
// DesktopImageInSystemMemory.
type dxgiOutduplDesc struct {
	width, height  uint32
	refreshN       uint32
	refreshD       uint32
	format         uint32
	scanline       uint32
	scaling        uint32
	rotation       uint32
	inSystemMemory int32
}

// d3d11Texture2DDesc is D3D11_TEXTURE2D_DESC: eleven UINT-sized fields.
type d3d11Texture2DDesc struct {
	width, height  uint32
	mipLevels      uint32
	arraySize      uint32
	format         uint32
	sampleCount    uint32
	sampleQuality  uint32
	usage          uint32
	bindFlags      uint32
	cpuAccessFlags uint32
	miscFlags      uint32
}

// d3d11Mapped is D3D11_MAPPED_SUBRESOURCE. data is typed as a pointer because Map writes a real
// address into it (driver memory, valid until Unmap); Go never builds it from an integer.
type d3d11Mapped struct {
	data       unsafe.Pointer
	rowPitch   uint32
	depthPitch uint32
}

// dxgiFrameInfo is DXGI_OUTDUPL_FRAME_INFO: two LARGE_INTEGER times, AccumulatedFrames,
// RectsCoalesced, ProtectedContentMaskedOut, a DXGI_OUTDUPL_POINTER_POSITION (POINT and BOOL),
// TotalMetadataBufferSize and PointerShapeBufferSize; 48 bytes with no padding on either
// architecture.
type dxgiFrameInfo struct {
	lastPresentTime   int64
	lastMouseUpdate   int64
	accumulatedFrames uint32
	rectsCoalesced    int32
	protectedMasked   int32
	pointer           point
	pointerVisible    int32
	totalMetadata     uint32
	pointerShapeSize  uint32
}

// The build fails if a DXGI or D3D11 structure drifts from the headers' sizes: DXGI_OUTPUT_DESC is
// 88 bytes plus a pointer (96 on amd64, 92 on 386), D3D11_MAPPED_SUBRESOURCE a pointer plus 8.
var (
	_ [unsafe.Sizeof(dxgiOutputDesc{}) - (88 + unsafe.Sizeof(uintptr(0)))]struct{}
	_ [(88 + unsafe.Sizeof(uintptr(0))) - unsafe.Sizeof(dxgiOutputDesc{})]struct{}
	_ [unsafe.Sizeof(dxgiOutduplDesc{}) - 36]struct{}
	_ [36 - unsafe.Sizeof(dxgiOutduplDesc{})]struct{}
	_ [unsafe.Sizeof(d3d11Texture2DDesc{}) - 44]struct{}
	_ [44 - unsafe.Sizeof(d3d11Texture2DDesc{})]struct{}
	_ [unsafe.Sizeof(d3d11Mapped{}) - (8 + unsafe.Sizeof(uintptr(0)))]struct{}
	_ [(8 + unsafe.Sizeof(uintptr(0))) - unsafe.Sizeof(d3d11Mapped{})]struct{}
	_ [unsafe.Sizeof(dxgiFrameInfo{}) - 48]struct{}
	_ [48 - unsafe.Sizeof(dxgiFrameInfo{})]struct{}
)

func init() {
	openPlatformDuplication = func(name string) (duplicator, error) {
		d, err := openDuplication(name)
		if err != nil {
			return nil, err // never a typed nil inside the interface
		}
		return d, nil
	}
}

// duplication is one monitor's live duplication and the CPU-readable copy of its last frame. Its
// owner (dxgiCapturer) serializes every call.
type duplication struct {
	device    winsys.Object // ID3D11Device
	ctx       winsys.Object // ID3D11DeviceContext (immediate, not thread safe)
	dup       winsys.Object // IDXGIOutputDuplication
	staging   winsys.Object // ID3D11Texture2D, CPU-readable
	w, h      int           // staging texture size: the desktop before rotation
	rotation  uint32
	haveFrame bool
}

func (d *duplication) close() {
	winsys.Release(d.staging)
	winsys.Release(d.dup)
	winsys.Release(d.ctx)
	winsys.Release(d.device)
	*d = duplication{}
}

// stale marks HRESULTs after which rebuilding the duplication may help.
func stale(what string, hr winsys.HRESULT) error {
	err := winsys.Check(what, hr)
	switch uint32(hr) {
	case dxgiErrAccessLost, dxgiErrInvalidCall, dxgiErrDeviceRemoved, dxgiErrDeviceReset:
		return &staleError{err}
	}
	return err
}

// openDuplication finds the adapter output with the given device name and duplicates it on a
// device created on that adapter (an output can only be duplicated from its own adapter).
func openDuplication(name string) (*duplication, error) {
	var factory winsys.Object
	// ABI: CreateDXGIFactory1(REFIID, void**) returns an HRESULT; the IID and out pointer are Go
	// memory kept alive for the call, which stores an AddRef'ed IDXGIFactory1.
	r, err := call(procCreateDXGIFactory1, uintptr(unsafe.Pointer(&iidIDXGIFactory1)), uintptr(unsafe.Pointer(&factory)))
	if procCreateDXGIFactory1.Find() != nil {
		return nil, fmt.Errorf("win32: desktop duplication needs DXGI 1.1: %w", err)
	}
	if err := winsys.Check("win32: create DXGI factory", winsys.HRESULT(uint32(r))); err != nil {
		return nil, err
	}
	if factory == 0 {
		return nil, errors.New("win32: create DXGI factory: no object")
	}
	defer winsys.Release(factory)
	for i := uintptr(0); i < maxAdapters; i++ {
		var adapter winsys.Object
		// ABI: IDXGIFactory1::EnumAdapters1(UINT, IDXGIAdapter1**); out receives an AddRef'ed adapter.
		hr := winsys.Call(factory, slotFactoryEnumAdapters1, i, uintptr(unsafe.Pointer(&adapter)))
		if uint32(hr) == dxgiErrNotFound {
			break
		}
		if err := winsys.Check("win32: list graphics adapters", hr); err != nil {
			return nil, err
		}
		if adapter == 0 {
			return nil, errors.New("win32: list graphics adapters: no object")
		}
		d, found, err := duplicateOnAdapter(adapter, name)
		winsys.Release(adapter)
		if found || err != nil {
			return d, err
		}
	}
	return nil, fmt.Errorf("win32: no graphics adapter drives %s", name)
}

// duplicateOnAdapter duplicates the output called name if adapter drives it.
func duplicateOnAdapter(adapter winsys.Object, name string) (*duplication, bool, error) {
	for j := uintptr(0); j < maxOuts; j++ {
		var output winsys.Object
		// ABI: IDXGIAdapter::EnumOutputs(UINT, IDXGIOutput**); out receives an AddRef'ed output.
		hr := winsys.Call(adapter, slotAdapterEnumOutputs, j, uintptr(unsafe.Pointer(&output)))
		if uint32(hr) == dxgiErrNotFound {
			return nil, false, nil
		}
		if err := winsys.Check("win32: list adapter outputs", hr); err != nil {
			return nil, false, err
		}
		if output == 0 {
			return nil, false, errors.New("win32: list adapter outputs: no object")
		}
		var desc dxgiOutputDesc
		// ABI: IDXGIOutput::GetDesc(DXGI_OUTPUT_DESC*) fills desc, Go memory kept alive for the call.
		hr = winsys.Call(output, slotOutputGetDesc, uintptr(unsafe.Pointer(&desc)))
		if hr.Failed() || desc.attached == 0 || !strings.EqualFold(windows.UTF16ToString(desc.device[:]), name) {
			winsys.Release(output)
			continue // a detached output, or another monitor
		}
		d, err := duplicateOutput(adapter, output, name)
		winsys.Release(output)
		return d, true, err
	}
	return nil, false, nil
}

func duplicateOutput(adapter, output winsys.Object, name string) (*duplication, error) {
	d := &duplication{}
	var level uint32
	// ABI: D3D11CreateDevice(IDXGIAdapter*, D3D_DRIVER_TYPE, HMODULE, UINT flags,
	// const D3D_FEATURE_LEVEL*, UINT levels, UINT sdk, ID3D11Device**, D3D_FEATURE_LEVEL*,
	// ID3D11DeviceContext**) returns an HRESULT; the out pointers are Go memory kept alive for the
	// call and receive AddRef'ed objects. A given adapter requires D3D_DRIVER_TYPE_UNKNOWN.
	r, err := call(procD3D11CreateDevice, uintptr(adapter), d3dDriverTypeUnknown, 0, 0, 0, 0, d3d11SDKVersion,
		uintptr(unsafe.Pointer(&d.device)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&d.ctx)))
	if procD3D11CreateDevice.Find() != nil {
		return nil, fmt.Errorf("win32: desktop duplication needs Direct3D 11: %w", err)
	}
	if err := winsys.Check("win32: create Direct3D device", winsys.HRESULT(uint32(r))); err != nil {
		d.close()
		return nil, err
	}
	if d.device == 0 || d.ctx == 0 {
		d.close()
		return nil, errors.New("win32: create Direct3D device: no object")
	}
	out1, err := winsys.QueryInterface(output, &iidIDXGIOutput1)
	if err != nil {
		d.close()
		return nil, fmt.Errorf("win32: desktop duplication needs Windows 8 or later: %w", err)
	}
	defer winsys.Release(out1)
	// ABI: IDXGIOutput1::DuplicateOutput(IUnknown* device, IDXGIOutputDuplication**); out
	// receives an AddRef'ed duplication.
	if hr := winsys.Call(out1, slotOutput1DuplicateOutput, uintptr(d.device), uintptr(unsafe.Pointer(&d.dup))); hr.Failed() {
		d.close()
		return nil, winsys.Check("win32: duplicate "+name, hr)
	}
	if d.dup == 0 {
		d.close()
		return nil, fmt.Errorf("win32: duplicate %s: no object", name)
	}
	var dd dxgiOutduplDesc
	// ABI: IDXGIOutputDuplication::GetDesc(DXGI_OUTDUPL_DESC*) returns void; dd is Go memory kept
	// alive for the call. Its rotation is the one the duplication delivers frames for.
	winsys.Call(d.dup, slotDupGetDesc, uintptr(unsafe.Pointer(&dd)))
	d.rotation = dd.rotation
	if _, _, err := rotatedSize(1, 1, d.rotation); err != nil {
		d.close()
		return nil, err
	}
	return d, nil
}

// capture returns the current frame of the duplicated monitor as displayed, wantW×wantH.
func (d *duplication) capture(wantW, wantH int) (*image.RGBA, error) {
	timeout := uintptr(0)
	if !d.haveFrame {
		timeout = firstFrameTimeoutMs
	}
	if err := d.acquire(timeout); err != nil {
		return nil, err
	}
	dw, dh, err := rotatedSize(d.w, d.h, d.rotation)
	if err != nil {
		return nil, err
	}
	if dw != wantW || dh != wantH {
		// A mode or rotation change since the duplication was made.
		return nil, &staleError{fmt.Errorf("win32: duplicated frame is %dx%d, the monitor is %dx%d", dw, dh, wantW, wantH)}
	}
	return d.read()
}

// acquire takes the next frame into the staging copy. No new frame within timeout means the
// screen has not changed since the last one, which the staging copy already holds.
func (d *duplication) acquire(timeoutMs uintptr) (err error) {
	var info dxgiFrameInfo
	var res winsys.Object
	// ABI: IDXGIOutputDuplication::AcquireNextFrame(UINT ms, DXGI_OUTDUPL_FRAME_INFO*,
	// IDXGIResource**); on success res is AddRef'ed and the frame stays held until ReleaseFrame.
	hr := winsys.Call(d.dup, slotDupAcquireNextFrame, timeoutMs, uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&res)))
	if uint32(hr) == dxgiErrWaitTimeout {
		if d.haveFrame {
			return nil
		}
		return errNoFirstFrame
	}
	if hr.Failed() {
		return stale("win32: acquire frame", hr)
	}
	// ABI: ReleaseFrame() returns an HRESULT. A failure (access lost meanwhile) fails this attempt
	// so the duplication is rebuilt, instead of surfacing on some later capture.
	defer func() {
		if hr := winsys.Call(d.dup, slotDupReleaseFrame); hr.Failed() && err == nil {
			err = stale("win32: release frame", hr)
		}
	}()
	defer winsys.Release(res)
	fresh, err := frameUpdate(d.haveFrame, info.lastPresentTime)
	if err != nil || !fresh {
		return err // nil when only the pointer moved: the held image is current
	}
	if res == 0 {
		return errors.New("win32: acquire frame: no resource")
	}
	tex, err := winsys.QueryInterface(res, &iidID3D11Texture2D)
	if err != nil {
		return fmt.Errorf("win32: frame texture: %w", err)
	}
	defer winsys.Release(tex)
	var td d3d11Texture2DDesc
	// ABI: ID3D11Texture2D::GetDesc(D3D11_TEXTURE2D_DESC*) returns void; td is Go memory.
	winsys.Call(tex, slotTexGetDesc, uintptr(unsafe.Pointer(&td)))
	if td.format != dxgiFormatB8G8R8A8 {
		return fmt.Errorf("win32: desktop format %d is not 8-bit BGRA", td.format)
	}
	tw, th, err := textureSize(td.width, td.height)
	if err != nil {
		return err
	}
	if d.staging != 0 && (tw != d.w || th != d.h) {
		return &staleError{fmt.Errorf("win32: desktop texture changed to %dx%d", tw, th)}
	}
	if d.staging == 0 {
		td.mipLevels, td.arraySize, td.sampleCount, td.sampleQuality = 1, 1, 1, 0
		td.usage, td.bindFlags, td.cpuAccessFlags, td.miscFlags = d3d11UsageStaging, 0, d3d11CPUAccessRead, 0
		var staging winsys.Object
		// ABI: ID3D11Device::CreateTexture2D(const D3D11_TEXTURE2D_DESC*, const
		// D3D11_SUBRESOURCE_DATA*, ID3D11Texture2D**); out receives an AddRef'ed texture.
		if hr := winsys.Call(d.device, slotDeviceCreateTexture2D, uintptr(unsafe.Pointer(&td)), 0, uintptr(unsafe.Pointer(&staging))); hr.Failed() {
			return stale("win32: create staging texture", hr)
		}
		if staging == 0 {
			return errors.New("win32: create staging texture: no object")
		}
		d.staging, d.w, d.h = staging, tw, th
	}
	// ABI: ID3D11DeviceContext::CopyResource(ID3D11Resource* dst, ID3D11Resource* src) returns
	// void; both have the same size and format, checked above.
	winsys.Call(d.ctx, slotCtxCopyResource, uintptr(d.staging), uintptr(tex))
	d.haveFrame = true
	return nil
}

// read maps the staging copy and returns it as displayed (rotated like the monitor).
func (d *duplication) read() (*image.RGBA, error) {
	var m d3d11Mapped
	// ABI: ID3D11DeviceContext::Map(ID3D11Resource*, UINT sub, D3D11_MAP, UINT flags,
	// D3D11_MAPPED_SUBRESOURCE*) returns an HRESULT; m is Go memory kept alive for the call.
	if hr := winsys.Call(d.ctx, slotCtxMap, uintptr(d.staging), 0, d3d11MapRead, 0, uintptr(unsafe.Pointer(&m))); hr.Failed() {
		return nil, stale("win32: map frame", hr)
	}
	// ABI: Unmap(ID3D11Resource*, UINT sub) returns void; after it m.data is invalid, and no slice
	// of it outlives this function.
	defer winsys.Call(d.ctx, slotCtxUnmap, uintptr(d.staging), 0)
	if m.data == nil {
		return nil, errors.New("win32: mapped frame has no data")
	}
	pitch, err := mappedPitch(m.rowPitch)
	if err != nil {
		return nil, err
	}
	n, err := frameLen(d.w, d.h, pitch)
	if err != nil {
		return nil, err
	}
	// ABI: Map guarantees h rows of RowPitch bytes for the staging texture (the last row at least
	// w*4), so n bytes from m.data are mapped until Unmap.
	src := unsafe.Slice((*byte)(m.data), n)
	return newFrame(src, d.w, d.h, pitch, d.rotation)
}
