//go:build windows

package winhud

import (
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
)

// These native tests create no window, touch no other window and inject no input: they check
// the overlay's Win32 calls refuse a null handle and render synthetic drawings offscreen with
// real GDI fonts.

func TestDisplayAffinityDWORD(t *testing.T) {
	var got uint32
	if unsafe.Sizeof(got) != 4 {
		t.Fatal("GetWindowDisplayAffinity writes a 4-byte DWORD")
	}
}

func TestExcludeRefusesANullWindow(t *testing.T) {
	if err := (win32OverlayPlatform{}).exclude(0); err == nil {
		t.Fatal("excluded a null window")
	}
}

func TestNativeOverlayReviewFrames(t *testing.T) {
	lockThread(t)
	reviewOverlay(t, "gdi", func(t *testing.T, dpi int) textRaster { return newTestGDIText(t, dpi) })
}

func TestDwmFlush(t *testing.T) {
	// Without a composited session DwmFlush may fail; it must report, never hang or panic.
	done := make(chan error, 1)
	go func() { done <- win32OverlayPlatform{}.flush() }()
	select {
	case err := <-done:
		t.Logf("DwmFlush: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("DwmFlush did not return")
	}
}

func TestNativeOverlayRender(t *testing.T) {
	lockThread(t)
	for _, dpi := range []int{96, 144, 192} {
		tx := newTestGDIText(t, dpi)
		sc := mustScale(t, dpi)
		m := scene.New()
		m.SetOutputs([]desktop.Output{{Name: "A", Logical: desktop.Rect{W: 1600, H: 900}, Scale: 1}})
		now := time.Unix(0, 0)
		m.Add("r", core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: 100, Y: 100, W: 300, H: 120}}, now)
		m.Add("c", core.Annotation{Kind: core.AnnCircle, Rect: desktop.Rect{X: 600, Y: 300, W: 200, H: 80}, Color: "ok"}, now)
		m.Add("a", core.Annotation{Kind: core.AnnArrow, From: desktop.Point{X: 900, Y: 700}, To: desktop.Point{X: 1200, Y: 400}, Color: "warn"}, now)
		m.Add("h", core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 1300, Y: 100, W: 200, H: 200}}, now)
		m.Add("l", core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 1500, Y: 850},
			Text: strings.Repeat("Überprüfen Sie die Serverkonfiguration ", 20)}, now)
		list := m.List("A")
		box, labels, err := layoutMarks(list, 1600, 900, sc, tx)
		if err != nil {
			t.Fatalf("%d dpi: %v", dpi, err)
		}
		if box != (pxRect{0, 0, 1600, 900}) {
			t.Fatalf("%d dpi: box %v, want the dimmed display", dpi, box)
		}
		var c canvas
		if err := c.resize(box.w(), box.h()); err != nil {
			t.Fatal(err)
		}
		clear(c.pix)
		paintMarks(&c, box.x0, box.y0, list, labels, sc)
		if len(labels) != 1 {
			t.Fatal("label not laid out")
		}
		l := labels[0]
		if l.plate.x0 < 0 || l.plate.y0 < 0 || l.plate.x1 > 1600 || l.plate.y1 > 900 {
			t.Fatalf("%d dpi: label plate %v leaves the display", dpi, l.plate)
		}
		ink := 0
		for _, mk := range l.lines {
			for _, v := range mk.cov {
				if v != 0 {
					ink++
				}
			}
		}
		if ink == 0 {
			t.Fatalf("%d dpi: GDI drew no label text", dpi)
		}
		if a := pixelAt(&c, 100, 160)[3]; a != 0xff {
			t.Fatalf("%d dpi: rect stroke alpha %d", dpi, a)
		}
		if a := pixelAt(&c, 1400, 200)[3]; a != 0 {
			t.Fatalf("%d dpi: highlight hole alpha %d", dpi, a)
		}
	}
}
