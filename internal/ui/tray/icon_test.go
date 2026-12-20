package tray

import (
	"bytes"
	"image/color"
	"math"
	"sync"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

var testStates = []core.State{
	core.StateIdle, core.StateListening, core.StateTranscribing, core.StateThinking,
	core.StateActing, core.StateWaiting, core.StatePaused, core.StateDone, core.StateError,
}

func resetIconCache() {
	iconMu.Lock()
	iconCache = map[iconKey][]byte{}
	iconMu.Unlock()
}

func cacheLen() int {
	iconMu.Lock()
	defer iconMu.Unlock()
	return len(iconCache)
}

func findPixmap(pixmaps []Pixmap, size int32) (Pixmap, bool) {
	for _, p := range pixmaps {
		if p.Width == size && p.Height == size {
			return p, true
		}
	}
	return Pixmap{}, false
}

func pixmapOf(t *testing.T, pixmaps []Pixmap, size int32) Pixmap {
	t.Helper()
	p, ok := findPixmap(pixmaps, size)
	if !ok {
		t.Fatalf("no %dpx pixmap in %d results", size, len(pixmaps))
	}
	return p
}

func bytesAt(pm Pixmap, x, y int) (a, r, g, b uint8) {
	off := (y*int(pm.Width) + x) * 4
	return pm.Data[off], pm.Data[off+1], pm.Data[off+2], pm.Data[off+3]
}

func nrgba(c style.RGB) color.NRGBA {
	return color.NRGBA{R: c.R, G: c.G, B: c.B, A: 0xff}
}

func ratio(a, b style.RGB) float64 {
	return uitest.ContrastRatio(nrgba(a), nrgba(b))
}

func pixelNear(pm Pixmap, nx, ny float64) (int, int) {
	return int(nx * float64(pm.Width)), int(ny * float64(pm.Height))
}

// TestComponentTokensMeetContrast checks every shape token used by the tray icon against
// the plate: state accents, the idle capsule mark's ring/dot/bar and the Yolo marker all
// need at least 3:1.
func TestComponentTokensMeetContrast(t *testing.T) {
	plate := style.HUDPlate
	check := func(name string, c style.RGB) {
		got := ratio(c, plate)
		t.Logf("%s %s vs plate %s = %.2f:1", name, c.Hex(), plate.Hex(), got)
		if got < uitest.MinComponentContrast {
			t.Errorf("%s %s vs plate %s contrast %.2f, want at least %.1f",
				name, c.Hex(), plate.Hex(), got, uitest.MinComponentContrast)
		}
	}
	for _, state := range testStates[1:] {
		accent, ok := style.Accent(state)
		if !ok {
			t.Fatalf("state %q has no accent token", state)
		}
		check("accent "+string(state), accent.Dot)
	}
	check("idle capsule ring", style.HUDMuted)
	check("idle capsule dot", style.HUDFocus)
	check("idle capsule bar", style.HUDLabel)
	check("Yolo marker", style.HUDMuted)
}

// TestNetworkOrderAndGeometry checks the D-Bus pixmap contract: ascending sizes 16..64,
// square ARGB32 in network byte order, rounded transparent corners and an unbordered plate.
func TestNetworkOrderAndGeometry(t *testing.T) {
	wantSizes := []int32{16, 22, 32, 44, 64}
	pixmaps := Snapshot{State: core.StateListening}.Pixmaps()
	if len(pixmaps) != len(wantSizes) {
		t.Fatalf("%d pixmaps, want %d", len(pixmaps), len(wantSizes))
	}
	for i, p := range pixmaps {
		if p.Width != wantSizes[i] || p.Height != wantSizes[i] {
			t.Errorf("pixmap %d = %dx%d, want %dx%d", i, p.Width, p.Height, wantSizes[i], wantSizes[i])
		}
		if len(p.Data) != int(p.Width*p.Height*4) {
			t.Fatalf("%dpx pixmap has %d bytes, want %d", p.Width, len(p.Data), p.Width*p.Height*4)
		}

		// Plate interior: opaque HUDPlate encoded A, R, G, B.
		x, y := pixelNear(p, 0.15, 0.55)
		a, r, g, b := bytesAt(p, x, y)
		if a != 0xff || r != style.HUDPlate.R || g != style.HUDPlate.G || b != style.HUDPlate.B {
			t.Errorf("%dpx plate at (%d,%d) = %02x %02x %02x %02x, want ff %02x %02x %02x",
				p.Width, x, y, a, r, g, b, style.HUDPlate.R, style.HUDPlate.G, style.HUDPlate.B)
		}
		// The left edge at mid-height is plate too: there is no decorative border.
		a, r, g, b = bytesAt(p, 0, int(p.Height/2))
		if a != 0xff || r != style.HUDPlate.R || g != style.HUDPlate.G || b != style.HUDPlate.B {
			t.Errorf("%dpx left edge = %02x %02x %02x %02x, want plate %02x %02x %02x",
				p.Width, a, r, g, b, style.HUDPlate.R, style.HUDPlate.G, style.HUDPlate.B)
		}
		// Corners stay transparent, outside the rounded plate.
		for _, corner := range [][2]int{{0, 0}, {int(p.Width) - 1, 0}, {0, int(p.Height) - 1}, {int(p.Width) - 1, int(p.Height) - 1}} {
			a, r, g, b = bytesAt(p, corner[0], corner[1])
			if a != 0 || r != 0 || g != 0 || b != 0 {
				t.Errorf("%dpx corner (%d,%d) = %02x %02x %02x %02x, want transparent",
					p.Width, corner[0], corner[1], a, r, g, b)
			}
		}
	}

	// A fully covered accent pixel proves the exact A, R, G, B order.
	p := pixmapOf(t, pixmaps, 64)
	accent, _ := style.Accent(core.StateListening)
	x, y := pixelNear(p, 0.50, 0.36)
	a, r, g, b := bytesAt(p, x, y)
	if a != 0xff || r != accent.Dot.R || g != accent.Dot.G || b != accent.Dot.B {
		t.Errorf("64px listening accent at (%d,%d) = %02x %02x %02x %02x, want ff %02x %02x %02x",
			x, y, a, r, g, b, accent.Dot.R, accent.Dot.G, accent.Dot.B)
	}
}

// bestBlend finds the maximum-coverage foreground pixel in a region, assuming an
// antialiased pixel is a per-channel blend between the plate and target colors.
func bestBlend(pm Pixmap, target style.RGB, region func(nx, ny float64) bool) (coverage float64, pixel style.RGB, contrast float64, exact bool, ok bool) {
	plate := style.HUDPlate
	dx := float64(int(target.R) - int(plate.R))
	dy := float64(int(target.G) - int(plate.G))
	dz := float64(int(target.B) - int(plate.B))
	len2 := dx*dx + dy*dy + dz*dz
	if len2 == 0 {
		return 0, style.RGB{}, 0, false, false
	}
	w, h := int(pm.Width), int(pm.Height)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if region != nil && !region((float64(x)+0.5)/float64(w), (float64(y)+0.5)/float64(h)) {
				continue
			}
			a, r, g, b := bytesAt(pm, x, y)
			if a != 0xff {
				continue
			}
			px := style.RGB{R: r, G: g, B: b}
			if px == plate {
				continue
			}
			vx := float64(int(r) - int(plate.R))
			vy := float64(int(g) - int(plate.G))
			vz := float64(int(b) - int(plate.B))
			t := (vx*dx + vy*dy + vz*dz) / len2
			if t <= 0 {
				continue
			}
			tc := math.Min(1, t)
			ex, ey, ez := vx-tc*dx, vy-tc*dy, vz-tc*dz
			if math.Sqrt(ex*ex+ey*ey+ez*ez) > 1.0 {
				continue
			}
			if tc > coverage {
				coverage = tc
				pixel = px
				contrast = ratio(px, plate)
				exact = px == target
				ok = true
			}
		}
	}
	return coverage, pixel, contrast, exact, ok
}

