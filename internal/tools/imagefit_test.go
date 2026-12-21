package tools

import (
	"math"
	"math/big"
	"testing"
)

// refTileFits is an overflow-free reference for fazai's sizing policy: long edge at most maxEdge
// and ceil(w/28)*ceil(h/28) at most maxTokens, with the product taken in big integers.
func refTileFits(w, h, maxEdge, maxTokens int) bool {
	if max(w, h) > maxEdge {
		return false
	}
	tw := new(big.Int).SetInt64(int64(w/28 + min(1, w%28)))
	th := new(big.Int).SetInt64(int64(h/28 + min(1, h%28)))
	return new(big.Int).Mul(tw, th).Cmp(big.NewInt(int64(maxTokens))) <= 0
}

// refShort is the short edge for a long edge L of an l x s image: L*s/l rounded half to even with
// exact rationals, never below 1.
func refShort(L, s, l int) int {
	q := new(big.Rat).SetFrac(new(big.Int).Mul(big.NewInt(int64(L)), big.NewInt(int64(s))), big.NewInt(int64(l)))
	fl := new(big.Int).Quo(q.Num(), q.Denom()) // q >= 0, so Quo truncates to the floor
	frac := new(big.Rat).Sub(q, new(big.Rat).SetInt(fl))
	switch frac.Cmp(big.NewRat(1, 2)) {
	case 1:
		fl.Add(fl, big.NewInt(1))
	case 0:
		if fl.Bit(0) == 1 {
			fl.Add(fl, big.NewInt(1))
		}
	}
	return max(1, int(fl.Int64()))
}

// refFit scans every long edge from the largest down: the first that fits is the answer.
func refFit(w, h, maxEdge, maxTokens int) (int, int) {
	if refTileFits(w, h, maxEdge, maxTokens) {
		return w, h
	}
	l, s := max(w, h), min(w, h)
	for L := min(l, maxEdge); L >= 1; L-- {
		sh := refShort(L, s, l)
		if refTileFits(L, sh, maxEdge, maxTokens) {
			if w >= h {
				return L, sh
			}
			return sh, L
		}
	}
	return 0, 0
}

func TestImageFits(t *testing.T) {
	for _, c := range []struct {
		w, h, edge, tokens int
		want               bool
	}{
		{1, 1, 1, 1, true},
		{28, 28, 28, 1, true},
		{29, 28, 1280, 1, false},
		{1280, 952, 1280, 1568, true},  // 46x34 = 1564
		{1280, 960, 1280, 1568, false}, // 46x35 = 1610
		{1280, 1024, 1280, 1568, false},
		{1225, 980, 1280, 1568, true}, // 44x35 = 1540
		{1281, 1, 1280, 1568, false},
		{math.MaxInt, math.MaxInt, math.MaxInt, math.MaxInt, false},
		{math.MaxInt, 1, math.MaxInt, math.MaxInt, true},
		{math.MaxInt, 28, math.MaxInt, math.MaxInt/28 + 1, true},
		{math.MaxInt, 29, math.MaxInt, math.MaxInt/28 + 1, false},
	} {
		if got := imageFits(c.w, c.h, c.edge, c.tokens); got != c.want {
			t.Errorf("imageFits(%d, %d, %d, %d) = %v, want %v", c.w, c.h, c.edge, c.tokens, got, c.want)
		}
		if ref := refTileFits(c.w, c.h, c.edge, c.tokens); ref != c.want {
			t.Errorf("reference refTileFits(%d, %d, %d, %d) = %v, want %v", c.w, c.h, c.edge, c.tokens, ref, c.want)
		}
	}
}

func TestFitShortRoundsHalfToEven(t *testing.T) {
	// Every case keeps the precondition 1 <= L <= l and 1 <= s <= l.
	for _, c := range []struct{ L, s, l, want int }{
		{3, 3, 6, 2},            // 1.5 ties up to even
		{5, 3, 6, 2},            // 2.5 ties down to even
		{1270, 1536, 2048, 952}, // 952.5 ties down (the 4:3 fit)
		{1274, 1536, 2048, 956}, // 955.5 ties up
		{1, 1, 2, 1},            // 0.5 rounds to 0, floored to one pixel
		{1280, 1, math.MaxInt32, 1},
		{1307, 1075, 1520, 924},
		{1309, 1075, 1520, 926},
		{1520, 1075, 1520, 1075},
		{math.MaxInt, math.MaxInt - 1, math.MaxInt, math.MaxInt - 1},
		{math.MaxInt - 1, math.MaxInt - 1, math.MaxInt, math.MaxInt - 2}, // (MaxInt-1)^2/MaxInt = MaxInt-2+1/MaxInt
		{math.MaxInt / 2, math.MaxInt, math.MaxInt, math.MaxInt / 2},
	} {
		if got := fitShort(c.L, c.s, c.l); got != c.want {
			t.Errorf("fitShort(%d, %d, %d) = %d, want %d", c.L, c.s, c.l, got, c.want)
		}
		if ref := refShort(c.L, c.s, c.l); ref != c.want {
			t.Errorf("reference refShort(%d, %d, %d) = %d, want %d", c.L, c.s, c.l, ref, c.want)
		}
	}
}

