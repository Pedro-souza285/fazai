package winsys

import (
	"errors"
	"io/fs"
	"testing"
)

func sandboxAccount() account {
	return account{name: "WDAGUtilityAccount", domain: "SANDBOX-PC", computer: "SANDBOX-PC", local: true, rid: 504, user: true}
}

func hostAccount() account {
	return account{name: "nathan", domain: "HOST-PC", computer: "HOST-PC", local: true, rid: 1001, user: true}
}

// validMarker is the marker as an elevated administrator creates it on a disposable VM.
func validMarker() markerFacts {
	return markerFacts{
		finalPath: `\\?\C:\ProgramData\fazai-disposable-test-vm`,
		fileType:  fileTypeDisk,
		attrs:     0x20, // FILE_ATTRIBUTE_ARCHIVE
		links:     1,
		owner:     "S-1-5-32-544", // Administrators
	}
}

func TestIsSandboxAccount(t *testing.T) {
	if !isSandboxAccount(sandboxAccount()) {
		t.Fatal("the Sandbox account was not recognized")
	}
	lower := sandboxAccount()
	lower.name, lower.domain = "wdagutilityaccount", "sandbox-pc"
	if !isSandboxAccount(lower) {
		t.Error("account names are case-insensitive on Windows")
	}
	cases := map[string]func(*account){
		"other name":         func(a *account) { a.name = "nathan" },
		"renamed local user": func(a *account) { a.rid = 1001 },
		"administrator":      func(a *account) { a.rid = 500 },
		"domain account":     func(a *account) { a.domain = "CORP" },
		"not account domain": func(a *account) { a.local = false },
		"group":              func(a *account) { a.user = false },
		"unknown computer":   func(a *account) { a.computer, a.domain = "", "" },
		"zero value":         func(a *account) { *a = account{} },
	}
	for name, mutate := range cases {
		a := sandboxAccount()
		mutate(&a)
		if isSandboxAccount(a) {
			t.Errorf("%s: accepted as the Sandbox account", name)
		}
	}
}

func TestMarkerPathIsLiteral(t *testing.T) {
	if DisposableVMMarker != `C:\ProgramData\fazai-disposable-test-vm` {
		t.Fatalf("marker path %q", DisposableVMMarker)
	}
}

func TestCheckMarkerAcceptsAdminOwners(t *testing.T) {
	// Literal SIDs: a change to the policy constants must fail this test.
	for _, owner := range []string{"S-1-5-18", "S-1-5-32-544"} {
		m := validMarker()
		m.owner = owner
		if err := checkMarker(m); err != nil {
			t.Errorf("owner %s: %v", owner, err)
		}
	}
	m := validMarker()
	m.finalPath = `\\?\c:\programdata\FAZAI-DISPOSABLE-TEST-VM`
	if err := checkMarker(m); err != nil {
		t.Errorf("path case: %v", err)
	}
}

