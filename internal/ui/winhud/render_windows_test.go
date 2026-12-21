//go:build windows

package winhud

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

// These tests draw with real GDI fonts into memory DIBs only: no window, no input, no screen
// capture and nothing on disk. FAZAI_HUD_REVIEW=1 prints the synthetic frames to stdout.

// lockThread pins the test to one OS thread until its cleanups have run: GDI objects belong
// to their thread. Register it before any resource cleanup, so it runs after all of them.
func lockThread(t testing.TB) {
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
}

func TestABIStructSizes(t *testing.T) {
	for name, tc := range map[string]struct{ got, want uintptr }{
		"RECT":          {unsafe.Sizeof(rect{}), 16},
		"POINT":         {unsafe.Sizeof(point{}), 8},
		"SIZE":          {unsafe.Sizeof(size{}), 8},
		"MONITORINFO":   {unsafe.Sizeof(monitorInfo{}), 40},
		"BITMAPINFO":    {unsafe.Sizeof(bitmapInfo{}), 44},
		"BLENDFUNCTION": {unsafe.Sizeof(blendFunction{}), 4},
	} {
		if tc.got != tc.want {
			t.Errorf("%s is %d bytes, want %d", name, tc.got, tc.want)
		}
	}
}

func newTestGDIText(t testing.TB, dpi int) *gdiText {
	t.Helper()
	tx, err := newGDIText(mustScale(t, dpi))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return tx
}

func newGDIPainter(t testing.TB, tx *gdiText) *painter {
	t.Helper()
	p, err := newPainter(tx)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestGDIFontsAndFallback(t *testing.T) {
	lockThread(t)
	tx := newTestGDIText(t, 96)
	for f := range Font(fontCount) {
		if tx.fonts[f] == 0 || tx.faces[f] == "" {
			t.Errorf("font %d: handle %#x face %q", f, tx.fonts[f], tx.faces[f])
		}
		t.Logf("font role %d: %q", f, tx.faces[f])
	}
	if tx.faces[FontMono] == tx.faces[FontLabel] {
		t.Errorf("mono role uses the UI face %q", tx.faces[FontMono])
	}
}

// Advance is monotone, grows with DPI and handles every script the scene can hand it.
func TestGDIAdvance(t *testing.T) {
	lockThread(t)
	samples := []string{
		"abre o navegador e procura passagens para Florianópolis",
		"Rechnungsprüfungsausschussvorsitzende",
		"日本語のテキストと한국어",
		"emoji 👩‍💻 and ✓",
		"\ufffd replaced",
	}
	prev := map[string]int{}
	for _, dpi := range testDPIs {
		tx := newTestGDIText(t, dpi)
		for _, s := range samples {
			rs := []rune(s)
			last := 0
			for k := 1; k <= len(rs); k++ {
				w := tx.Advance(string(rs[:k]), FontLabel)
				if w < last {
					t.Errorf("dpi %d: %q measures %d, shorter than its prefix (%d)", dpi, string(rs[:k]), w, last)
				}
				last = w
			}
			if last <= 0 {
				t.Errorf("dpi %d: %q measures %d", dpi, s, last)
			}
			// Logical widths stay close across DPIs: the fonts scale with the monitor.
			if p, ok := prev[s]; ok && (last < p*3/4 || last > p*5/4+2) {
				t.Errorf("dpi %d: %q is %d logical px, %d at the previous DPI", dpi, s, last, p)
			}
			prev[s] = last
		}
		if err := tx.takeErr(); err != nil {
			t.Errorf("dpi %d: %v", dpi, err)
		}
		if tx.Advance("", FontBody) != 0 {
			t.Error("empty string has width")
		}
	}
}

// A closed renderer fails loudly: Advance records the error and draw returns it.
func TestGDITextAfterClose(t *testing.T) {
	lockThread(t)
	tx, err := newGDIText(mustScale(t, 120))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.close() }) // a Fatal below still frees it; a second close is a no-op
	if err := tx.close(); err != nil {
		t.Fatal(err)
	}
	if err := tx.close(); err != nil {
		t.Errorf("second close: %v", err)
	}
	if w := tx.Advance("text", FontLabel); w != 0 {
		t.Errorf("closed Advance = %d", w)
	}
	if tx.takeErr() == nil {
		t.Error("closed Advance recorded no error")
	}
	if tx.takeErr() != nil {
		t.Error("takeErr did not forget the error")
	}
	m := mask{cov: make([]byte, 100), w: 10, h: 10}
	if err := tx.draw(m, "text", FontLabel); err == nil {
		t.Error("closed draw succeeded")
	}
}

