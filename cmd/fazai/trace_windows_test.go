package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// Every fixture lives under t.TempDir; no ACL outside it is read or changed.

func traceSDDL(t *testing.T, path string) (string, windows.SECURITY_DESCRIPTOR_CONTROL) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	return sd.String(), control
}

func setTraceDACL(t *testing.T, path, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
	runtime.KeepAlive(sd)
	if err != nil {
		t.Fatal(err)
	}
}

func TestTraceFileIsPrivateOnWindows(t *testing.T) {
	parent := t.TempDir()
	parentSDDL, _ := traceSDDL(t, parent)
	dir := filepath.Join(parent, "traces")
	f, err := createTrace(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// Closed before the checks: the trace handle holds DELETE, which other opens must share.
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(f.Name()) != dir {
		t.Errorf("trace at %s, want inside %s", f.Name(), dir)
	}
	for _, p := range []string{dir, f.Name()} {
		if err := winsys.VerifyPrivate(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
		if _, control := traceSDDL(t, p); control&windows.SE_DACL_PROTECTED == 0 {
			t.Errorf("%s DACL is not protected", p)
		}
	}
	if after, _ := traceSDDL(t, parent); after != parentSDDL {
		t.Errorf("parent DACL changed from %s to %s", parentSDDL, after)
	}
}

func TestTraceRejectsBroadFolderOnWindows(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "traces")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sid, err := winsys.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	setTraceDACL(t, dir, "D:P(A;OICI;FA;;;"+sid.String()+")(A;OICI;FR;;;WD)")
	before, _ := traceSDDL(t, dir)
	if f, err := createTrace(dir, time.Now()); err == nil {
		f.Close()
		t.Fatal("created a trace in a folder Everyone can read")
	}
	if after, _ := traceSDDL(t, dir); after != before {
		t.Errorf("folder DACL changed from %s to %s: it must never be changed", before, after)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("folder holds %v", entries)
	}
}
