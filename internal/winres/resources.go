package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"regexp"
	"strconv"
	"unicode/utf16"

	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

// iconSides are the sizes Explorer and the taskbar use at 100% to 200% scaling, and its large
// views.
var iconSides = []int{16, 20, 24, 32, 40, 48, 64, 256}

// manifest says fazai runs with the user's own rights and knows Windows 10 and 11. It leaves out
// DPI awareness, which the daemon sets itself and refuses to run without, and the themed
// controls, which the settings window asks for on its own thread.
const manifest = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
<trustInfo xmlns="urn:schemas-microsoft-com:asm.v3"><security><requestedPrivileges>
<requestedExecutionLevel level="asInvoker" uiAccess="false"/>
</requestedPrivileges></security></trustInfo>
<compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1"><application>
<supportedOS Id="{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}"/>
</application></compatibility>
</assembly>
`

// resources are fazai.exe's, in the order object wants.
func resources(version string) ([]resource, error) {
	var res []resource
	le := binary.LittleEndian
	group := le.AppendUint16(nil, 0) // GRPICONDIR: reserved, type icon, count
	group = le.AppendUint16(group, 1)
	group = le.AppendUint16(group, uint16(len(iconSides)))
	for i, side := range iconSides {
		data, err := iconImage(side)
		if err != nil {
			return nil, err
		}
		id := uint32(i + 1)
		res = append(res, resource{rtIcon, id, data})
		group = append(group, byte(side), byte(side), 0, 0) // 256 is written as 0
		group = le.AppendUint16(group, 1)                   // planes
		group = le.AppendUint16(group, 32)                  // bits per pixel
		group = le.AppendUint32(group, uint32(len(data)))
		group = le.AppendUint16(group, uint16(id))
	}
	return append(res,
		resource{rtGroupIcon, 1, group},
		resource{rtVersion, 1, versionInfo(version)},
		resource{rtManifest, 1, []byte(manifest)}), nil
}

// iconImage is the app icon at side pixels: a PNG at 256, as Windows expects there, else a
// bottom-up 32-bit bitmap followed by its (unused, all zero) mask.
func iconImage(side int) ([]byte, error) {
	argb := tray.AppIcon(int32(side)).Data
	if len(argb) != side*side*4 {
		return nil, fmt.Errorf("icon at %d pixels has %d bytes", side, len(argb))
	}
	if side >= 256 {
		img := image.NewNRGBA(image.Rect(0, 0, side, side))
		for i := range side * side {
			p := argb[i*4:]
			img.SetNRGBA(i%side, i/side, color.NRGBA{R: p[1], G: p[2], B: p[3], A: p[0]})
		}
		var b bytes.Buffer
		err := png.Encode(&b, img)
		return b.Bytes(), err
	}
	le := binary.LittleEndian
	b := le.AppendUint32(nil, 40) // BITMAPINFOHEADER
	b = le.AppendUint32(b, uint32(side))
	b = le.AppendUint32(b, uint32(2*side)) // the image and its mask
	b = le.AppendUint16(b, 1)
	b = le.AppendUint16(b, 32)
	b = append(b, make([]byte, 24)...)
	for y := side - 1; y >= 0; y-- {
		for x := range side {
			p := argb[(y*side+x)*4:]
			b = append(b, p[3], p[2], p[1], p[0])
		}
	}
	return append(b, make([]byte, (side+31)/32*4*side)...), nil
}

var (
	releaseNumber = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)`)
	commitsSince  = regexp.MustCompile(`-(\d+)-g[0-9a-f]+(?:-dirty)?$`)
)

// versionNumber turns what git describe prints into Windows' four numbers: major, minor, patch
// and the commits since that tag. Anything else is 0.0.0.0.
func versionNumber(version string) (n [4]uint16) {
	m := releaseNumber.FindStringSubmatch(version)
	if m == nil {
		return n
	}
	parts := m[1:]
	if c := commitsSince.FindStringSubmatch(version); c != nil {
		parts = append(parts, c[1])
	}
	for i, p := range parts {
		v, err := strconv.ParseUint(p, 10, 16)
		if err != nil {
			return [4]uint16{}
		}
		n[i] = uint16(v)
	}
	return n
}

// versionInfo is the VS_VERSIONINFO resource. Task Manager shows FileDescription as the name.
func versionInfo(version string) []byte {
	le := binary.LittleEndian
	n := versionNumber(version)
	fixed := le.AppendUint32(nil, 0xFEEF04BD)
	fixed = le.AppendUint32(fixed, 0x00010000)
	for range 2 { // file version, product version
		fixed = le.AppendUint32(fixed, uint32(n[0])<<16|uint32(n[1]))
		fixed = le.AppendUint32(fixed, uint32(n[2])<<16|uint32(n[3]))
	}
	fixed = le.AppendUint32(fixed, 0x3F)       // valid flags
	fixed = le.AppendUint32(fixed, 0)          // flags
	fixed = le.AppendUint32(fixed, 0x00040004) // Windows NT
	fixed = le.AppendUint32(fixed, 1)          // an application
	fixed = append(fixed, make([]byte, 12)...) // subtype, date

	var strs [][]byte
	for _, s := range [][2]string{
		{"FileDescription", "fazai"},
		{"FileVersion", version},
		{"InternalName", "fazai"},
		{"LegalCopyright", "Copyright (c) 2026 nathabonfim59, MIT License"},
		{"OriginalFilename", "fazai.exe"},
		{"ProductName", "fazai"},
		{"ProductVersion", version},
	} {
		text := utf16z(s[1])
		strs = append(strs, versionBlock(s[0], 1, len(text)/2, text))
	}
	table := versionBlock("040904b0", 1, 0, nil, strs...) // US English, UTF-16
	translation := le.AppendUint16(le.AppendUint16(nil, langEnglishUS), 1200)
	return versionBlock("VS_VERSION_INFO", 0, len(fixed), fixed,
		versionBlock("StringFileInfo", 1, 0, nil, table),
		versionBlock("VarFileInfo", 1, 0, nil, versionBlock("Translation", 0, len(translation), translation)))
}

// versionBlock is the node every part of a version resource is made of: its length, the value's
// length (in characters for text), whether it is text, a key, the value and child nodes, each
// starting on a 4-byte boundary.
func versionBlock(key string, text uint16, valueLen int, value []byte, children ...[]byte) []byte {
	le := binary.LittleEndian
	b := le.AppendUint16(nil, 0)
	b = le.AppendUint16(b, uint16(valueLen))
	b = le.AppendUint16(b, text)
	b = append(b, utf16z(key)...)
	for _, part := range append([][]byte{value}, children...) {
		if len(part) > 0 {
			b = append(b, make([]byte, -len(b)&3)...)
			b = append(b, part...)
		}
	}
	le.PutUint16(b, uint16(len(b)))
	return b
}

// utf16z encodes s as NUL-terminated UTF-16.
func utf16z(s string) []byte {
	var b []byte
	for _, u := range append(utf16.Encode([]rune(s)), 0) {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	return b
}
