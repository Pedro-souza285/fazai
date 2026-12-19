package tray

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

const (
	sheetPad    = 16
	sheetZoom   = 3
	sheetMaxPx  = 64
	sheetNative = sheetMaxPx + sheetPad
	sheetZoomed = sheetMaxPx*sheetZoom + sheetPad
)

// contactStates is the row order in the contact sheets, same as the model's state palette.
var contactStates = []core.State{
	core.StateIdle, core.StateListening, core.StateTranscribing, core.StateThinking,
	core.StateActing, core.StateWaiting, core.StatePaused, core.StateDone, core.StateError,
}

func filledSheet(w, h int, bg style.RGB) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i] = bg.R
		img.Pix[i+1] = bg.G
		img.Pix[i+2] = bg.B
		img.Pix[i+3] = 0xff
	}
	return img
}

func blendChannel(src, dst, a int) byte {
	return byte(clampByte((src*a + dst*(255-a) + 127) / 255))
}

// blitPixmap composites pm at scale x onto dst, compositing alpha over opaque pixels.
func blitPixmap(dst *image.NRGBA, pm Pixmap, x0, y0, scale int) {
	w, h := int(pm.Width), int(pm.Height)
	bounds := dst.Bounds()
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			a, r, g, b := bytesAt(pm, x, y)
			if a == 0 {
				continue
			}
			for sy := 0; sy < scale; sy++ {
				for sx := 0; sx < scale; sx++ {
					dx, dy := x0+x*scale+sx, y0+y*scale+sy
					if dx < bounds.Min.X || dx >= bounds.Max.X || dy < bounds.Min.Y || dy >= bounds.Max.Y {
						continue
					}
					off := dst.PixOffset(dx, dy)
					if a == 0xff {
						dst.Pix[off] = r
						dst.Pix[off+1] = g
						dst.Pix[off+2] = b
						dst.Pix[off+3] = 0xff
						continue
					}
					dst.Pix[off] = blendChannel(int(r), int(dst.Pix[off]), int(a))
					dst.Pix[off+1] = blendChannel(int(g), int(dst.Pix[off+1]), int(a))
					dst.Pix[off+2] = blendChannel(int(b), int(dst.Pix[off+2]), int(a))
					dst.Pix[off+3] = 0xff
				}
			}
		}
	}
}

// buildNativeSheet lays out every state and Yolo flag at native size on one background:
// rows are state x Yolo (off then on), columns are the five sizes ascending.
func buildNativeSheet(bg style.RGB) *image.NRGBA {
	rows := len(contactStates) * 2
	img := filledSheet(len(iconSizes)*sheetNative, rows*sheetNative, bg)
	for si, state := range contactStates {
		for yi, yolo := range []bool{false, true} {
			row := si*2 + yi
			pixmaps := Snapshot{State: state, Yolo: yolo}.Pixmaps()
			for col, size := range iconSizes {
				pm, _ := findPixmap(pixmaps, size)
				off := (sheetNative - int(size)) / 2
				blitPixmap(img, pm, col*sheetNative+off, row*sheetNative+off, 1)
			}
		}
	}
	return img
}

// buildZoomSheet lays out each state's 64 px icon nearest-neighbor zoomed: rows are states,
// columns are Yolo off then on.
func buildZoomSheet(bg style.RGB) *image.NRGBA {
	img := filledSheet(2*sheetZoomed, len(contactStates)*sheetZoomed, bg)
	for si, state := range contactStates {
		for col, yolo := range []bool{false, true} {
			pm, _ := findPixmap(Snapshot{State: state, Yolo: yolo}.Pixmaps(), sheetMaxPx)
			off := sheetPad / 2
			blitPixmap(img, pm, col*sheetZoomed+off, si*sheetZoomed+off, sheetZoom)
		}
	}
	return img
}

func encodePNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode PNG: %v", err)
	}
	return buf.Bytes()
}

// TestContactSheetLayout exercises both sheet builders and PNG encoding on every run; the
// opt-in test below writes the files only when asked.
func TestContactSheetLayout(t *testing.T) {
	native := buildNativeSheet(style.Dark.Panel)
	if got, want := native.Bounds().Size(), image.Pt(len(iconSizes)*sheetNative, len(contactStates)*2*sheetNative); got != want {
		t.Errorf("native sheet = %v, want %v", got, want)
	}
	zoom := buildZoomSheet(style.Light.Base)
	if got, want := zoom.Bounds().Size(), image.Pt(2*sheetZoomed, len(contactStates)*sheetZoomed); got != want {
		t.Errorf("zoom sheet = %v, want %v", got, want)
	}

	// The 64 px idle cell sits in the last native column of the first row; its center is
	// plate rather than the sheet background.
	bg := native.NRGBAAt(0, 0)
	if bg.R != style.Dark.Panel.R || bg.G != style.Dark.Panel.G || bg.B != style.Dark.Panel.B || bg.A != 0xff {
		t.Errorf("sheet corner = %+v, want dark panel %s", bg, style.Dark.Panel.Hex())
	}
	cx := (len(iconSizes)-1)*sheetNative + sheetNative/2
	cy := sheetNative / 2
	if got := native.NRGBAAt(cx, cy); got == bg {
		t.Errorf("idle 64 px cell center (%d,%d) still shows the background", cx, cy)
	}

	raw := encodePNG(t, zoom)
	decoded, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode sheet PNG: %v", err)
	}
	if decoded.Bounds().Size() != zoom.Bounds().Size() {
		t.Errorf("decoded sheet size %v, want %v", decoded.Bounds().Size(), zoom.Bounds().Size())
	}
}

// TestContactSheetWritesOptIn writes the four review sheets under FAZAI_TRAY_SHEET_DIR
// (keep it under /tmp/p2-ui/m4/), never to the repository or a default path.
func TestContactSheetWritesOptIn(t *testing.T) {
	dir := os.Getenv("FAZAI_TRAY_SHEET_DIR")
	if dir == "" {
		t.Skip("set FAZAI_TRAY_SHEET_DIR to write the opt-in tray contact sheets")
	}
	files := []struct {
		name string
		img  *image.NRGBA
	}{
		{"tray-contact-native-dark.png", buildNativeSheet(style.Dark.Panel)},
		{"tray-contact-native-light.png", buildNativeSheet(style.Light.Base)},
		{"tray-contact-zoom-dark.png", buildZoomSheet(style.Dark.Panel)},
		{"tray-contact-zoom-light.png", buildZoomSheet(style.Light.Base)},
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create sheet dir %q: %v", dir, err)
	}
	for _, f := range files {
		path := filepath.Join(dir, f.name)
		if err := os.WriteFile(path, encodePNG(t, f.img), 0o644); err != nil {
			t.Fatalf("write %q: %v", path, err)
		}
		t.Logf("wrote %s", path)
	}
	t.Logf("rows: states %v; native rows are state x Yolo (off then on), columns are sizes %v; zoom rows are states, columns are Yolo off then on at %d px",
		contactStates, iconSizes, sheetMaxPx*sheetZoom)
}
