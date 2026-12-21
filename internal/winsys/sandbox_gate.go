package winsys

import (
	"errors"
	"fmt"
	"strings"
)

// LiveInputEnv must be "1" for a test to inject input, focus windows or drive controls, and then
// only inside Windows Sandbox. Both conditions are required: the opt-in alone never reaches the
// user's own desktop, and the Sandbox alone never runs live tests by accident.
const LiveInputEnv = "FAZAI_LIVE_WIN32_INPUT"

// sandboxAccountName and sandboxAccountRID identify Windows Sandbox's only account. The RID is
// DOMAIN_USER_RID_WDAG_ACCOUNT (ntsecapi.h): another local account renamed to that name has another
// RID, and a domain account of that name lives in another domain. A host with the Sandbox feature
// also has a disabled WDAGUtilityAccount nobody logs on with; LiveInputEnv covers the rest.
const (
	sandboxAccountName = "WDAGUtilityAccount"
	sandboxAccountRID  = 504
)

var (
	// ErrNotSandbox means the process does not run as Windows Sandbox's account.
	ErrNotSandbox = errors.New("not running inside Windows Sandbox")
	// ErrLiveInputNotEnabled means the live-input opt-in is missing.
	ErrLiveInputNotEnabled = fmt.Errorf("live input tests are disabled; set %s=1 inside Windows Sandbox", LiveInputEnv)
)

// account is what the process token says about the user it runs as.
type account struct {
	name     string // LookupAccountSid name
	domain   string // LookupAccountSid domain: the computer for a local account
	computer string // NetBIOS computer name
	local    bool   // the SID is in the computer's account domain (S-1-5-21-…)
	rid      uint32 // last sub-authority of the SID
	user     bool   // SidTypeUser
}

// isSandboxAccount reports whether a is Windows Sandbox's local WDAGUtilityAccount. Every part is
// required; anything unknown fails closed.
func isSandboxAccount(a account) bool {
	return a.user && a.local && a.rid == sandboxAccountRID &&
		strings.EqualFold(a.name, sandboxAccountName) &&
		a.computer != "" && strings.EqualFold(a.domain, a.computer)
}

// liveInputGate decides whether live input may run: the account check first, then the opt-in.
func liveInputGate(a account, lookupErr error, optIn string) error {
	if lookupErr != nil {
		return fmt.Errorf("%w: %w", ErrNotSandbox, lookupErr)
	}
	if !isSandboxAccount(a) {
		return ErrNotSandbox
	}
	if optIn != "1" {
		return ErrLiveInputNotEnabled
	}
	return nil
}
