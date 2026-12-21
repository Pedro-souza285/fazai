package ipc

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckWindowsSocketPath(t *testing.T) {
	long := `C:\` + strings.Repeat("a", maxSocketPath-len(`C:\`)-len(`\s`)) + `\s`
	for _, tc := range []struct {
		name, path, want, err string
	}{
		{"plain", `C:\Users\me\AppData\Local\fazai\run\fazai.sock`, `C:\Users\me\AppData\Local\fazai\run\fazai.sock`, ""},
		{"forward slashes", `c:/tmp/fz/fazai.sock`, `c:\tmp\fz\fazai.sock`, ""},
		{"longest", long, long, ""},
		{"one over", long + "x", "", "FAZAI_SOCKET"},
		// Bytes count, not runes: a 58-rune path of 111 bytes is too long.
		{"utf8 over", `C:\` + strings.Repeat("é", 53) + `\s`, "", "111 bytes"},
		{"empty", "", "", "absolute"},
		{"relative", `fazai\run\fazai.sock`, "", "absolute"},
		{"drive relative", `C:fazai\fazai.sock`, "", "absolute"},
		{"rooted no drive", `\fazai\fazai.sock`, "", "absolute"},
		{"unc", `\\server\share\fazai.sock`, "", "absolute"},
		{"device namespace", `\\?\C:\fz\fazai.sock`, "", "absolute"},
		{"dot device", `\\.\pipe\fazai`, "", "absolute"},
		{"drive root", `C:\fazai.sock`, "", "drive root"},
		{"bare drive", `C:\`, "", "drive root"},
		{"stream", `C:\fz\fazai.sock:evil`, "", "invalid character"},
		{"stream on dir", `C:\fz:x\fazai.sock`, "", "invalid character"},
		{"reserved leaf", `C:\fz\NUL`, "", "device name"},
		{"reserved with extension", `C:\fz\com1.sock`, "", "device name"},
		{"reserved superscript", "C:\\fz\\LPT\u00b9", "", "device name"},
		{"reserved dir", `C:\con\fazai.sock`, "", "device name"},
		{"conin", `C:\fz\CONIN$`, "", "device name"},
		{"trailing dot", `C:\fz\fazai.sock.`, "", "dot or space"},
		{"trailing space", `C:\fz \fazai.sock`, "", "dot or space"},
		{"dot dot", `C:\fz\..\fazai.sock`, "", "invalid path element"},
		{"dot", `C:\fz\.\fazai.sock`, "", "invalid path element"},
		{"double separator", `C:\fz\\fazai.sock`, "", "invalid path element"},
		{"trailing separator", `C:\fz\fazai.sock\`, "", "invalid path element"},
		{"wildcard", `C:\fz\fa*.sock`, "", "invalid character"},
		{"nul byte", "C:\\fz\\a\x00b", "", "invalid character"},
		{"invalid utf8", "C:\\fz\\\xff", "", "UTF-8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := checkWindowsSocketPath(tc.path)
			if tc.err == "" {
				if err != nil || got != tc.want {
					t.Fatalf("got %q %v, want %q", got, err, tc.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("got %q %v, want an error with %q", got, err, tc.err)
			}
		})
	}
}

func TestDecodePeerPID(t *testing.T) {
	ok := []byte{0x34, 0x12, 0, 0}
	if pid, err := decodePeerPID(ok, 4, nil); err != nil || pid != 0x1234 {
		t.Fatalf("got %d %v", pid, err)
	}
	if pid, err := decodePeerPID([]byte{0xff, 0xff, 0xff, 0xff}, 4, nil); err != nil || pid != 0xffffffff {
		t.Fatalf("high pid: %d %v", pid, err)
	}
	ioErr := errors.New("WSAEOPNOTSUPP")
	for _, tc := range []struct {
		name string
		out  []byte
		n    uint32
		err  error
	}{
		{"ioctl error", ok, 4, ioErr},
		{"nothing written", ok, 0, nil},
		{"short reply", ok, 2, nil},
		{"long reply", ok, 8, nil},
		{"short buffer", ok[:3], 4, nil},
		{"long buffer", append(ok[:4:4], 0), 4, nil},
		{"pid zero", []byte{0, 0, 0, 0}, 4, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if pid, err := decodePeerPID(tc.out, tc.n, tc.err); err == nil || pid != 0 {
				t.Fatalf("must fail closed: %d %v", pid, err)
			}
		})
	}
	if _, err := decodePeerPID(ok, 4, ioErr); !errors.Is(err, ioErr) {
		t.Fatalf("ioctl error not wrapped: %v", err)
	}
}

func TestMatchPeer(t *testing.T) {
	const me = "S-1-5-21-1-2-3-1001"
	const accepted = uint64(134_000_000_000_000_000) // a FILETIME in 2025
	self := func() (string, error) { return me, nil }
	peer := func(sid string, created uint64, err error) func(uint32) (peerIdentity, error) {
		return func(pid uint32) (peerIdentity, error) {
			if pid != 42 {
				t.Errorf("looked up pid %d", pid)
			}
			return peerIdentity{sid: sid, created: created}, err
		}
	}
	before := accepted - 10_000_000
	if err := matchPeer(42, accepted, self, peer(me, before, nil)); err != nil {
		t.Fatalf("same user refused: %v", err)
	}
	if err := matchPeer(42, accepted, self, peer(me, accepted, nil)); err != nil {
		t.Fatalf("created in the accept's own tick refused: %v", err)
	}
	lookupErr := errors.New("access denied")
	for _, tc := range []struct {
		name     string
		accepted uint64
		self     func() (string, error)
		lookup   func(uint32) (peerIdentity, error)
		want     string
	}{
		{"other user", accepted, self, peer("S-1-5-21-1-2-3-1002", before, nil), "another user"},
		{"prefix of ours", accepted, self, peer("S-1-5-21-1-2-3-100", before, nil), "another user"},
		{"system", accepted, self, peer("S-1-5-18", before, nil), "another user"},
		{"lookup error", accepted, self, peer(me, before, lookupErr), "access denied"},
		{"empty peer SID", accepted, self, peer("", before, nil), "no user SID"},
		{"no creation time", accepted, self, peer(me, 0, nil), "started after"},
		{"pid reused one tick later", accepted, self, peer(me, accepted+1, nil), "started after"},
		{"no accept time", 0, self, peer(me, before, nil), "started after"},
		{"own SID error", accepted, func() (string, error) { return "", errors.New("no token") }, peer(me, before, nil), "no token"},
		{"own SID empty", accepted, func() (string, error) { return "", nil }, peer("", before, nil), "empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := matchPeer(42, tc.accepted, tc.self, tc.lookup)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want a refusal with %q", err, tc.want)
			}
		})
	}
}