// A font GDI refuses to delete is reported and kept as stray. The refusal uses the null
// handle, which DeleteObject always rejects, on a renderer of its own.
func TestGDIDeleteRefusalIsKept(t *testing.T) {
	lockThread(t)
	tx := newTestGDIText(t, 96)
	if err := tx.deleteFont(0); err == nil {
		t.Fatal("deleting the null handle succeeded")
	}
	if len(tx.stray) != 1 || tx.stray[0] != 0 {
		t.Fatalf("stray fonts %v", tx.stray)
	}
	if err := tx.close(); err != nil {
		t.Errorf("close with a null stray: %v", err)
	}
}

// close owns stray fonts: a real font moved from its role slot to stray is deleted by close,
// and a second close deletes nothing.
func TestGDICloseDeletesStrayOnce(t *testing.T) {
	lockThread(t)
	tx := newTestGDIText(t, 96)
	h := tx.fonts[FontBody]
	if h == 0 {
		t.Fatal("no body font")
	}
	tx.fonts[FontBody] = 0 // a handle is owned by its role slot or by stray, never both
	tx.stray = append(tx.stray, h)
	if err := tx.close(); err != nil {
		t.Errorf("close: %v", err)
	}
	if tx.stray != nil || tx.fonts != ([fontCount]uintptr{}) || tx.buf != nil {
		t.Errorf("close kept handles: stray %v fonts %v", tx.stray, tx.fonts)
	}
	if err := tx.close(); err != nil {
		t.Errorf("second close: %v", err)
	}
}

func TestGDIDrawStaysInTheMask(t *testing.T) {
	lockThread(t)
	tx := newTestGDIText(t, 144)
	// A guard band after the mask's bytes catches any write past it.
	buf := make([]byte, 30*12+64)
	m := mask{cov: buf[:30*12], w: 30, h: 12}
	if err := tx.draw(m, strings.Repeat("W", 40), FontBody); err != nil {
		t.Fatal(err)
	}
	ink := 0
	for _, c := range m.cov {
		if c > 0 {
			ink++
		}
	}
	if ink == 0 {
		t.Error("nothing drawn")
	}
	for i, c := range buf[30*12:] {
		if c != 0 {
			t.Fatalf("draw wrote past the mask at %d", i)
		}
	}
	if err := tx.draw(mask{cov: make([]byte, 4), w: 10, h: 10}, "x", FontBody); err == nil {
		t.Error("a mask shorter than w*h accepted")
	}
	// Grown once for a large line, the DIB is reused for smaller ones.
	big := mask{cov: make([]byte, 400*40), w: 400, h: 40}
	if err := tx.draw(big, "wide", FontBody); err != nil {
		t.Fatal(err)
	}
	d := tx.buf
	if err := tx.draw(m, "small", FontBody); err != nil {
		t.Fatal(err)
	}
	if tx.buf != d {
		t.Error("a smaller line replaced the drawing DIB")
	}
}

