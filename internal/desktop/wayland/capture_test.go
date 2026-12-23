//go:build linux

package wayland

import (
	"image"
	"image/color"
	"strings"
	"testing"
)

// The same picture as each transform stores it in the framebuffer, checked against what grim shows
// for a headless sway output. The displayed picture is always
//
//	A B C
//	D E F
//
// because orientImage must undo whatever the output does.
func TestOrientImageUndoesTheOutputTransform(t *testing.T) {
	const want = "ABC/DEF"
	for _, c := range []struct {
		name      string
		transform Transform
		buffer    string
	}{
		{"normal", WlTransformNormal, "ABC/DEF"},
		{"90", WlTransform90, "CF/BE/AD"},
		{"180", WlTransform180, "FED/CBA"},
		{"270", WlTransform270, "DA/EB/FC"},
		{"flipped", WlTransformFlipped, "CBA/FED"},
		{"flipped-90", WlTransformFlipped90, "AD/BE/CF"},
		{"flipped-180", WlTransformFlipped180, "DEF/ABC"},
		{"flipped-270", WlTransformFlipped270, "FC/EB/DA"},
	} {
		if got := letters(orientImage(letterImage(c.buffer), c.transform)); got != want {
			t.Errorf("%s: shows %s, want %s", c.name, got, want)
		}
	}
}

// letterImage makes an image with one pixel per letter, rows separated by slashes.
func letterImage(s string) *image.RGBA {
	rows := strings.Split(s, "/")
	img := image.NewRGBA(image.Rect(0, 0, len(rows[0]), len(rows)))
	for y, row := range rows {
		for x := range row {
			img.SetRGBA(x, y, color.RGBA{R: row[x], A: 0xff})
		}
	}
	return img
}

func letters(img *image.RGBA) string {
	var rows []string
	for y := 0; y < img.Bounds().Dy(); y++ {
		row := make([]byte, img.Bounds().Dx())
		for x := range row {
			row[x] = img.RGBAAt(x, y).R
		}
		rows = append(rows, string(row))
	}
	return strings.Join(rows, "/")
}