func TestFitImageKnownSizes(t *testing.T) {
	for _, c := range []struct {
		w, h, edge, tokens int
		ww, wh             int
	}{
		// Rounding checks on sizes whose ideal short edge is fractional.
		{1075, 1520, 1568, 1568, 924, 1307},
		{1920, 1080, 1568, 1568, 1456, 819},
		{200, 200, 1568, 1568, 200, 200},
		// fazai's policy: 16:9, 16:10 and 21:9 keep the 1280-wide images.
		{2560, 1440, maxImageEdge, maxImageTokens, 1280, 720},
		{1920, 1200, maxImageEdge, maxImageTokens, 1280, 800},
		{3440, 1440, maxImageEdge, maxImageTokens, 1280, 536},
		// 4:3 and 5:4 shrink below the edge cap to stay in budget.
		{2048, 1536, maxImageEdge, maxImageTokens, 1270, 952},
		{1280, 960, maxImageEdge, maxImageTokens, 1270, 952},
		{1280, 1024, maxImageEdge, maxImageTokens, 1225, 980},
		{1024, 1280, maxImageEdge, maxImageTokens, 980, 1225},
		// Squares: 39x39 tiles.
		{1600, 1600, maxImageEdge, maxImageTokens, 1092, 1092},
		{math.MaxInt, math.MaxInt, maxImageEdge, maxImageTokens, 1092, 1092},
		// Slivers keep one pixel on the short edge.
		{math.MaxInt, 1, maxImageEdge, maxImageTokens, 1280, 1},
		{1, math.MaxInt, maxImageEdge, maxImageTokens, 1, 1280},
		// No upscale: anything that fits is returned as is.
		{1, 1, maxImageEdge, maxImageTokens, 1, 1},
		{480, 300, maxImageEdge, maxImageTokens, 480, 300},
		{1092, 1092, maxImageEdge, maxImageTokens, 1092, 1092},
		// Only the edge binds when the token budget is unbounded.
		{5000, 4000, maxImageEdge, math.MaxInt, 1280, 1024},
		{5000, 4000, math.MaxInt, math.MaxInt, 5000, 4000},
	} {
		w, h, err := fitImage(c.w, c.h, c.edge, c.tokens)
		if err != nil || w != c.ww || h != c.wh {
			t.Errorf("fitImage(%d, %d, %d, %d) = %dx%d, %v; want %dx%d", c.w, c.h, c.edge, c.tokens, w, h, err, c.ww, c.wh)
		}
	}
}

// The search agrees with a brute-force scan over a sweep of monitor-like and odd sizes: the
// result fits, never exceeds the source, keeps the reference rounding and is the largest fit.
func TestFitImageMatchesReferenceSweep(t *testing.T) {
	sizes := [][2]int{{7, 3}, {1281, 1}, {1, 5000}, {5000, 1}, {1440, 2560}, {1200, 1920}, {2560, 2048}}
	for w := 1100; w <= 1400; w += 7 {
		for h := 700; h <= 1400; h += 13 {
			sizes = append(sizes, [2]int{w, h})
		}
	}
	for _, sz := range sizes {
		w, h, err := fitImage(sz[0], sz[1], maxImageEdge, maxImageTokens)
		if err != nil {
			t.Fatalf("fitImage(%d, %d): %v", sz[0], sz[1], err)
		}
		rw, rh := refFit(sz[0], sz[1], maxImageEdge, maxImageTokens)
		if w != rw || h != rh {
			t.Errorf("fitImage(%d, %d) = %dx%d, reference %dx%d", sz[0], sz[1], w, h, rw, rh)
		}
		if w > sz[0] || h > sz[1] || !refTileFits(w, h, maxImageEdge, maxImageTokens) {
			t.Errorf("fitImage(%d, %d) = %dx%d upscales or is over budget", sz[0], sz[1], w, h)
		}
	}
}

// At integer extremes the result still fits under exact arithmetic and one more pixel on the long
// edge (with its rounded short edge) does not.
func TestFitImageExtremes(t *testing.T) {
	for _, c := range [][4]int{
		{math.MaxInt, math.MaxInt, math.MaxInt, math.MaxInt},
		{math.MaxInt, math.MaxInt - 1, math.MaxInt, math.MaxInt},
		{math.MaxInt, 3, math.MaxInt, 1},
		{math.MaxInt, math.MaxInt, 1, 1},
		{math.MaxInt, math.MaxInt / 2, math.MaxInt32, 1 << 20},
	} {
		w, h, err := fitImage(c[0], c[1], c[2], c[3])
		if err != nil {
			t.Fatalf("fitImage%v: %v", c, err)
		}
		if w < 1 || h < 1 || w > c[0] || h > c[1] || !refTileFits(w, h, c[2], c[3]) {
			t.Fatalf("fitImage%v = %dx%d does not fit", c, w, h)
		}
		l, s := max(c[0], c[1]), min(c[0], c[1])
		L := max(w, h)
		if L < min(l, c[2]) {
			nl := L + 1
			ns := refShort(nl, s, l)
			if refTileFits(nl, ns, c[2], c[3]) {
				t.Fatalf("fitImage%v = %dx%d is not the largest fit: %dx%d also fits", c, w, h, nl, ns)
			}
		}
	}
}

func TestFitImageInvalid(t *testing.T) {
	for _, c := range [][4]int{
		{0, 1, 1280, 1568},
		{1, 0, 1280, 1568},
		{-5, 10, 1280, 1568},
		{math.MinInt, math.MinInt, 1280, 1568},
		{10, 10, 0, 1568},
		{10, 10, 1280, 0},
		{10, 10, -1, -1},
	} {
		if w, h, err := fitImage(c[0], c[1], c[2], c[3]); err == nil {
			t.Errorf("fitImage%v = %dx%d, want an error", c, w, h)
		}
	}
}
