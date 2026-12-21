package winsys

import (
	"errors"
	"strings"
	"testing"
)

const testUser = "S-1-5-21-1-2-3-1001"

func allow(sid string) ace { return ace{Type: aceTypeAllowed, Mask: 0x1f01ff, SID: sid} }

func TestCheckPrivate(t *testing.T) {
	tests := []struct {
		name string
		v    securityView
		ok   bool
	}{
		{"user only", securityView{Owner: testUser, DACLPresent: true, ACEs: []ace{allow(testUser)}}, true},
		{"user SID differs only in case", securityView{Owner: strings.ToLower(testUser), DACLPresent: true, ACEs: []ace{allow(testUser)}}, true},
		{"system and administrators", securityView{Owner: sidAdministrators, DACLPresent: true,
			ACEs: []ace{allow(testUser), allow(sidLocalSystem), allow(sidAdministrators)}}, true},
		{"empty DACL", securityView{Owner: testUser, DACLPresent: true}, true},
		{"deny for everyone passes", securityView{Owner: testUser, DACLPresent: true,
			ACEs: []ace{{Type: aceTypeDenied, Mask: 0x1f01ff, SID: "S-1-1-0"}, allow(testUser)}}, true},
		{"foreign owner", securityView{Owner: "S-1-5-21-1-2-3-1002", DACLPresent: true, ACEs: []ace{allow(testUser)}}, false},
		{"no owner", securityView{DACLPresent: true, ACEs: []ace{allow(testUser)}}, false},
		{"NULL DACL", securityView{Owner: testUser}, false},
		{"everyone may read", securityView{Owner: testUser, DACLPresent: true,
			ACEs: []ace{allow(testUser), {Type: aceTypeAllowed, Mask: 0x120089, SID: "S-1-1-0"}}}, false},
		{"authenticated users", securityView{Owner: testUser, DACLPresent: true, ACEs: []ace{allow("S-1-5-11")}}, false},
		{"inherit-only grant to users", securityView{Owner: testUser, DACLPresent: true,
			ACEs: []ace{allow(testUser), {Type: aceTypeAllowed, Flags: 0x0b, Mask: 0x1f01ff, SID: "S-1-5-32-545"}}}, false},
		{"object ACE", securityView{Owner: testUser, DACLPresent: true, ACEs: []ace{allow(testUser), {Type: 0x5}}}, false},
		{"callback ACE", securityView{Owner: testUser, DACLPresent: true, ACEs: []ace{{Type: 0x9, SID: testUser}}}, false},
		{"allow ACE without SID", securityView{Owner: testUser, DACLPresent: true, ACEs: []ace{{Type: aceTypeAllowed}}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkPrivate(tt.v, testUser)
			if tt.ok && err != nil {
				t.Fatalf("checkPrivate = %v, want nil", err)
			}
			if !tt.ok && !errors.Is(err, ErrNotPrivate) {
				t.Fatalf("checkPrivate = %v, want ErrNotPrivate", err)
			}
		})
	}
	if err := checkPrivate(securityView{Owner: testUser, DACLPresent: true}, ""); !errors.Is(err, ErrNotPrivate) {
		t.Fatalf("checkPrivate with no user = %v, want ErrNotPrivate", err)
	}
}

func TestSameDACL(t *testing.T) {
	base := securityView{Owner: testUser, Protected: true, DACLPresent: true,
		ACEs: []ace{allow(testUser), {Type: aceTypeAllowed, Flags: 0x10, Mask: 0x1f01ff, SID: sidLocalSystem}}}
	clone := func(f func(*securityView)) securityView {
		v := base
		v.ACEs = append([]ace(nil), base.ACEs...)
		f(&v)
		return v
	}
	if !sameDACL(base, clone(func(v *securityView) { v.Owner = sidAdministrators })) {
		t.Fatal("owner should not matter")
	}
	if !sameDACL(base, clone(func(v *securityView) { v.ACEs[0].SID = strings.ToLower(testUser) })) {
		t.Fatal("SID case should not matter")
	}
	for name, f := range map[string]func(*securityView){
		"protection": func(v *securityView) { v.Protected = false },
		"presence":   func(v *securityView) { v.DACLPresent = false },
		"count":      func(v *securityView) { v.ACEs = v.ACEs[:1] },
		"order":      func(v *securityView) { v.ACEs[0], v.ACEs[1] = v.ACEs[1], v.ACEs[0] },
		"type":       func(v *securityView) { v.ACEs[0].Type = aceTypeDenied },
		"flags":      func(v *securityView) { v.ACEs[1].Flags = 0 },
		"mask":       func(v *securityView) { v.ACEs[0].Mask = 0x120089 },
		"sid":        func(v *securityView) { v.ACEs[0].SID = "S-1-1-0" },
	} {
		if sameDACL(base, clone(f)) {
			t.Errorf("sameDACL ignored a change of %s", name)
		}
	}
}

