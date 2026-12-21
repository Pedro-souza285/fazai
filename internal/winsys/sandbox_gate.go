package winsys

import (
	"errors"
	"fmt"
	"strings"
)

// LiveInputEnv must be "1" for a test to inject input, focus windows or drive controls, and then
// only inside Windows Sandbox or a marked disposable test VM. Both conditions are required: the
// opt-in alone never reaches the user's own desktop, and the environment alone never runs live
// tests by accident.
const LiveInputEnv = "FAZAI_LIVE_WIN32_INPUT"

// DisposableVMMarker is the file an administrator creates on a throwaway test VM to allow live
// input there. The path is literal: %ProgramData% is never consulted, since anyone can set it.
const DisposableVMMarker = `C:\ProgramData\fazai-disposable-test-vm`

// sandboxAccountName and sandboxAccountRID identify Windows Sandbox's only account. The RID is
// DOMAIN_USER_RID_WDAG_ACCOUNT (ntsecapi.h): another local account renamed to that name has another
// RID, and a domain account of that name lives in another domain. A host with the Sandbox feature
// also has a disabled WDAGUtilityAccount nobody logs on with; LiveInputEnv covers the rest.
const (
	sandboxAccountName = "WDAGUtilityAccount"
	sandboxAccountRID  = 504
)

// Win32 values the marker check compares against (winbase.h, winnt.h), spelled out so the pure
// gate builds and runs on every platform.
const (
	fileTypeDisk           = 0x0001 // FILE_TYPE_DISK
	fileAttributeDirectory = 0x0010 // FILE_ATTRIBUTE_DIRECTORY
	fileAttributeReparse   = 0x0400 // FILE_ATTRIBUTE_REPARSE_POINT
)

var (
	// ErrNotSandbox means the process runs neither as Windows Sandbox's account nor on a VM with a
	// verified DisposableVMMarker.
	ErrNotSandbox = errors.New("not running inside Windows Sandbox or a marked disposable VM")
	// ErrLiveInputNotEnabled means the live-input opt-in is missing.
	ErrLiveInputNotEnabled = fmt.Errorf("live input tests are disabled; set %s=1 inside Windows Sandbox or a marked disposable VM", LiveInputEnv)
	// errBadMarker means DisposableVMMarker exists but is not the plain file an administrator made.
	errBadMarker = errors.New("disposable VM marker is not trusted")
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

// markerFacts is what one handle to the marker, opened without following links, says about it.
type markerFacts struct {
	finalPath string // GetFinalPathNameByHandle, normalized, DOS volume name
	fileType  uint32 // GetFileType
	attrs     uint32 // BY_HANDLE_FILE_INFORMATION.FileAttributes
	links     uint32 // BY_HANDLE_FILE_INFORMATION.NumberOfLinks
	owner     string // owner SID as a string, from GetSecurityInfo on the same handle
}

// evidence is everything the live-input gate decides on, gathered by the platform code. markerErr
// is set when the marker could not be read. When the account is the Sandbox's the marker is not
// read and both marker fields stay zero.
type evidence struct {
	account    account
	accountErr error
	marker     markerFacts
	markerErr  error
}

// isSandboxAccount reports whether a is Windows Sandbox's local WDAGUtilityAccount. Every part is
// required; anything unknown fails closed.
func isSandboxAccount(a account) bool {
	return a.user && a.local && a.rid == sandboxAccountRID &&
		strings.EqualFold(a.name, sandboxAccountName) &&
		a.computer != "" && strings.EqualFold(a.domain, a.computer)
}

// checkMarker accepts m only as the marker file itself: reached at its literal path with no
// junction or link on the way, a single-link regular file on disk, owned by SYSTEM or
// Administrators (sidLocalSystem, sidAdministrators in private.go). Any user can create files in
// C:\ProgramData but owns what they create; only SYSTEM or an elevated administrator yields these
// owners. The single link rules out a hard link to some other system-owned file.
func checkMarker(m markerFacts) error {
	switch {
	case !strings.EqualFold(m.finalPath, `\\?\`+DisposableVMMarker):
		return fmt.Errorf("%w: resolves to %q", errBadMarker, m.finalPath)
	case m.fileType != fileTypeDisk:
		return fmt.Errorf("%w: not a file on disk", errBadMarker)
	case m.attrs&fileAttributeReparse != 0:
		return fmt.Errorf("%w: %w", errBadMarker, ErrReparse)
	case m.attrs&fileAttributeDirectory != 0:
		return fmt.Errorf("%w: is a directory", errBadMarker)
	case m.links != 1:
		return fmt.Errorf("%w: has %d links", errBadMarker, m.links)
	case m.owner != sidLocalSystem && m.owner != sidAdministrators:
		return fmt.Errorf("%w: owned by %q", errBadMarker, m.owner)
	}
	return nil
}

// environmentGate returns nil when the process may drive a desktop at all: Windows Sandbox's
// account, or a verified marker. Each is checked on its own; a failure of one never weakens the
// other, and every error fails closed.
func environmentGate(e evidence) error {
	if e.accountErr == nil && isSandboxAccount(e.account) {
		return nil
	}
	markerErr := e.markerErr
	if markerErr == nil {
		markerErr = checkMarker(e.marker)
		if markerErr == nil {
			return nil
		}
	}
	if e.accountErr != nil {
		return fmt.Errorf("%w: %w; marker: %w", ErrNotSandbox, e.accountErr, markerErr)
	}
	return fmt.Errorf("%w: marker: %w", ErrNotSandbox, markerErr)
}

// liveInputGate decides whether live input may run: the opt-in first, so nothing is read from
// the system when it is off, then the environment.
func liveInputGate(optIn string, e evidence) error {
	if optIn != "1" {
		return ErrLiveInputNotEnabled
	}
	return environmentGate(e)
}