type componentCase struct {
	name   string
	state  core.State
	yolo   bool
	target style.RGB
	region func(nx, ny float64) bool
}

func yoloRegion(nx, ny float64) bool {
	return nx >= 0.68 && nx <= 0.94 && ny >= 0.065 && ny <= 0.255
}

// TestRenderedComponentPixels checks the actual rendered glyphs at every size: the pixel
// with maximum foreground coverage for each shape reaches the target accent and stays
// readable against the plate. Tiny sizes still have representative blended pixels.
func TestRenderedComponentPixels(t *testing.T) {
	var cases []componentCase
	for _, state := range testStates[1:] {
		accent, _ := style.Accent(state)
		cases = append(cases, componentCase{
			name: "accent " + string(state), state: state, target: accent.Dot,
		})
	}
	cases = append(cases,
		componentCase{name: "idle ring", state: core.StateIdle, target: style.HUDMuted},
		componentCase{name: "idle dot", state: core.StateIdle, target: style.HUDFocus},
		componentCase{name: "idle bar", state: core.StateIdle, target: style.HUDLabel},
	)
	for _, state := range testStates {
		cases = append(cases, componentCase{
			name: "yolo marker " + string(state), state: state, yolo: true,
			target: style.HUDMuted, region: yoloRegion,
		})
	}

	const minCoverage = 0.70
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Logf("%s token %s vs plate %s = %.2f:1", tc.name, tc.target.Hex(), style.HUDPlate.Hex(), ratio(tc.target, style.HUDPlate))
			for _, size := range iconSizes {
				pixmaps := Snapshot{State: tc.state, Yolo: tc.yolo}.Pixmaps()
				pm := pixmapOf(t, pixmaps, size)
				cov, px, contrast, exact, ok := bestBlend(pm, tc.target, tc.region)
				if !ok {
					t.Errorf("%dpx: no representative pixel for %s vs plate", size, tc.name)
					continue
				}
				t.Logf("%dpx: representative pixel %s coverage %.2f vs plate %s = %.2f:1",
					size, px.Hex(), cov, style.HUDPlate.Hex(), contrast)
				if cov < minCoverage {
					t.Errorf("%dpx: max coverage %.2f for %s (%s), want at least %.2f",
						size, cov, tc.name, px.Hex(), minCoverage)
				}
				if contrast < uitest.MinComponentContrast {
					t.Errorf("%dpx: representative pixel %s (coverage %.2f) vs plate contrast %.2f, want at least %.1f",
						size, px.Hex(), cov, contrast, uitest.MinComponentContrast)
				}
				if cov >= 0.999 && !exact {
					t.Errorf("%dpx: fully covered pixel %s for %s, want exact %s",
						size, px.Hex(), tc.name, tc.target.Hex())
				}
			}
		})
	}
}

