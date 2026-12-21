package winsys

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// ErrNotPrivate reports an object whose owner or DACL would let someone other than the current
// user (or the system itself) read or change it.
var ErrNotPrivate = errors.New("not private to the current user")

// ErrReparse reports a symlink, junction or other reparse point where a plain file or directory
// was required. fazai never traverses one inside a private tree.
var ErrReparse = errors.New("is a reparse point")

// Well-known SIDs a private object may also grant: the system account and the local
// Administrators group can take any file regardless of its DACL, so granting them adds no reach.
const (
	sidLocalSystem    = "S-1-5-18"
	sidAdministrators = "S-1-5-32-544"
)

// ACE types from winnt.h, kept here so the policy is testable on every platform.
const (
	aceTypeAllowed = 0x0
	aceTypeDenied  = 0x1
)

// Layout of ACCESS_ALLOWED_ACE and ACCESS_DENIED_ACE (winnt.h): a 4-byte header and a 4-byte
// mask, then the SID: 1-byte revision, 1-byte sub-authority count, 6-byte authority and 4 bytes
// per sub-authority, at most 15 of them.
const (
	aceSIDOffset       = 8
	sidHeaderSize      = 8
	sidMaxSubAuthority = 15
)

// ace is one decoded DACL entry. SID is in string form so the policy is pure.
type ace struct {
	Type  uint8
	Flags uint8
	Mask  uint32
	SID   string
}

// securityView is the part of a security descriptor the private policy judges.
type securityView struct {
	Owner       string
	Protected   bool // SE_DACL_PROTECTED: no ACE flows in from the parent
	DACLPresent bool // false means a NULL DACL: everyone has full access
	ACEs        []ace
}

// checkPrivate fails closed: the owner must be the user or a system principal, and every allow
// ACE (inherit-only ones included, since they reach future children) must name one of them.
// Deny ACEs only narrow access and pass. Any other ACE type (object, callback, conditional) is
// rejected rather than interpreted.
func checkPrivate(v securityView, user string) error {
	if user == "" {
		return fmt.Errorf("no current user SID: %w", ErrNotPrivate)
	}
	if !trustedSID(v.Owner, user) {
		return fmt.Errorf("owned by %s: %w", v.Owner, ErrNotPrivate)
	}
	if !v.DACLPresent {
		return fmt.Errorf("has no DACL: %w", ErrNotPrivate)
	}
	for i, e := range v.ACEs {
		switch e.Type {
		case aceTypeDenied:
		case aceTypeAllowed:
			if !trustedSID(e.SID, user) {
				return fmt.Errorf("ACE %d grants access to %s: %w", i, e.SID, ErrNotPrivate)
			}
		default:
			return fmt.Errorf("ACE %d has unsupported type %#x: %w", i, e.Type, ErrNotPrivate)
		}
	}
	return nil
}

// sameDACL compares protection and the ordered ACEs. Owner is ignored: a replacement is owned
// by whoever writes it.
func sameDACL(a, b securityView) bool {
	if a.Protected != b.Protected || a.DACLPresent != b.DACLPresent || len(a.ACEs) != len(b.ACEs) {
		return false
	}
	for i := range a.ACEs {
		x, y := a.ACEs[i], b.ACEs[i]
		if x.Type != y.Type || x.Flags != y.Flags || x.Mask != y.Mask || !strings.EqualFold(x.SID, y.SID) {
			return false
		}
	}
	return true
}

func trustedSID(sid, user string) bool {
	return sid != "" && (strings.EqualFold(sid, user) || sid == sidLocalSystem || sid == sidAdministrators)
}

// privateSDDL is the security descriptor fazai gives every object it creates: owned by the user,
// a protected DACL (no ACE inherited from the parent) with one full-access ACE for the user.
// Directories mark the ACE object- and container-inheritable so whatever a child process writes
// inside stays private too.
func privateSDDL(user string, dir bool) string {
	inherit := ""
	if dir {
		inherit = "OICI"
	}
	return "O:" + user + "D:P(A;" + inherit + ";FA;;;" + user + ")"
}

// checkACESID bounds an ACE's SID by the ACE's own size before it is read. Without counted it
// checks that the SID header fits; with it, that all subAuthorities do too.
func checkACESID(aceSize uintptr, subAuthorities uint8, counted bool) error {
	need := uintptr(aceSIDOffset + sidHeaderSize)
	if aceSize < need {
		return fmt.Errorf("is %d bytes, too short for a SID", aceSize)
	}
	if !counted {
		return nil
	}
	if subAuthorities > sidMaxSubAuthority {
		return fmt.Errorf("SID has %d sub-authorities, more than %d", subAuthorities, sidMaxSubAuthority)
	}
	if need += 4 * uintptr(subAuthorities); aceSize < need {
		return fmt.Errorf("is %d bytes, too short for its %d-byte SID", aceSize, need-aceSIDOffset)
	}
	return nil
}

func isDriveLetter(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// checkPathElems applies checkName to every element of the part of a cleaned absolute path after
// its volume, such as \a\b.
func checkPathElems(rest string) error {
	for _, name := range strings.Split(rest, `\`) {
		if name == "" {
			continue // the leading separator, or a bare volume root
		}
		if err := checkName(name); err != nil {
			return err
		}
	}
	return nil
}

// CheckWindowsName applies checkName for callers that name a path element winsys never sees,
// such as the leaf of a socket path inside a private directory. It is pure, so it is usable and
// testable on every platform.
func CheckWindowsName(name string) error { return checkName(name) }

// checkName accepts one plain path element that Win32 and NT resolve the same way: valid UTF-8,
// no separators, stream or drive colons, wildcards, dot elements, trailing dots or spaces (Win32
// strips them), control characters or DOS device names (including COM and LPT with a
// superscript digit, which Win32 also maps to devices).
func checkName(name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("invalid path element %q", name)
	}
	if !utf8.ValidString(name) {
		return fmt.Errorf("path element %q is not valid UTF-8", name)
	}
	if len(name) > 255 {
		return fmt.Errorf("path element is %d bytes long, more than 255", len(name))
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`<>:"/\|?*`, r) {
			return fmt.Errorf("invalid character %q in path element %q", r, name)
		}
	}
	if last := name[len(name)-1]; last == '.' || last == ' ' {
		return fmt.Errorf("path element %q ends in a dot or space", name)
	}
	if isDeviceName(name) {
		return fmt.Errorf("path element %q is a device name", name)
	}
	return nil
}

// isDeviceName matches the names Win32 maps to devices in any directory: the base name before
// the first dot, trailing spaces ignored, case-insensitively.
func isDeviceName(name string) bool {
	base := strings.ToUpper(name)
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	base = strings.TrimRight(base, " ")
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	for _, prefix := range []string{"COM", "LPT"} {
		digit, ok := strings.CutPrefix(base, prefix)
		if !ok {
			continue
		}
		switch digit {
		case "0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "\u00b9", "\u00b2", "\u00b3":
			return true
		}
	}
	return false
}
