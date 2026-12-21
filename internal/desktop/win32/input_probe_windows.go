package win32

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	procOpenInputDesktop          = user32.NewProc("OpenInputDesktop")
	procCloseDesktop              = user32.NewProc("CloseDesktop")
	procGetThreadDesktop          = user32.NewProc("GetThreadDesktop")
	procGetUserObjectInformationW = user32.NewProc("GetUserObjectInformationW")
)

const (
	desktopReadObjects = 0x0001 // DESKTOP_READOBJECTS
	uoiName            = 2      // UOI_NAME
	desktopNameUnits   = 256
)

// ProbeCapabilities checks, without sending input or keeping pixels, that this process runs on
// the interactive desktop (input) and can read the screen (capture).
func ProbeCapabilities(ctx context.Context) (input, capture error) {
	return probeCapabilities(ctx, nativeProbe{})
}

type nativeProbe struct{}

func (nativeProbe) inputDesktop() error {
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		return fmt.Errorf("win32: find this process's session: %w", err)
	}
	if session == 0 {
		return errors.New("win32: fazai runs in session 0 (a service), which has no interactive desktop")
	}
	// The thread's desktop is read on the thread that asks.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// ABI: OpenInputDesktop(DWORD flags, BOOL inherit, ACCESS_MASK) returns an HDESK the caller
	// closes, 0 on failure (the secure desktop or a locked session).
	in, err := call(procOpenInputDesktop, 0, 0, desktopReadObjects)
	if in == 0 {
		return fmt.Errorf("win32: not on the interactive desktop: %w", failed("OpenInputDesktop", err))
	}
	// ABI: CloseDesktop(HDESK) returns a BOOL; in is the handle opened above.
	defer call(procCloseDesktop, in)
	inName, err := objectName(in)
	if err != nil {
		return err
	}
	// ABI: GetThreadDesktop(DWORD tid) returns the thread's HDESK, which is not closed.
	own, err := call(procGetThreadDesktop, uintptr(windows.GetCurrentThreadId()))
	if own == 0 {
		return fmt.Errorf("win32: %w", failed("GetThreadDesktop", err))
	}
	ownName, err := objectName(own)
	if err != nil {
		return err
	}
	if !strings.EqualFold(inName, ownName) {
		return fmt.Errorf("win32: the input desktop is %q, fazai runs on %q (a secure desktop or a locked session)", inName, ownName)
	}
	return nil
}

// objectName is a desktop's name (UOI_NAME), at most desktopNameUnits UTF-16 units.
func objectName(h uintptr) (string, error) {
	var buf [desktopNameUnits]uint16
	var needed uint32
	// ABI: GetUserObjectInformationW(HANDLE, int index, PVOID, DWORD bytes, LPDWORD needed)
	// writes at most bytes into buf and the required size into needed; both are Go memory alive
	// for the call. It returns a BOOL.
	r, err := call(procGetUserObjectInformationW, h, uoiName, uintptr(unsafe.Pointer(&buf[0])),
		unsafe.Sizeof(buf), uintptr(unsafe.Pointer(&needed)))
	runtime.KeepAlive(&buf)
	runtime.KeepAlive(&needed)
	if r == 0 {
		return "", fmt.Errorf("win32: %w", failed("GetUserObjectInformationW", err))
	}
	return windows.UTF16ToString(buf[:]), nil
}

// captureSample copies one pixel of the first monitor and drops it.
func (nativeProbe) captureSample() error {
	ms, err := monitors()
	if err != nil {
		return err
	}
	if len(ms) == 0 {
		return errors.New("win32: no monitors")
	}
	o := ms[0].out.Logical
	_, err = captureRect(int32(o.X), int32(o.Y), 1, 1)
	return err
}
