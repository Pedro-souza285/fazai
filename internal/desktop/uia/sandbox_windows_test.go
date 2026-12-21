package uia

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/win32"
	"github.com/nathabonfim59/fazai/internal/winsys/wintest"
)

// requireDPI makes the test process per-monitor DPI aware before any window opens, so UI
// Automation bounds and the window's own rectangles share one pixel space.
func requireDPI(t *testing.T) {
	t.Helper()
	if err := win32.EnableDPIAwareness(); err != nil {
		t.Fatalf("enable DPI awareness: %v", err)
	}
}

func find(t *testing.T, s desktop.A11ySnapshot, role, name string) desktop.A11yNode {
	t.Helper()
	for _, n := range s.Nodes {
		if n.Role == role && (name == "" || n.Name == name) {
			return n
		}
	}
	t.Fatalf("no %s %q in the snapshot: %+v", role, name, s.Nodes)
	return desktop.A11yNode{}
}

// TestSandboxActions reads fazai's own test window through UI Automation and acts on standard
// Win32 controls: invoke a button, set an edit's text, toggle a check box, focus, and refuse a
// stale snapshot. It drives controls, so it runs only inside Windows Sandbox with the opt-in.
func TestSandboxActions(t *testing.T) {
	wintest.RequireLiveInput(t)
	requireDPI(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	w, err := wintest.Open("fazai uia test", 150, 150, 600, 400,
		wintest.Child{Class: "BUTTON", Text: "Press me", ID: 101, Style: wintest.BSPushButton, X: 20, Y: 20, W: 140, H: 32},
		wintest.Child{Class: "EDIT", Text: "", ID: 102, Style: wintest.ESAutoHScroll | 0x00800000, X: 20, Y: 70, W: 300, H: 28},
		wintest.Child{Class: "BUTTON", Text: "Wrap lines", ID: 103, Style: wintest.BSAutoCheckBox, X: 20, Y: 120, W: 200, H: 28},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Error(err)
		}
	})

	b := New(Config{Windows: win32.NewWindows(nil)})
	t.Cleanup(func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	})
	// The window shows asynchronously: retry until its controls are in the tree.
	var snap desktop.A11ySnapshot
	for deadline := time.Now().Add(5 * time.Second); ; {
		snap, err = b.Snapshot(ctx, desktop.A11yQuery{PID: os.Getpid()})
		if err == nil && len(snap.Nodes) >= 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("snapshot %+v: %v", snap, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if snap.Window != "fazai uia test" || snap.PID != os.Getpid() {
		t.Errorf("window %q pid %d", snap.Window, snap.PID)
	}
	btn := find(t, snap, "push button", "Press me")
	edit := find(t, snap, "entry", "")
	box := find(t, snap, "check box", "Wrap lines")

	// Bounds are screen pixels inside the window.
	bx, by, _, _, err := wintest.Rect(w.Children[101])
	if err != nil {
		t.Fatal(err)
	}
	if int(btn.Bounds.X) != bx || int(btn.Bounds.Y) != by {
		t.Errorf("button bounds %+v, the control is at (%d,%d)", btn.Bounds, bx, by)
	}

	w.Drain()
	if err := b.Do(ctx, snap.ID, btn.Ref, "click"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Wait(3*time.Second, func(e wintest.Event) bool {
		return e.Msg == wintest.WMCommand && e.WParam&0xffff == 101 && e.WParam>>16 == 0 // BN_CLICKED
	}); err != nil {
		t.Errorf("button click: %v", err)
	}

	if err := b.SetText(ctx, snap.ID, edit.Ref, "olá mundo"); err != nil {
		t.Fatal(err)
	}
	if got := wintest.Text(w.Children[102]); got != "olá mundo" {
		t.Errorf("edit text %q", got)
	}

	if err := b.Do(ctx, snap.ID, box.Ref, "toggle"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Second); !wintest.Checked(w.Children[103]); {
		if time.Now().After(deadline) {
			t.Fatal("check box is not checked after toggle")
		}
		time.Sleep(20 * time.Millisecond)
	}

	if err := b.Do(ctx, snap.ID, edit.Ref, "focus"); err != nil {
		t.Fatal(err)
	}
	if err := b.Do(ctx, snap.ID, btn.Ref, "expand"); err == nil {
		t.Error("an action the button does not advertise was accepted")
	}

	again, err := b.Snapshot(ctx, desktop.A11yQuery{PID: os.Getpid()})
	if err != nil {
		t.Fatal(err)
	}
	if n := find(t, again, "entry", ""); !slices.Contains(n.States, "focused") || n.Value != "olá mundo" {
		t.Errorf("entry after focus: %v %q", n.States, n.Value)
	}
	if n := find(t, again, "check box", "Wrap lines"); !slices.Contains(n.States, "checked") {
		t.Errorf("check box states %v", n.States)
	}
	if err := b.Do(ctx, snap.ID, btn.Ref, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Errorf("old snapshot: %v, want ErrStaleSnapshot", err)
	}
}

// TestSandboxPasswordNotRead: a password edit's text never appears in a snapshot.
func TestSandboxPasswordNotRead(t *testing.T) {
	wintest.RequireLiveInput(t)
	requireDPI(t)
	const esPassword = 0x0020
	w, err := wintest.Open("fazai uia password", 150, 150, 400, 200,
		wintest.Child{Class: "EDIT", Text: "hunter2", ID: 201, Style: wintest.ESAutoHScroll | esPassword | 0x00800000, X: 20, Y: 20, W: 300, H: 28},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Error(err)
		}
	})
	b := New(Config{Windows: win32.NewWindows(nil)})
	t.Cleanup(func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var snap desktop.A11ySnapshot
	for deadline := time.Now().Add(5 * time.Second); ; {
		snap, err = b.Snapshot(ctx, desktop.A11yQuery{PID: os.Getpid()})
		if err == nil && len(snap.Nodes) >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("snapshot %+v: %v", snap, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// The field itself must be there, so the check below is about its text, not its absence.
	pw := find(t, snap, "entry", "")
	if pw.Value != "" {
		t.Errorf("password entry value %q, want none", pw.Value)
	}
	for _, n := range snap.Nodes {
		if n.Value == "hunter2" || n.Name == "hunter2" {
			t.Errorf("password text shown: %+v", n)
		}
	}
}