// TestStateMarksAt64 pins the interior of each state's glyph to its exact token.
func TestStateMarksAt64(t *testing.T) {
	type sample struct {
		nx, ny float64
		want   style.RGB
	}
	accent := func(s core.State) style.RGB {
		c, _ := style.Accent(s)
		return c.Dot
	}
	cases := []struct {
		state   core.State
		samples []sample
	}{
		{core.StateIdle, []sample{
			{0.34, 0.50, style.HUDFocus},
			{0.61, 0.50, style.HUDLabel},
			{0.20, 0.50, style.HUDMuted},
			{0.44, 0.50, style.HUDPlate},
		}},
		{core.StateListening, []sample{
			{0.50, 0.36, accent(core.StateListening)},
			{0.50, 0.725, accent(core.StateListening)},
		}},
		{core.StateTranscribing, []sample{
			{0.50, 0.51, accent(core.StateTranscribing)},
			{0.33, 0.51, accent(core.StateTranscribing)},
		}},
		{core.StateThinking, []sample{
			{0.50, 0.51, accent(core.StateThinking)},
			{0.32, 0.51, accent(core.StateThinking)},
		}},
		{core.StateActing, []sample{
			{0.50, 0.50, accent(core.StateActing)},
		}},
		{core.StateWaiting, []sample{
			{0.30, 0.72, accent(core.StateWaiting)},
			{0.50, 0.47, style.HUDPlate}, // exclamation cutout
		}},
		{core.StatePaused, []sample{
			{0.38, 0.50, accent(core.StatePaused)},
			{0.50, 0.50, style.HUDPlate}, // gap between bars
		}},
		{core.StateDone, []sample{
			{0.44, 0.70, accent(core.StateDone)},
		}},
		{core.StateError, []sample{
			{0.49, 0.55, accent(core.StateError)},
		}},
	}
	pmaps := func(state core.State) Pixmap {
		return pixmapOf(t, Snapshot{State: state}.Pixmaps(), 64)
	}
	for _, c := range cases {
		pm := pmaps(c.state)
		for _, s := range c.samples {
			x, y := pixelNear(pm, s.nx, s.ny)
			a, r, g, b := bytesAt(pm, x, y)
			if a != 0xff || r != s.want.R || g != s.want.G || b != s.want.B {
				t.Errorf("%s at (%.3f,%.3f) pixel (%d,%d) = %02x %02x %02x %02x, want ff %02x %02x %02x",
					c.state, s.nx, s.ny, x, y, a, r, g, b, s.want.R, s.want.G, s.want.B)
			}
		}
	}
}

