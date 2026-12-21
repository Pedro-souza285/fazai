package winsys

import (
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// InWindowsSandbox reports whether the process runs as Windows Sandbox's account, read from the
// process token rather than the environment (USERNAME can be set by anyone). A disposable VM
// marker does not make this true.
func InWindowsSandbox() bool {
	a, err := currentAccount()
	return err == nil && isSandboxAccount(a)
}

// LiveInputAllowed returns nil only with LiveInputEnv=1 inside Windows Sandbox or on a VM with a
// verified DisposableVMMarker. Anything that injects input, takes focus or drives another window
// in a test must check it first. With the opt-in off it reads nothing from the system.
func LiveInputAllowed() error {
	optIn := os.Getenv(LiveInputEnv)
	if optIn != "1" {
		return liveInputGate(optIn, evidence{})
	}
	return liveInputGate(optIn, gatherEvidence())
}

// gatherEvidence reads the token and, only when the token is not the Sandbox's, the marker.
func gatherEvidence() evidence {
	var e evidence
	e.account, e.accountErr = currentAccount()
	if e.accountErr == nil && isSandboxAccount(e.account) {
		return e
	}
	e.marker, e.markerErr = readMarker(DisposableVMMarker)
	return e
}

// readMarker describes path through one handle that does not follow a final reparse point, so
// type, links, resolved path and owner all describe the same object. Intermediate junctions show
// in the final path, which checkMarker compares with the literal one.
func readMarker(path string) (markerFacts, error) {
	// Share read only: nobody can rewrite, rename or delete the marker while it is being judged.
	h, err := openAny(path, windows.READ_CONTROL|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ)
	if err != nil {
		return markerFacts{}, fmt.Errorf("open the marker: %w", err)
	}
	defer windows.CloseHandle(h)

	var m markerFacts
	if m.fileType, err = windows.GetFileType(h); err != nil {
		return markerFacts{}, fmt.Errorf("marker file type: %w", err)
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return markerFacts{}, fmt.Errorf("marker file information: %w", err)
	}
	m.attrs, m.links = info.FileAttributes, info.NumberOfLinks
	if m.finalPath, err = finalPath(h); err != nil {
		return markerFacts{}, err
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return markerFacts{}, fmt.Errorf("marker security: %w", err)
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return markerFacts{}, fmt.Errorf("marker owner: %w", err)
	}
	if owner == nil || !owner.IsValid() {
		return markerFacts{}, fmt.Errorf("marker owner: invalid SID")
	}
	m.owner = owner.String()
	return m, nil
}

// GetFinalPathNameByHandle flags (fileapi.h); x/sys/windows does not name them.
const (
	fileNameNormalized = 0x0 // FILE_NAME_NORMALIZED
	volumeNameDOS      = 0x0 // VOLUME_NAME_DOS
)

// maxFinalPath is the longest path Windows returns, in UTF-16 units with the terminator.
const maxFinalPath = 32768

// finalPath returns the normalized DOS path of an open handle (\\?\C:\…).
func finalPath(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_PATH+1)
	for range 2 {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)),
			fileNameNormalized|volumeNameDOS)
		if err != nil {
			return "", fmt.Errorf("marker final path: %w", err)
		}
		// On success n excludes the terminator; when the buffer is short it is the size needed,
		// terminator included. Bound it before it becomes an int or an allocation.
		if n >= maxFinalPath {
			return "", fmt.Errorf("marker final path: %d characters is too long", n)
		}
		if n < uint32(len(buf)) {
			return windows.UTF16ToString(buf[:n]), nil
		}
		buf = make([]uint16, n+1)
	}
	return "", fmt.Errorf("marker final path: the path keeps growing")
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
