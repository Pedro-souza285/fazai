package winsys

import (
	"errors"
	"testing"
)

func sandboxAccount() account {
	return account{name: "WDAGUtilityAccount", domain: "SANDBOX-PC", computer: "SANDBOX-PC", local: true, rid: 504, user: true}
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

func TestLiveInputGate(t *testing.T) {
	sb := sandboxAccount()
	if err := liveInputGate(sb, nil, "1"); err != nil {
		t.Fatalf("Sandbox with opt-in: %v", err)
	}
	for _, v := range []string{"", "0", "true", "yes", " 1"} {
		if err := liveInputGate(sb, nil, v); !errors.Is(err, ErrLiveInputNotEnabled) {
			t.Errorf("opt-in %q: got %v, want ErrLiveInputNotEnabled", v, err)
		}
	}
	host := sb
	host.rid = 1001
	if err := liveInputGate(host, nil, "1"); !errors.Is(err, ErrNotSandbox) {
		t.Errorf("host with opt-in: got %v, want ErrNotSandbox", err)
	}
	lookup := errors.New("lookup failed")
	err := liveInputGate(sb, lookup, "1")
	if !errors.Is(err, ErrNotSandbox) || !errors.Is(err, lookup) {
		t.Errorf("lookup failure: got %v, want ErrNotSandbox wrapping the cause", err)
	}
}