// The visual gate: every state and fixture painted with real fonts at 1×, 1.25×, 1.5×, 1.75×
// and 2×, on an 800×600 console and a 1080p desktop, with every named element's contrast
// measured on the rendered pixels.
func TestNativeRenderStates(t *testing.T) {
	lockThread(t)
	seen := map[string]bool{}
	for _, dpi := range testDPIs {
		tx := newTestGDIText(t, dpi)
		for wname, work := range testWorkAreas {
			for name, v := range testViews() {
				p := newGDIPainter(t, tx)
				prepareOK(t, p, v, p.sc.boundsIn(work))
				f := p.current()
				if f.Empty() {
					t.Fatalf("%s: visible view composed no capsule", name)
				}
				id := fmt.Sprintf("%s@%s dpi %d", name, wname, dpi)
				paint := paintFor(t, p)
				rest := paint(Target{})
				checkPainted(t, id, f, p.sc, rest)
				if v.Yolo && !hasText(*f, yoloLabel) {
					t.Errorf("%s: Yolo marker missing", id)
				}
				checkContrast(t, id, f, measureFrame(f, p.sc, paint), seen)
				if strings.HasPrefix(name, "pt-BR") || strings.HasPrefix(name, "de-DE") || wname == "800x600" {
					emitReview(t, name+"-"+wname, dpi, rest)
				}
			}
		}
	}
}

// Long decisions page through with real fonts: at every scale on an 800×600 console all the
// buttons are reachable, every page is drawn whole and Allow comes only at the end.
func TestNativeLongDecisionPages(t *testing.T) {
	lockThread(t)
	seen := map[string]bool{}
	for _, dpi := range testDPIs {
		tx := newTestGDIText(t, dpi)
		for wname, work := range testWorkAreas {
			for name, v := range longDecisionViews() {
				p := newGDIPainter(t, tx)
				id := fmt.Sprintf("%s@%s dpi %d", name, wname, dpi)
				checkPages(t, id, p, v, p.sc.boundsIn(work), seen, func(page string, c *canvas) {
					emitReview(t, name+"-"+wname+"-"+page, dpi, c)
				})
			}
		}
	}
}

func TestNativeUnchangedAndRepeatCostNothing(t *testing.T) {
	lockThread(t)
	tx := newTestGDIText(t, 144)
	p := newGDIPainter(t, tx)
	v := localizedViews()["de-DE-approval"]
	b := Bounds{W: 1706, H: 924}
	prepareOK(t, p, v, b)
	allow := mustButton(t, p.current(), ActionAllow)
	var dst canvas
	if err := p.fit(&dst); err != nil {
		t.Fatal(err)
	}
	if a := testing.AllocsPerRun(20, func() {
		v.Level += 0.1
		if changed, err := p.prepare(v, b); changed || err != nil {
			t.Fatalf("unchanged: %v %v", changed, err)
		}
	}); a != 0 {
		t.Errorf("unchanged prepare allocates %v", a)
	}
	hover := []Target{{}, allow.Target}
	i := 0
	if a := testing.AllocsPerRun(50, func() {
		if err := p.paint(&dst, hover[i%2]); err != nil {
			t.Fatal(err)
		}
		i++
	}); a != 0 {
		t.Errorf("repeat paint allocates %v", a)
	}
}

func TestDIBLifecycle(t *testing.T) {
	lockThread(t)
	for _, sz := range [][2]int{{0, 1}, {1, 0}, {-4, 4}, {maxSide + 1, 1}, {maxSide, maxSide}} {
		if d, err := newDIB(sz[0], sz[1]); err == nil {
			t.Errorf("DIB %d×%d accepted", sz[0], sz[1])
			if err := d.close(); err != nil {
				t.Error(err)
			}
		}
	}
	d, err := newDIB(17, 9)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.close() }) // freed even if a check below is fatal
	if err := flush(); err != nil {
		t.Fatal(err)
	}
	px := d.pixels()
	if len(px) != 17*9*4 {
		t.Fatalf("pixels: %d bytes", len(px))
	}
	px[len(px)-1] = 0xff // the whole range is writable
	if err := d.close(); err != nil {
		t.Fatal(err)
	}
	if err := d.close(); err != nil {
		t.Errorf("second close: %v", err)
	}
}