// TestYoloMarkerAtAllSizes verifies the quiet triangular marker is drawn on every state at
// every size and is absent from its corner when Yolo is off.
func TestYoloMarkerAtAllSizes(t *testing.T) {
	for _, state := range testStates {
		for _, size := range iconSizes {
			off := pixmapOf(t, Snapshot{State: state}.Pixmaps(), size)
			on := pixmapOf(t, Snapshot{State: state, Yolo: true}.Pixmaps(), size)
			if bytes.Equal(off.Data, on.Data) {
				t.Errorf("%s %dpx: Yolo marker did not change the icon", state, size)
				continue
			}

			cov, px, contrast, _, ok := bestBlend(on, style.HUDMuted, yoloRegion)
			if !ok || cov < 0.5 || contrast < uitest.MinComponentContrast {
				t.Errorf("%s %dpx: Yolo marker coverage %.2f pixel %s contrast %.2f ok %v; want strong marker pixel",
					state, size, cov, px.Hex(), contrast, ok)
			}

			// With Yolo off the triangle area is bare plate (or its transparent corner).
			x, y := int(0.81*float64(size)), int(0.20*float64(size))
			a, r, g, b := bytesAt(off, x, y)
			if a == 0xff && (style.RGB{R: r, G: g, B: b} == style.HUDMuted) {
				t.Errorf("%s %dpx: marker-colored pixel at (%d,%d) with Yolo off", state, size, x, y)
			}
		}
	}
}

func TestAllStateIconsDistinct(t *testing.T) {
	for _, size := range iconSizes {
		pixmaps := make(map[core.State]Pixmap, len(testStates))
		for _, state := range testStates {
			pm := pixmapOf(t, Snapshot{State: state}.Pixmaps(), size)
			for prev, pp := range pixmaps {
				if bytes.Equal(pm.Data, pp.Data) {
					t.Errorf("%dpx: states %q and %q render identically", size, prev, state)
				}
			}
			pixmaps[state] = pm
		}
	}
}

// TestClampByte guards the int-to-byte conversion used for every channel: out-of-range
// values saturate instead of wrapping.
func TestClampByte(t *testing.T) {
	for _, c := range []struct{ in, want int }{
		{-300, 0}, {-1, 0}, {0, 0}, {1, 1}, {128, 128}, {255, 255}, {256, 255}, {1000, 255},
	} {
		if got := clampByte(c.in); got != c.want {
			t.Errorf("clampByte(%d) = %d, want %d", c.in, got, c.want)
		}
	}
}

