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

// pidCall is what one fake SIO_AF_UNIX_GETPEERPID call does: write bytes into the buffer at
// offset at (nil writes nothing), report count n, and return err.
type pidCall struct {
	write []byte
	at    int
	n     uint32
	err   error
}

func fakePIDReads(t *testing.T, calls ...pidCall) (func(*[4]byte, *uint32) error, *int) {
	made := 0
	return func(out *[4]byte, n *uint32) error {
		if made >= len(calls) {
			made++
			t.Errorf("unexpected call %d", made)
			return errors.New("unexpected call")
		}
		c := calls[made]
		made++
		copy(out[c.at:], c.write)
		*n = c.n
		return c.err
	}, &made
}

// Windows Server 2025 answers SIO_AF_UNIX_GETPEERPID with success, the pid in the buffer and a
// byte count of 0. Only bytes proven written may be trusted: two calls over complementary
// sentinels must agree.
func TestReadPeerPID(t *testing.T) {
	pid := []byte{0x34, 0x12, 0, 0}
	other := []byte{0x35, 0x12, 0, 0}
	mixed := []byte{0xff, 0x00, 0xff, 0x00} // bytes equal to either sentinel still prove written
	ioErr := errors.New("WSAEOPNOTSUPP")
	for _, tc := range []struct {
		name  string
		calls []pidCall
		want  uint32
	}{
		{"count 0 full write", []pidCall{{write: pid}, {write: pid}}, 0x1234},
		{"count 4", []pidCall{{write: pid, n: 4}, {write: pid, n: 4}}, 0x1234},
		{"counts 0 then 4", []pidCall{{write: pid}, {write: pid, n: 4}}, 0x1234},
		{"sentinel valued bytes", []pidCall{{write: mixed}, {write: mixed}}, 0x00ff00ff},
		{"no write", []pidCall{{}, {}}, 0},
		{"no write count 4", []pidCall{{n: 4}, {n: 4}}, 0},
		{"low half written", []pidCall{{write: pid[:2]}, {write: pid[:2]}}, 0},
		{"high half written", []pidCall{{write: pid[2:], at: 2}, {write: pid[2:], at: 2}}, 0},
		{"three bytes written", []pidCall{{write: pid[:3], n: 4}, {write: pid[:3], n: 4}}, 0},
		{"partial count", []pidCall{{write: pid, n: 2}, {write: pid, n: 2}}, 0},
		{"long count", []pidCall{{write: pid, n: 8}, {write: pid, n: 8}}, 0},
		{"second count partial", []pidCall{{write: pid}, {write: pid, n: 3}}, 0},
		// The second fill is the complement of the first reply, so a second call that writes
		// only the high zero bytes, or only the low half, leaves bytes that cannot match.
		{"second writes only high zeros", []pidCall{{write: pid}, {write: pid[2:], at: 2}}, 0},
		{"second writes only low half", []pidCall{{write: pid}, {write: pid[:2]}}, 0},
		{"second writes nothing", []pidCall{{write: pid}, {}}, 0},
		{"pids differ", []pidCall{{write: pid}, {write: other}}, 0},
		{"pids differ count 4", []pidCall{{write: pid, n: 4}, {write: other, n: 4}}, 0},
		{"first call fails", []pidCall{{write: pid, err: ioErr}, {write: pid}}, 0},
		{"second call fails", []pidCall{{write: pid}, {write: pid, err: ioErr}}, 0},
		{"pid zero", []pidCall{{write: []byte{0, 0, 0, 0}}, {write: []byte{0, 0, 0, 0}}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read, made := fakePIDReads(t, tc.calls...)
			got, err := readPeerPID(read)
			if tc.want != 0 {
				if err != nil || got != tc.want {
					t.Fatalf("got %#x %v, want %#x", got, err, tc.want)
				}
				if *made != 2 {
					t.Fatalf("%d calls, want 2", *made)
				}
				return
			}
			if err == nil || got != 0 {
				t.Fatalf("must fail closed: %#x %v", got, err)
			}
		})
	}
	read, _ := fakePIDReads(t, pidCall{write: pid, err: ioErr}, pidCall{write: pid})
	if _, err := readPeerPID(read); !errors.Is(err, ioErr) {
		t.Fatalf("ioctl error not wrapped: %v", err)
	}
}