// present reuses its DIB while the size holds, replaces it when the size changes, and fails
// cleanly without a window (B3 owns windows; presenting is tested live there).
func TestLayeredPresentWithoutWindow(t *testing.T) {
	lockThread(t)
	var l layered
	t.Cleanup(func() {
		if err := l.close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	c := newTestCanvas(t, 32, 16)
	if err := l.present(0, c, -1920, -40); err == nil {
		t.Error("presenting to no window succeeded")
	}
	d := l.d
	if d == nil || d.w != 32 || d.h != 16 {
		t.Fatalf("DIB after present: %+v", d)
	}
	if err := l.ensure(32, 16); err != nil || l.d != d {
		t.Errorf("same size replaced the DIB: %v", err)
	}
	if err := l.ensure(48, 16); err != nil || l.d == d || l.d.w != 48 {
		t.Errorf("new size kept the old DIB: %v", err)
	}
	if err := l.present(0, &canvas{}, 0, 0); err == nil {
		t.Error("an empty canvas was presented")
	}
	if huge := int(^uint(0) >> 1); huge > 1<<31-1 { // only a 64-bit int can leave a LONG
		if err := l.present(0, c, huge, 0); err == nil {
			t.Error("an out-of-range origin was accepted")
		}
	}
}

var procGetSystemMetrics = user32.NewProc("GetSystemMetrics")

const smCMonitors = 80 // SM_CMONITORS

// The monitor helpers read real displays. Only a session that reports no monitor at all skips;
// any other failure fails.
func TestMonitorNearOrigin(t *testing.T) {
	// ABI: GetSystemMetrics(int) returns the metric, 0 for no monitors (or on failure).
	if n, _ := call(procGetSystemMetrics, smCMonitors); n == 0 {
		t.Skip("this session has no display monitor: monitor evidence stays open")
	}
	m, err := monitorNear(pxRect{0, 0, 1, 1})
	if err != nil {
		t.Fatal(err)
	}
	if m.area.empty() || m.work.empty() || m.work.intersect(m.area) != m.work {
		t.Errorf("monitor %+v: work area outside the monitor", m)
	}
	if m.sc.dpi < minDPI || m.sc.dpi > maxDPI {
		t.Errorf("monitor DPI %d", m.sc.dpi)
	}
	t.Logf("monitor %v work %v dpi %d", m.area, m.work, m.sc.dpi)
	if huge := int(^uint(0) >> 1); huge > 1<<31-1 {
		if _, err := monitorNear(pxRect{0, 0, huge, 1}); err == nil {
			t.Error("out-of-range rectangle accepted")
		}
	}
}

func BenchmarkNativePrepareAndPaintCold(b *testing.B) {
	lockThread(b)
	p := newGDIPainter(b, newTestGDIText(b, 144))
	vs := []hudmodel.View{benchView(0), benchView(1)}
	var dst canvas
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if changed, err := p.prepare(vs[i%2], Bounds{W: 1706, H: 924}); err != nil || !changed {
			b.Fatalf("prepare: changed %v, %v", changed, err)
		}
		if err := p.fit(&dst); err != nil {
			b.Fatal(err)
		}
		if err := p.paint(&dst, Target{}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkNativePaintRepeat(b *testing.B) {
	lockThread(b)
	p := newGDIPainter(b, newTestGDIText(b, 144))
	prepareOK(b, p, benchView(0), Bounds{W: 1706, H: 924})
	allow := mustButton(b, p.current(), ActionAllow)
	hover := []Target{{}, allow.Target}
	var dst canvas
	if err := p.fit(&dst); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if err := p.paint(&dst, hover[i%2]); err != nil {
			b.Fatal(err)
		}
	}
}