// TestPixmapsCache proves the icon cache is lazy, keyed by state, Yolo flag and size,
// returns the same immutable backing storage on a hit, and exposes no shared slice header.
func TestPixmapsCache(t *testing.T) {
	resetIconCache()
	t.Cleanup(resetIconCache)

	s := Snapshot{State: core.StateThinking, Yolo: false}
	_ = s.Title()
	_ = s.Items()
	if got := cacheLen(); got != 0 {
		t.Fatalf("Title/Items populated %d icon cache entries; rendering must stay lazy", got)
	}

	first := s.Pixmaps()
	if got := cacheLen(); got != len(iconSizes) {
		t.Fatalf("first Pixmaps filled %d entries, want %d", got, len(iconSizes))
	}
	second := s.Pixmaps()
	if got := cacheLen(); got != len(iconSizes) {
		t.Errorf("second Pixmaps changed cache size to %d", got)
	}
	for i := range first {
		if len(first[i].Data) == 0 {
			t.Fatalf("pixmap %d has no data", i)
		}
		if &first[i].Data[0] != &second[i].Data[0] {
			t.Errorf("%dpx: cache miss on repeated Pixmaps call", first[i].Width)
		}
	}

	// The outer slice is per-call; the cached bytes are not rebuilt or lost.
	first[0].Width = 999
	first[0].Data = nil
	first = nil
	third := s.Pixmaps()
	if third[0].Width != 16 || len(third[0].Data) != 16*16*4 {
		t.Errorf("editing a returned slice changed later calls: %+v", third[0])
	}

	// Another value with the same state and Yolo flag shares the cached bytes.
	same := Snapshot{State: core.StateThinking}.Pixmaps()
	for i := range third {
		if &third[i].Data[0] != &same[i].Data[0] {
			t.Errorf("%dpx: same key rendered twice", third[i].Width)
		}
	}

	// Yolo and state are separate keys.
	_ = Snapshot{State: core.StateThinking, Yolo: true}.Pixmaps()
	if got := cacheLen(); got != 2*len(iconSizes) {
		t.Errorf("after Yolo key: %d entries, want %d", got, 2*len(iconSizes))
	}
	_ = Snapshot{State: core.StateIdle}.Pixmaps()
	if got := cacheLen(); got != 3*len(iconSizes) {
		t.Errorf("after idle key: %d entries, want %d", got, 3*len(iconSizes))
	}
}

// TestUnknownStateHasNoCacheGrowth folds unrecognized state strings into the idle icon so
// a misbehaving caller cannot grow the cache without bound.
func TestUnknownStateHasNoCacheGrowth(t *testing.T) {
	resetIconCache()
	t.Cleanup(resetIconCache)

	idle := Snapshot{State: core.StateIdle}.Pixmaps()
	for _, bad := range []core.State{"", "singing", "IDLE", core.State("unknown-state")} {
		got := Snapshot{State: bad}.Pixmaps()
		for i := range idle {
			if !bytes.Equal(got[i].Data, idle[i].Data) {
				t.Errorf("%dpx: unknown state %q differs from idle", idle[i].Width, bad)
			}
		}
	}
	if got := cacheLen(); got != len(iconSizes) {
		t.Errorf("unknown states grew cache to %d entries, want %d (idle only)", got, len(iconSizes))
	}
}

// TestPixmapsConcurrent checks that concurrent worker calls converge on one cached byte
// slice per key without panics or differing pixels. Two workers request the same key at
// the same time, so a concurrent cache miss for one key is exercised alongside others.
func TestPixmapsConcurrent(t *testing.T) {
	resetIconCache()
	t.Cleanup(resetIconCache)

	snaps := []Snapshot{
		{State: core.StateIdle},
		{State: core.StateListening},
		{State: core.StateListening}, // same key as worker 1, released together below
		{State: core.StateActing, Yolo: true},
	}
	seen := map[Snapshot]bool{}
	for _, s := range snaps {
		seen[s] = true
	}
	const workers = 4
	results := make([][]Pixmap, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			<-start
			for i := 0; i < 4; i++ {
				results[w] = snaps[w].Pixmaps()
			}
		}(w)
	}
	close(start)
	wg.Wait()

	if got, want := cacheLen(), len(seen)*len(iconSizes); got != want {
		t.Errorf("cache has %d entries after concurrent calls, want %d", got, want)
	}
	for w, got := range results {
		want := snaps[w].Pixmaps()
		for i := range want {
			if &got[i].Data[0] != &want[i].Data[0] {
				t.Errorf("worker %d %dpx: non-canonical cache slice", w, want[i].Width)
			}
		}
	}
	for i := range results[1] {
		if &results[1][i].Data[0] != &results[2][i].Data[0] {
			t.Errorf("same-key workers %dpx: different cache slices", results[1][i].Width)
		}
	}
}
