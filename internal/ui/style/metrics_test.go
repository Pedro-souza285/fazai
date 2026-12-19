package style

import "testing"

func TestSpacingIsOnTheGrid(t *testing.T) {
	for _, v := range []int{Space2, Space4, Space8, Space12, Space16, Space24, Space32, Space48} {
		if v%2 != 0 {
			t.Errorf("spacing step %d is off the grid", v)
		}
	}
}

func TestCapsuleGrammar(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  int
		want int
	}{
		{"IslandH", IslandH, 40},
		{"BannerH", BannerH, 44},
		{"CapsuleHeaderH", CapsuleHeaderH, 36},
		{"CapsuleRowH", CapsuleRowH, 44},
		{"CloseTarget", CloseTarget, 28},
		{"StatusDot", StatusDot, 8},
		{"PanelMinW", PanelMinW, 360},
		{"PanelMaxW", PanelMaxW, 420},
		{"HUDMarginTop", HUDMarginTop, 12},
		{"HUDMarginBottom", HUDMarginBottom, 24},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %d, want %d", tc.name, tc.got, tc.want)
		}
	}
	if PanelMinW > PanelMaxW {
		t.Errorf("panel bounds inverted: %d..%d", PanelMinW, PanelMaxW)
	}
}

// Inner radii are concentric: shell minus inset, matching the named scale steps.
func TestConcentricRadii(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  int
		want int
	}{
		{"chip", RadiusCapsuleChip, RadiusXL},
		{"row", RadiusCapsuleRow, RadiusLG},
		{"button", RadiusCapsuleButton, RadiusMD},
	} {
		if tc.got != tc.want {
			t.Errorf("%s radius = %d, want %d", tc.name, tc.got, tc.want)
		}
	}
	for _, tc := range []struct {
		got   int
		inset int
	}{
		{RadiusCapsuleChip, CapsuleChipInset},
		{RadiusCapsuleRow, CapsuleRowInset},
		{RadiusCapsuleButton, CapsuleButtonInset},
	} {
		if RadiusCapsule-tc.inset != tc.got {
			t.Errorf("radius %d is not shell - inset %d", tc.got, tc.inset)
		}
	}
}

func TestTypeScale(t *testing.T) {
	scale := []TypeSpec{TypeHeadline, TypeDisplay, TypeBody, TypeTitle, TypeStrong,
		TypeRowTitle, TypeDescription, TypeMeta, TypeMono}
	sizes := map[int]bool{}
	for _, ty := range scale {
		sizes[ty.Size] = true
		if ty.Line < ty.Size {
			t.Errorf("%+v has line height below its size", ty)
		}
		if ty.Weight < 400 || ty.Weight > 700 {
			t.Errorf("%+v weight off scale", ty)
		}
	}
	// Six sizes only: hierarchy comes from weight and color, not new sizes.
	for _, want := range []int{22, 18, 14, 13, 12, 11} {
		if !sizes[want] {
			t.Errorf("type scale is missing size %d", want)
		}
	}
	if len(sizes) != 6 {
		t.Errorf("type scale must have exactly six sizes, got %d", len(sizes))
	}
}
