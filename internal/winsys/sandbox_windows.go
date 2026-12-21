package winsys

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// InWindowsSandbox reports whether the process runs as Windows Sandbox's account, read from the
// process token rather than the environment (USERNAME can be set by anyone).
func InWindowsSandbox() bool {
	a, err := currentAccount()
	return err == nil && isSandboxAccount(a)
}

// LiveInputAllowed returns nil only inside Windows Sandbox with LiveInputEnv=1. Anything that
// injects input, takes focus or drives another window in a test must check it first.
func LiveInputAllowed() error {
	a, err := currentAccount()
	return liveInputGate(a, err, os.Getenv(LiveInputEnv))
}

// currentAccount describes the user of the process token.
func currentAccount() (account, error) {
	// The current-process token is a pseudo-handle: nothing to close.
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return account{}, fmt.Errorf("read the process user: %w", err)
	}
	sid := tu.User.Sid
	if sid == nil || !sid.IsValid() {
		return account{}, fmt.Errorf("read the process user: invalid SID")
	}
	name, domain, use, err := sid.LookupAccount("")
	if err != nil {
		return account{}, fmt.Errorf("look up the process user: %w", err)
	}
	computer, err := computerName()
	if err != nil {
		return account{}, err
	}
	n := uint32(sid.SubAuthorityCount())
	a := account{name: name, domain: domain, computer: computer, user: use == windows.SidTypeUser}
	// A local or domain account SID is S-1-5-21-x-y-z-RID: five sub-authorities.
	if sid.IdentifierAuthority() == windows.SECURITY_NT_AUTHORITY && n == 5 &&
		sid.SubAuthority(0) == windows.SECURITY_NT_NON_UNIQUE_RID {
		a.local = true
		a.rid = sid.SubAuthority(n - 1)
	}
	return a, nil
}

func computerName() (string, error) {
	var buf [windows.MAX_COMPUTERNAME_LENGTH + 1]uint16
	n := uint32(len(buf))
	if err := windows.GetComputerName(&buf[0], &n); err != nil {
		return "", fmt.Errorf("read the computer name: %w", err)
	}
	if n >= uint32(len(buf)) {
		return "", fmt.Errorf("read the computer name: %d characters is too long", n)
	}
	return windows.UTF16ToString(buf[:n]), nil
}
