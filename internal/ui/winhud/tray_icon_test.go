package winhud

import (
	"bytes"
	"encoding/binary"
	"image/color"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// decodedIcon is an icon resource read back as Windows reads it.
type decodedIcon struct {
	side int
	bgra []byte // top down
	mask []bool // top down, true is transparent
}

func decodeIcon(t testing.TB, b []byte) decodedIcon {
	t.Helper()
	le := binary.LittleEndian
	if len(b) < iconHeaderSize {
		t.Fatalf("icon resource has %d bytes", len(b))
	}
	side := int(le.Uint32(b[4:]))
	if le.Uint32(b[0:]) != 40 || int(le.Uint32(b[8:])) != 2*side || le.Uint16(b[12:]) != 1 || le.Uint16(b[14:]) != 32 || le.Uint32(b[16:]) != 0 {
		t.Fatalf("icon header % x", b[:iconHeaderSize])
	}
	maskStride := (side + 31) / 32 * 4
	if want := iconHeaderSize + side*side*4 + side*maskStride; len(b) != want || int(le.Uint32(b[20:])) != want-iconHeaderSize {
		t.Fatalf("%d px icon has %d bytes (image size %d), want %d", side, len(b), le.Uint32(b[20:]), want)
	}
	d := decodedIcon{side: side, bgra: make([]byte, side*side*4), mask: make([]bool, side*side)}
	px, mask := b[iconHeaderSize:], b[iconHeaderSize+side*side*4:]
	for y := range side {
		row := side - 1 - y
		copy(d.bgra[y*side*4:(y+1)*side*4], px[row*side*4:])
		for x := range side {
			d.mask[y*side+x] = mask[row*maskStride+x/8]&(0x80>>(x%8)) != 0
		}
	}
	return d
}

func (d decodedIcon) at(x, y int) (c style.RGB, a uint8) {
	p := d.bgra[(y*d.side+x)*4:]
	return style.RGB{R: p[2], G: p[1], B: p[0]}, p[3]
}

func TestTrayIconSideFollowsDPI(t *testing.T) {
	for dpi, want := range map[int]int{96: 16, 120: 20, 144: 24, 168: 28, 192: 32, 240: 40, 288: 48, 768: 128} {
		if got := trayIconSide(mustScale(t, dpi)); got != want {
			t.Errorf("%d DPI: %d px, want %d", dpi, got, want)
		}
	}
}

func TestTrayIconExactSizeKeepsPixels(t *testing.T) {
	set := tray.Snapshot{State: core.StateActing, Yolo: true}.Pixmaps()
	src := set[2] // 32 px
	before := bytes.Clone(src.Data)
	b, err := trayIconBits(set, 32)
	if err != nil {
		t.Fatal(err)
	}
	d := decodeIcon(t, b)
	for i := range 32 * 32 {
		s, q := src.Data[i*4:], d.bgra[i*4:]
		if q[0] != s[3] || q[1] != s[2] || q[2] != s[1] || q[3] != s[0] {
			t.Fatalf("pixel %d is BGRA % x from ARGB % x", i, q[:4], s[:4])
		}
		if d.mask[i] != (s[0] == 0) {
			t.Fatalf("pixel %d: mask %t with alpha %d", i, d.mask[i], s[0])
		}
	}
	if !bytes.Equal(before, src.Data) {
		t.Fatal("encoding changed the shared pixmap cache")
	}
}

// traySides are the icon sizes at 100% to 200%, and 250%, by the DPI that asks for them.
var traySides = []struct{ dpi, side int }{{96, 16}, {120, 20}, {144, 24}, {168, 28}, {192, 32}, {240, 40}}

// iconPart is one component of the icon: its color token and where it is, in icon fractions.
type iconPart struct {
	name           string
	token          style.RGB
	x0, y0, x1, y1 float64
}

// iconParts are the components of st's icon. The Yolo triangle has a box of its own, clear of
// every state's glyph.
func iconParts(st core.State, yolo bool) []iconPart {
	var ps []iconPart
	if st == core.StateIdle {
		ps = append(ps,
			iconPart{"idle ring", style.HUDMuted, 0.14, 0.60, 0.86, 0.72},
			iconPart{"idle dot", style.HUDFocus, 0.26, 0.42, 0.42, 0.58},
			iconPart{"idle bar", style.HUDLabel, 0.47, 0.42, 0.75, 0.58},
		)
	} else {
		accent, _ := style.Accent(st)
		ps = append(ps, iconPart{string(st) + " glyph", accent.Dot, 0.14, 0.26, 0.86, 0.86})
	}
	if yolo {
		ps = append(ps, iconPart{"Yolo triangle", style.HUDMuted, 0.68, 0.065, 0.94, 0.255})
	}
	return ps
}

// strongest is the opaque pixel of p's box with the most contrast against the plate among those
// that blend the plate with p's own token, so one component never stands in for another.
func (d decodedIcon) strongest(p iconPart) (best style.RGB, ratio float64) {
	plate := style.HUDPlate
	vec := func(c style.RGB) [3]float64 {
		return [3]float64{float64(c.R) - float64(plate.R), float64(c.G) - float64(plate.G), float64(c.B) - float64(plate.B)}
	}
	dot := func(a, b [3]float64) float64 { return a[0]*b[0] + a[1]*b[1] + a[2]*b[2] }
	to := vec(p.token)
	for y := range d.side {
		for x := range d.side {
			nx, ny := (float64(x)+0.5)/float64(d.side), (float64(y)+0.5)/float64(d.side)
			c, a := d.at(x, y)
			if a != 0xff || nx < p.x0 || nx > p.x1 || ny < p.y0 || ny > p.y1 {
				continue
			}
			v := vec(c)
			along := dot(v, to) / dot(to, to)
			if along <= 0 || dot(v, v)-along*along*dot(to, to) > 9 { // over 3 levels off the blend
				continue
			}
			if r := uitest.ContrastRatio(solid(c), solid(plate)); r > ratio {
				best, ratio = c, r
			}
		}
	}
	return best, ratio
}

func solid(c style.RGB) color.NRGBA { return color.NRGBA{R: c.R, G: c.G, B: c.B, A: 0xff} }

// Every component, a non-text one, reaches 3:1 against its adjacent color, the plate, on the
// pixels Windows gets at each scale.
func TestTrayIconComponentContrast(t *testing.T) {
	for _, sz := range traySides {
		for _, st := range allStates {
			for _, yolo := range []bool{false, true} {
				b, err := trayIconBits(tray.Snapshot{State: st, Yolo: yolo}.Pixmaps(), sz.side)
				if err != nil {
					t.Fatal(err)
				}
				d := decodeIcon(t, b)
				if c, a := d.at(sz.side*8/100, sz.side*55/100); a != 0xff || c != style.HUDPlate {
					t.Errorf("%s %d px: plate is %s alpha %d", st, sz.side, c.Hex(), a)
				}
				for _, p := range iconParts(st, yolo) {
					c, r := d.strongest(p)
					t.Logf("%s, %d px, Yolo %t: %s on plate %s = %.2f:1", p.name, sz.side, yolo, c.Hex(), style.HUDPlate.Hex(), r)
					if r < uitest.MinComponentContrast {
						t.Errorf("%s, %d px, Yolo %t: %.2f:1 against the plate, want %.1f:1", p.name, sz.side, yolo, r, uitest.MinComponentContrast)
					}
				}
			}
		}
	}
}

// One sheet per scale for the visual review: a column per state, Yolo off above on. Synthetic
// pixels only, printed only with FAZAI_HUD_REVIEW=1.
func TestTrayIconReviewSheets(t *testing.T) {
	const gap = 8
	for _, sz := range traySides {
		var c canvas
		cell := sz.side + gap
		if err := c.resize(len(allStates)*cell-gap, 2*cell-gap); err != nil {
			t.Fatal(err)
		}
		clear(c.pix)
		for col, st := range allStates {
			for row, yolo := range []bool{false, true} {
				b, err := trayIconBits(tray.Snapshot{State: st, Yolo: yolo}.Pixmaps(), sz.side)
				if err != nil {
					t.Fatal(err)
				}
				d := decodeIcon(t, b)
				for y := range sz.side {
					for x := range sz.side {
						rgb, a := d.at(x, y)
						mul := func(v uint8) uint8 { return uint8(div255(uint32(v) * uint32(a))) }
						q := c.pix[((row*cell+y)*c.w+col*cell+x)*4:]
						q[0], q[1], q[2], q[3] = mul(rgb.B), mul(rgb.G), mul(rgb.R), a
					}
				}
			}
		}
		premultiplied(t, "tray icons", &c)
		emitReview(t, "tray-icons", sz.dpi, &c)
	}
}

func TestResampleWeighsColorByAlpha(t *testing.T) {
	// Left half opaque red, right half transparent with a color that must not bleed in.
	src := []byte{
		255, 200, 0, 0, 0, 0, 255, 0,
		255, 200, 0, 0, 0, 0, 255, 0,
	}
	if got := resampleARGB(src, 2, 1); !bytes.Equal(got, []byte{128, 200, 0, 0}) {
		t.Fatalf("averaged to %v, want half-covered 200 red", got)
	}
	// 3 to 2 splits the middle column evenly between both halves.
	row := []byte{255, 90, 0, 0, 255, 30, 0, 0, 255, 0, 0, 0}
	got := resampleARGB(bytes.Repeat(row, 3), 3, 2)
	if got[1] != 70 || got[5] != 10 || got[0] != 255 || got[4] != 255 {
		t.Fatalf("3 to 2 gave %v, want reds 70 and 10, opaque", got)
	}
}

func TestTrayIconRejectsBadInput(t *testing.T) {
	good := tray.Snapshot{}.Pixmaps()
	const giant = 1 << 30 // its byte count overflows a 32-bit int
	for name, c := range map[string]struct {
		set  []tray.Pixmap
		side int
	}{
		"no pixmaps":      {nil, 16},
		"zero side":       {good, 0},
		"negative side":   {good, -16},
		"below 100%":      {good, minIconSide - 1},
		"above 800%":      {good, maxIconSide + 1},
		"giant side":      {good, giant},
		"short data":      {[]tray.Pixmap{{Width: 16, Height: 16, Data: make([]byte, 8)}}, 16},
		"not square":      {[]tray.Pixmap{{Width: 16, Height: 8, Data: make([]byte, 16*8*4)}}, 16},
		"no geometry":     {[]tray.Pixmap{{}}, 16},
		"negative width":  {[]tray.Pixmap{{Width: -16, Height: -16, Data: make([]byte, 16*16*4)}}, 16},
		"giant source":    {[]tray.Pixmap{{Width: giant, Height: giant}}, 16},
		"bad beside good": {append([]tray.Pixmap{{Width: giant, Height: giant}}, good...), 16},
	} {
		if _, err := trayIconBits(c.set, c.side); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Past the largest pixmap the largest is scaled up rather than refused.
	for _, side := range []int{minIconSide, 96, maxIconSide} {
		b, err := trayIconBits(good, side)
		if err != nil || decodeIcon(t, b).side != side {
			t.Fatalf("%d px: %v", side, err)
		}
	}
}