func TestPrivateSDDL(t *testing.T) {
	if got, want := privateSDDL(testUser, true), "O:"+testUser+"D:P(A;OICI;FA;;;"+testUser+")"; got != want {
		t.Errorf("directory SDDL = %q, want %q", got, want)
	}
	if got, want := privateSDDL(testUser, false), "O:"+testUser+"D:P(A;;FA;;;"+testUser+")"; got != want {
		t.Errorf("file SDDL = %q, want %q", got, want)
	}
}

func TestCheckName(t *testing.T) {
	good := []string{"fazai", "auth.json", "codex home", ".fazai-0123.tmp", "COM10", "LPT", "console",
		"nul2", "CONIN", "naïve", "日本語", strings.Repeat("a", 255)}
	for _, name := range good {
		if err := checkName(name); err != nil {
			t.Errorf("checkName(%q) = %v, want nil", name, err)
		}
	}
	bad := []string{"", ".", "..", "a/b", `a\b`, "a:b", "file:stream:$DATA", "C:", "a*", "a?", `a"b`, "a<b",
		"a>b", "a|b", "a\x00b", "a\nb", "a\x7fb", "trailing.", "trailing ", "\xff\xfe",
		"CON", "con", "Nul", "NUL.txt", "nul .txt", "AUX", "PRN.log", "CONIN$", "conout$",
		"COM1", "com9", "LPT0", "COM\u00b9", "lpt\u00b2.txt", "COM\u00b3", strings.Repeat("a", 256)}
	for _, name := range bad {
		if err := checkName(name); err == nil {
			t.Errorf("checkName(%q) = nil, want an error", name)
		}
		if err := CheckWindowsName(name); err == nil {
			t.Errorf("CheckWindowsName(%q) = nil, want an error", name)
		}
	}
	if err := CheckWindowsName("fazai.sock"); err != nil {
		t.Errorf("CheckWindowsName(fazai.sock) = %v", err)
	}
}

func TestCheckPathElems(t *testing.T) {
	for _, rest := range []string{`\`, `\Users\me\AppData\Local`, `\a b\c.d`} {
		if err := checkPathElems(rest); err != nil {
			t.Errorf("checkPathElems(%q) = %v", rest, err)
		}
	}
	for _, rest := range []string{`\a\NUL`, `\a:stream`, `\a\b.`, `\COM1\x`, `\a\..`} {
		if err := checkPathElems(rest); err == nil {
			t.Errorf("checkPathElems(%q) = nil, want an error", rest)
		}
	}
}

func TestIsDriveLetter(t *testing.T) {
	for _, c := range []byte("azAZ") {
		if !isDriveLetter(c) {
			t.Errorf("isDriveLetter(%q) = false", c)
		}
	}
	for _, c := range []byte("09:\\@[`{") {
		if isDriveLetter(c) {
			t.Errorf("isDriveLetter(%q) = true", c)
		}
	}
}

func TestCheckACESID(t *testing.T) {
	tests := []struct {
		size    uintptr
		subs    uint8
		counted bool
		ok      bool
	}{
		{15, 0, false, false},
		{16, 0, false, true},
		{16, 0, true, true},
		{16, 1, true, false},
		{20, 1, true, true},
		{36, 5, true, true},
		{35, 5, true, false},
		{76, 15, true, true},
		{1 << 16, 16, true, false},
		{0, 0, false, false},
	}
	for _, tt := range tests {
		err := checkACESID(tt.size, tt.subs, tt.counted)
		if (err == nil) != tt.ok {
			t.Errorf("checkACESID(%d, %d, %v) = %v, want ok=%v", tt.size, tt.subs, tt.counted, err, tt.ok)
		}
	}
}
