package winsys

import (
	"errors"
	"testing"
)

func TestCurrentAccount(t *testing.T) {
	a, err := currentAccount()
	if err != nil {
		t.Fatal(err)
	}
	if a.name == "" || a.computer == "" {
		t.Fatalf("incomplete account: %+v", a)
	}
	if got := InWindowsSandbox(); got != isSandboxAccount(a) {
		t.Fatalf("InWindowsSandbox %v disagrees with the account %+v", got, a)
	}
}

// TestLiveInputNeedsSandbox is the negative guard on ordinary Windows hosts and CI: the opt-in
// alone never allows live input.
func TestLiveInputNeedsSandbox(t *testing.T) {
	if InWindowsSandbox() {
		t.Skip("running inside Windows Sandbox")
	}
	t.Setenv(LiveInputEnv, "1")
	if err := LiveInputAllowed(); !errors.Is(err, ErrNotSandbox) {
		t.Fatalf("got %v, want ErrNotSandbox", err)
	}
	// USERNAME is not evidence: the token decides.
	t.Setenv("USERNAME", "WDAGUtilityAccount")
	if InWindowsSandbox() {
		t.Fatal("USERNAME made the host look like the Sandbox")
	}
	if err := LiveInputAllowed(); !errors.Is(err, ErrNotSandbox) {
		t.Fatalf("got %v, want ErrNotSandbox", err)
	}
}

func TestLiveInputNeedsOptIn(t *testing.T) {
	t.Setenv(LiveInputEnv, "")
	if err := LiveInputAllowed(); err == nil {
		t.Fatal("live input allowed without the opt-in")
	}
}
