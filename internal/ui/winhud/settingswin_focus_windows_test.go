//go:build windows

package winhud

import (
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/core"
)

// Focusing an unchecked auto radio notifies BN_CLICKED; coming back to the window must not
// pick again a choice that was changed elsewhere.
func TestSettingsWindowRestoringFocusDoesNotEditTheDraft(t *testing.T) {
	r := newPrefsRig(t)
	r.press(t, ctlApprove3)
	r.press(t, ctlSave)
	saved := prefsReceive(t, r.applied, "the save")
	yolo := r.ctlHandle(t, ctlApprove3)
	r.on(t, func() { r.w.view.lastFocus = yolo })

	next := saved
	next.Approvals = core.ApproveConsequential
	if err := r.ctl.UpdateSettings(next); err != nil {
		t.Fatal(err)
	}
	r.eventually(t, "the external change", func() bool { return sendMsg(yolo, bmGetCheck, 0, 0) == 0 })
	clean := func(what string) {
		t.Helper()
		if view := r.w.model.View(); view.Dirty || view.Form.Approvals != core.ApproveConsequential {
			t.Errorf("%s: approvals %q, dirty %t", what, view.Form.Approvals, view.Dirty)
		}
	}
	r.on(t, func() {
		r.w.restoreFocus()
		clean("restoring the focus")
		f := getFocus()
		if r.w.view.kinds[r.w.view.ids[f]] != kindRadio || sendMsg(f, bmGetCheck, 0, 0) != 1 {
			t.Errorf("focus is on control %d, want the checked radio", r.w.view.ids[f])
		}
		setFocus(0)
		r.w.focusOn(yolo)
		clean("focusing an unchecked radio")
	})
}

// The message strips are multiline edits, which keep Tab and ask their parent to move on.
func TestSettingsWindowTabLeavesAMessageStrip(t *testing.T) {
	r := newPrefsRig(t)
	r.typeInto(t, ctlFollowUp, "soon")
	r.press(t, ctlSave)
	failure := r.ctlHandle(t, ctlFailure)
	r.on(t, func() { setFocus(failure) })
	if ok, lastErr := call(procPostMessageW, failure, wmKeyDown, vkTab, 0); ok == 0 {
		t.Fatal(lastErr)
	}
	r.eventually(t, "Tab to leave the failure strip", func() bool {
		f := getFocus()
		return f != 0 && f != failure
	})
	r.on(t, func() {
		setFocus(failure)
		sendMsg(r.w.view.hwnd, wmNextDlgCtl, 1, 0) // what Shift+Tab sends
		if f := getFocus(); r.w.view.ids[f] != ctlSave {
			t.Errorf("Shift+Tab went to control %d, want Save", r.w.view.ids[f])
		}
	})
}

// Scrolling on a mouse message would move the control out from under the pointer.
func TestSettingsWindowScrollsToFocusForTheKeyboardOnly(t *testing.T) {
	r := newPrefsRig(t)
	r.on(t, func() {
		v := &r.w.view
		to := rect{0, 0, 560, 420}
		sendMsg(v.hwnd, wmDPIChanged, uintptr(v.sc.dpi)|uintptr(v.sc.dpi)<<16, uintptr(unsafe.Pointer(&to)))
		box := v.ctls[ctlOverlay]
		setFocus(box)
		r.w.scrollBody(0)
		through := func(message uint32, wp uintptr) {
			m := msg{hwnd: box, message: message, wParam: wp, time: uint32(bootMillis())}
			r.w.filter(&m)
		}
		through(wmLButtonUp, 0)
		if v.scroll != 0 {
			t.Errorf("a mouse message scrolled to %d", v.scroll)
		}
		through(wmKeyUp, vkShift)
		if v.scroll == 0 {
			t.Error("a key did not scroll to the focused control")
		}
	})
}

// accessibleName is what MSAA, and UI Automation through it, calls hwnd.
func accessibleName(t *testing.T, hwnd uintptr) string {
	t.Helper()
	iid := windows.GUID{Data1: 0x618736E0, Data2: 0x3C3D, Data3: 0x11CF,
		Data4: [8]byte{0x81, 0x0C, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}} // IAccessible
	var acc *struct{ vtbl *[11]uintptr }
	const objidClient = 0xFFFFFFFC
	hr, _, _ := windows.NewLazySystemDLL("oleacc.dll").NewProc("AccessibleObjectFromWindow").
		Call(hwnd, objidClient, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&acc)))
	if hr != 0 {
		t.Fatalf("AccessibleObjectFromWindow: %#x", hr)
	}
	defer syscall.SyscallN(acc.vtbl[2], uintptr(unsafe.Pointer(acc))) // Release
	// get_accName takes a VARIANT by value, which this ABI passes as a pointer to a copy.
	self := struct {
		vt      uint16
		_       [3]uint16
		val, _r uintptr
	}{vt: 3} // VT_I4, CHILDID_SELF
	var bstr *uint16
	hr, _, _ = syscall.SyscallN(acc.vtbl[10], uintptr(unsafe.Pointer(acc)),
		uintptr(unsafe.Pointer(&self)), uintptr(unsafe.Pointer(&bstr)))
	if bstr == nil {
		return ""
	}
	defer windows.NewLazySystemDLL("oleaut32.dll").NewProc("SysFreeString").Call(uintptr(unsafe.Pointer(bstr)))
	return windows.UTF16PtrToString(bstr)
}

// A screen reader names an unlabelled edit or list from the text just before it.
func TestSettingsWindowFieldsAreNamedByTheirLabels(t *testing.T) {
	r := newPrefsRig(t)
	r.on(t, func() {
		v := &r.w.view
		for field, label := range map[ctlID]ctlID{
			ctlSearch: ctlSearchLabel, ctlModels: ctlModelsLabel,
			ctlLanguage: ctlLanguageLabel, ctlFollowUp: ctlFollowUpLabel,
		} {
			want := strings.ReplaceAll(windowTextOf(v.ctls[label]), "&", "")
			if got := accessibleName(t, v.ctls[field]); got != want {
				t.Errorf("control %d is named %q, want %q", field, got, want)
			}
		}
	})
}
