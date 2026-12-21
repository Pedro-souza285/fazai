package winsys

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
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

// liveEnvironment reports whether this machine may take live input with the opt-in on: the
// Sandbox account or a verified marker. Negative tests skip there instead of proving nothing.
func liveEnvironment(t *testing.T) bool {
	t.Helper()
	return environmentGate(gatherEvidence()) == nil
}

// TestLiveInputNeedsSandbox is the negative guard on ordinary Windows hosts and CI: the opt-in
// alone never allows live input. It calls only the gate, never anything that injects input.
func TestLiveInputNeedsSandbox(t *testing.T) {
	if liveEnvironment(t) {
		t.Skip("running inside Windows Sandbox or a marked disposable VM")
	}
	t.Setenv(LiveInputEnv, "1")
	if err := LiveInputAllowed(); !errors.Is(err, ErrNotSandbox) {
		t.Fatalf("got %v, want ErrNotSandbox", err)
	}
	// Neither USERNAME nor ProgramData is evidence: the token and the literal marker path decide.
	t.Setenv("USERNAME", "WDAGUtilityAccount")
	t.Setenv("ProgramData", t.TempDir())
	if InWindowsSandbox() {
		t.Fatal("USERNAME made the host look like the Sandbox")
	}
	if err := LiveInputAllowed(); !errors.Is(err, ErrNotSandbox) {
		t.Fatalf("got %v, want ErrNotSandbox", err)
	}
}

func TestLiveInputNeedsOptIn(t *testing.T) {
	for _, v := range []string{"", "0", "true"} {
		t.Setenv(LiveInputEnv, v)
		if err := LiveInputAllowed(); !errors.Is(err, ErrLiveInputNotEnabled) {
			t.Fatalf("opt-in %q: got %v, want ErrLiveInputNotEnabled", v, err)
		}
	}
}

// The fixtures below live in a temp dir, so the final-path check refuses them all; what is
// tested is that readMarker reports each kind truthfully from its one handle.

func TestReadMarkerRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "marker")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := readMarker(path)
	if err != nil {
		t.Fatal(err)
	}
	if m.fileType != fileTypeDisk || m.attrs&(fileAttributeDirectory|fileAttributeReparse) != 0 || m.links != 1 {
		t.Fatalf("facts %+v", m)
	}
	if !strings.HasPrefix(m.finalPath, `\\?\`) || !strings.EqualFold(filepath.Base(m.finalPath), "marker") {
		t.Fatalf("final path %q", m.finalPath)
	}
	user, err := currentUserString()
	if err != nil {
		t.Fatal(err)
	}
	// An elevated administrator's new files are owned by Administrators, others by the user.
	if m.owner != user && m.owner != sidAdministrators {
		t.Fatalf("owner %q, want %q or Administrators", m.owner, user)
	}
	if err := checkMarker(m); !errors.Is(err, errBadMarker) {
		t.Fatalf("a temp file was accepted as the marker: %v", err)
	}
}

func TestReadMarkerDirectory(t *testing.T) {
	m, err := readMarker(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if m.attrs&fileAttributeDirectory == 0 {
		t.Fatalf("directory attrs %#x", m.attrs)
	}
	if err := checkMarker(m); !errors.Is(err, errBadMarker) {
		t.Fatalf("a directory was accepted: %v", err)
	}
}

func TestReadMarkerHardLink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "marker")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, filepath.Join(dir, "other")); err != nil {
		t.Skipf("hard link: %v", err)
	}
	m, err := readMarker(path)
	if err != nil {
		t.Fatal(err)
	}
	if m.links != 2 {
		t.Fatalf("links %d, want 2", m.links)
	}
}

func TestReadMarkerSymlinkNotFollowed(t *testing.T) {
	// The marker name itself is a link: readMarker must describe the link, never its target.
	assertLinkSeen := func(t *testing.T, linkPath string) {
		t.Helper()
		m, err := readMarker(linkPath)
		if err != nil {
			t.Fatal(err)
		}
		if m.attrs&fileAttributeReparse == 0 || !strings.EqualFold(filepath.Base(m.finalPath), "marker") {
			t.Errorf("the link was followed: %+v", m)
		}
		if err := checkMarker(m); !errors.Is(err, errBadMarker) {
			t.Errorf("a link was accepted: %v", err)
		}
	}
	t.Run("file symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "target")
		if err := os.WriteFile(target, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(dir, "marker")
		symlink(t, linkPath, target)
		assertLinkSeen(t, linkPath)
		assertEntries(t, dir, "marker", "target")
	})
	t.Run("junction", func(t *testing.T) {
		target := t.TempDir()
		seedTarget(t, target)
		linkPath := filepath.Join(t.TempDir(), "marker")
		junction(t, linkPath, target)
		assertLinkSeen(t, linkPath)
		assertTargetIntact(t, target)
	})
	// A junction before the last element is followed by the open; the final path then names
	// the real directory, which is what checkMarker compares with the literal marker path.
	t.Run("intermediate junction", func(t *testing.T) {
		realDir := t.TempDir()
		marker := filepath.Join(realDir, "marker")
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		linkDir := filepath.Join(t.TempDir(), "j")
		junction(t, linkDir, realDir)
		viaLink, err := readMarker(filepath.Join(linkDir, "marker"))
		if err != nil {
			t.Fatal(err)
		}
		direct, err := readMarker(marker)
		if err != nil {
			t.Fatal(err)
		}
		if viaLink.attrs&fileAttributeReparse != 0 {
			t.Errorf("the marker itself reads as a reparse point: %+v", viaLink)
		}
		if !strings.EqualFold(viaLink.finalPath, direct.finalPath) {
			t.Errorf("final path through the junction %q, want the real path %q", viaLink.finalPath, direct.finalPath)
		}
		if strings.EqualFold(filepath.Base(filepath.Dir(viaLink.finalPath)), "j") {
			t.Errorf("final path %q kept the junction's name", viaLink.finalPath)
		}
		if err := checkMarker(viaLink); !errors.Is(err, errBadMarker) {
			t.Errorf("a marker reached through a junction was accepted: %v", err)
		}
		assertEntries(t, realDir, "marker")
	})
}

func TestReadMarkerMissing(t *testing.T) {
	_, err := readMarker(filepath.Join(t.TempDir(), "absent"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("got %v, want not-exist", err)
	}
}