func TestCheckMarkerRejects(t *testing.T) {
	cases := map[string]func(*markerFacts){
		"zero value":            func(m *markerFacts) { *m = markerFacts{} },
		"user owner":            func(m *markerFacts) { m.owner = "S-1-5-21-1-2-3-1001" },
		"users group owner":     func(m *markerFacts) { m.owner = "S-1-5-32-545" },
		"trustedinstaller":      func(m *markerFacts) { m.owner = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464" },
		"empty owner":           func(m *markerFacts) { m.owner = "" },
		"malformed owner":       func(m *markerFacts) { m.owner = "S-1-5-18-0" },
		"padded owner":          func(m *markerFacts) { m.owner = " S-1-5-18" },
		"lowercase owner":       func(m *markerFacts) { m.owner = "s-1-5-18" },
		"directory":             func(m *markerFacts) { m.attrs |= fileAttributeDirectory },
		"reparse point":         func(m *markerFacts) { m.attrs |= fileAttributeReparse },
		"reparse directory":     func(m *markerFacts) { m.attrs |= fileAttributeReparse | fileAttributeDirectory },
		"pipe":                  func(m *markerFacts) { m.fileType = 0x0003 },
		"character device":      func(m *markerFacts) { m.fileType = 0x0002 },
		"unknown type":          func(m *markerFacts) { m.fileType = 0 },
		"hard link":             func(m *markerFacts) { m.links = 2 },
		"no links":              func(m *markerFacts) { m.links = 0 },
		"through a junction":    func(m *markerFacts) { m.finalPath = `\\?\D:\elsewhere\fazai-disposable-test-vm` },
		"other name":            func(m *markerFacts) { m.finalPath = `\\?\C:\ProgramData\fazai-disposable-test-vm.txt` },
		"stream":                func(m *markerFacts) { m.finalPath = `\\?\C:\ProgramData\fazai-disposable-test-vm:x` },
		"no prefix":             func(m *markerFacts) { m.finalPath = `C:\ProgramData\fazai-disposable-test-vm` },
		"unc":                   func(m *markerFacts) { m.finalPath = `\\?\UNC\server\c$\ProgramData\fazai-disposable-test-vm` },
		"volume guid":           func(m *markerFacts) { m.finalPath = `\\?\Volume{0}\ProgramData\fazai-disposable-test-vm` },
		"empty path":            func(m *markerFacts) { m.finalPath = "" },
		"system but hard-link":  func(m *markerFacts) { m.owner, m.links = sidLocalSystem, 3 },
		"admins but directory":  func(m *markerFacts) { m.owner, m.attrs = sidAdministrators, fileAttributeDirectory },
		"system but reparse":    func(m *markerFacts) { m.owner, m.attrs = sidLocalSystem, fileAttributeReparse },
		"admins but other path": func(m *markerFacts) { m.finalPath = `\\?\C:\Users\x\fazai-disposable-test-vm` },
	}
	for name, mutate := range cases {
		m := validMarker()
		mutate(&m)
		if err := checkMarker(m); !errors.Is(err, errBadMarker) {
			t.Errorf("%s: got %v, want errBadMarker", name, err)
		}
	}
}

func TestLiveInputGate(t *testing.T) {
	missing := &fs.PathError{Op: "open", Path: DisposableVMMarker, Err: fs.ErrNotExist}
	lookup := errors.New("lookup failed")
	sandbox := evidence{account: sandboxAccount(), markerErr: missing}
	vm := evidence{account: hostAccount(), marker: validMarker()}
	host := evidence{account: hostAccount(), markerErr: missing}

	for name, e := range map[string]evidence{
		"sandbox":                       sandbox,
		"sandbox with a bad marker":     {account: sandboxAccount(), marker: markerFacts{owner: "S-1-5-32-545"}},
		"marked vm":                     vm,
		"marked vm, account lookup":     {accountErr: lookup, marker: validMarker()},
		"marked vm, system owner":       {account: hostAccount(), marker: func() markerFacts { m := validMarker(); m.owner = "S-1-5-18"; return m }()},
		"sandbox account and marked vm": {account: sandboxAccount(), marker: validMarker()},
	} {
		if err := liveInputGate("1", e); err != nil {
			t.Errorf("%s with opt-in: %v", name, err)
		}
	}

	// The opt-in is required everywhere and checked first.
	for _, e := range []evidence{sandbox, vm, host, {}} {
		for _, v := range []string{"", "0", "true", "yes", " 1", "1 ", "01"} {
			if err := liveInputGate(v, e); !errors.Is(err, ErrLiveInputNotEnabled) {
				t.Errorf("opt-in %q on %+v: got %v, want ErrLiveInputNotEnabled", v, e, err)
			}
		}
	}

	refused := map[string]struct {
		e    evidence
		want []error
	}{
		"host, no marker":       {host, []error{fs.ErrNotExist}},
		"account lookup failed": {evidence{account: sandboxAccount(), accountErr: lookup, markerErr: missing}, []error{lookup, fs.ErrNotExist}},
		"marker read failed":    {evidence{account: hostAccount(), marker: validMarker(), markerErr: lookup}, []error{lookup}},
		"marker owned by user":  {evidence{account: hostAccount(), marker: func() markerFacts { m := validMarker(); m.owner = "S-1-5-21-1-2-3-1001"; return m }()}, []error{errBadMarker}},
		"marker is directory":   {evidence{account: hostAccount(), marker: func() markerFacts { m := validMarker(); m.attrs = fileAttributeDirectory; return m }()}, []error{errBadMarker}},
		"marker is reparse":     {evidence{account: hostAccount(), marker: func() markerFacts { m := validMarker(); m.attrs = fileAttributeReparse; return m }()}, []error{errBadMarker, ErrReparse}},
		"zero evidence":         {evidence{}, []error{errBadMarker}},
	}
	for name, c := range refused {
		err := liveInputGate("1", c.e)
		if !errors.Is(err, ErrNotSandbox) {
			t.Errorf("%s: got %v, want ErrNotSandbox", name, err)
			continue
		}
		for _, w := range c.want {
			if !errors.Is(err, w) {
				t.Errorf("%s: %v does not wrap %v", name, err, w)
			}
		}
	}
}
