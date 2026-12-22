package main

import (
	"bytes"
	"debug/pe"
	"testing"
)

func TestVersionNumber(t *testing.T) {
	for version, want := range map[string][4]uint16{
		"v0.3.0":                           {0, 3, 0, 0},
		"v1.2.3-4-gabcdef0":                {1, 2, 3, 4},
		"v1.2.3-4-gabcdef0-dirty":          {1, 2, 3, 4},
		"v0.3.0-windows-preview.1":         {0, 3, 0, 0},
		"v0.3.0-windows-preview.1-7-gabc1": {0, 3, 0, 7},
		"v1.2.70000":                       {},
		"7371d3d":                          {},
		"dev":                              {},
	} {
		if got := versionNumber(version); got != want {
			t.Errorf("%s = %v, want %v", version, got, want)
		}
	}
}

func TestObjectIsStableCOFF(t *testing.T) {
	res, err := resources("v1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	for goarch, machine := range map[string]uint16{"amd64": pe.IMAGE_FILE_MACHINE_AMD64, "arm64": pe.IMAGE_FILE_MACHINE_ARM64} {
		obj, err := object(goarch, res)
		if err != nil {
			t.Fatal(err)
		}
		again, _ := object(goarch, res)
		if !bytes.Equal(obj, again) {
			t.Errorf("%s: the same input gave other bytes", goarch)
		}
		f, err := pe.NewFile(bytes.NewReader(obj))
		if err != nil {
			t.Fatalf("%s: %v", goarch, err)
		}
		if f.Machine != machine || len(f.Sections) != 1 || f.Sections[0].Name != ".rsrc" || len(f.Sections[0].Relocs) != len(res) {
			t.Errorf("%s: machine %#x, sections %v", goarch, f.Machine, f.Sections)
		}
	}
	if _, err := object("386", res); err == nil {
		t.Error("an architecture without a relocation type was accepted")
	}
}

func TestObjectRefusesUnsortedResources(t *testing.T) {
	for _, res := range [][]resource{
		{{typ: rtVersion, id: 1}, {typ: rtIcon, id: 1}},
		{{typ: rtIcon, id: 2}, {typ: rtIcon, id: 1}},
		{{typ: rtIcon, id: 1}, {typ: rtIcon, id: 1}},
	} {
		if _, err := object("amd64", res); err == nil {
			t.Errorf("accepted %v", res)
		}
	}
}
