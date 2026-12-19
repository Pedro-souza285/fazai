package layout_test

import (
	"math"
	"testing"

	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

func TestParseEdge(t *testing.T) {
	for in, want := range map[string]layout.Edge{"top": layout.EdgeTop, "bottom": layout.EdgeBottom, "": layout.EdgeTop, "left": layout.EdgeTop} {
		if got := layout.ParseEdge(in); got != want {
			t.Errorf("ParseEdge(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestIslandAndBannerOuterHeightsAreTheTokens(t *testing.T) {
	if h := layout.Height(layout.Island, 999, 0); h != style.IslandH {
		t.Errorf("island = %d, want %d", h, style.IslandH)
	}
	if h := layout.Height(layout.Banner, 999, 0); h != style.BannerH {
		t.Errorf("banner = %d, want %d", h, style.BannerH)
	}
	if h := layout.HeaderHeight(layout.Island) + 2*layout.Border; h != style.IslandH {
		t.Errorf("island header + border = %d", h)
	}
	if h := layout.HeaderHeight(layout.Banner) + 2*layout.Border; h != style.BannerH {
		t.Errorf("banner header + border = %d", h)
	}
	if layout.HeaderHeight(layout.Panel) != style.CapsuleHeaderH {
		t.Errorf("panel header = %d", layout.HeaderHeight(layout.Panel))
	}
}

func TestPanelWidthIsWithinTokensAndBoundedByOutput(t *testing.T) {
	if w := layout.Width(layout.Panel, 0); w < style.PanelMinW || w > style.PanelMaxW {
		t.Errorf("panel on unknown output = %d", w)
	}
	if w := layout.Width(layout.Panel, 1920); w < style.PanelMinW || w > style.PanelMaxW {
		t.Errorf("panel on 1920 = %d", w)
	}
	for _, out := range []int{400, 300, 200, 50} {
		w := layout.Width(layout.Panel, out)
		if w > max(out-2*layout.OutputInset, layout.MinWidth) || w < layout.MinWidth {
			t.Errorf("panel on %d = %d, want bounded by the output", out, w)
		}
	}
	if layout.Width(layout.Hidden, 1920) != 0 {
		t.Error("hidden has width")
	}
	if !(layout.Width(layout.Island, 1920) < layout.Width(layout.Banner, 1920)) {
		t.Error("island should be narrower than banner")
	}
}

func TestPanelHeightIsBounded(t *testing.T) {
	if h := layout.Height(layout.Panel, 200, 1080); h != 200+2*layout.Border {
		t.Errorf("panel 200 = %d", h)
	}
	if h := layout.Height(layout.Panel, 5000, 1000); h > 600 {
		t.Errorf("tall panel on 1000 = %d, want at most 60%%", h)
	}
	if h := layout.Height(layout.Panel, 0, 0); h < style.CapsuleHeaderH {
		t.Errorf("empty panel = %d, want at least a header", h)
	}
	if h := layout.Height(layout.Panel, 5000, 10); h < style.CapsuleHeaderH {
		t.Errorf("tiny output panel = %d, want at least a header", h)
	}
}

func TestPadPutsTheCapsuleAtTheEdgeMargin(t *testing.T) {
	top := layout.Pad(layout.EdgeTop)
	if top.Top != style.HUDMarginTop || top.Bottom != layout.ShadowPad || top.Side != layout.ShadowPad {
		t.Errorf("top pad = %+v", top)
	}
	bottom := layout.Pad(layout.EdgeBottom)
	if bottom.Bottom != style.HUDMarginBottom || bottom.Top != layout.ShadowPad {
		t.Errorf("bottom pad = %+v", bottom)
	}
}

func TestRoundOutCoversTheCapsule(t *testing.T) {
	r := layout.RoundOut(24.4, 12.6, 240.2, 39.5)
	if r != (layout.Rect{X: 24, Y: 12, W: 241, H: 41}) {
		t.Errorf("round out = %+v", r)
	}
	for _, bad := range [][4]float64{{0, 0, 0, 10}, {0, 0, 10, -1}, {math.NaN(), 0, 1, 1}, {0, math.Inf(1), 1, 1}} {
		if r := layout.RoundOut(bad[0], bad[1], bad[2], bad[3]); !r.Empty() {
			t.Errorf("round out %v = %+v, want empty", bad, r)
		}
	}
}
