package tools

import (
	"fmt"
	"math/bits"
)

// maxImageTokens is fazai's conservative per-image budget in visual tokens, estimated as
// ceil(w/28)*ceil(h/28). The edge cap alone is not enough: a 4:3 monitor scaled to 1280x960 is
// estimated at 46x35 = 1610. Keeping images under the budget keeps them small enough that the
// model should see exactly the pixels fazai maps its coordinates from.
const maxImageTokens = 1568

// imageTile is the side, in pixels, of one visual-token tile in the estimate.
const imageTile = 28

// imageTiles is ceil(n/imageTile) for n >= 1, written so it cannot overflow at MaxInt.
func imageTiles(n int) int { return (n-1)/imageTile + 1 }

// imageFits reports whether a w x h image (both >= 1) meets the edge cap and the token budget.
// Tiles are compared by division (tw <= floor(maxTokens/th) exactly when tw*th <= maxTokens), so
// no product can overflow, even for maxTokens = MaxInt.
func imageFits(w, h, maxEdge, maxTokens int) bool {
	return max(w, h) <= maxEdge && imageTiles(w) <= maxTokens/imageTiles(h)
}

// fitImage returns the largest aspect-preserving size, no larger than w x h, whose long edge is
// at most maxEdge and whose token estimate is at most maxTokens. A size that already fits is
// returned unchanged, so it never upscales. The short edge is the exact L*short/long rounded half
// to even (at least one pixel). Every argument must be positive.
func fitImage(w, h, maxEdge, maxTokens int) (int, int, error) {
	if w < 1 || h < 1 || maxEdge < 1 || maxTokens < 1 {
		return 0, 0, fmt.Errorf("fit image: invalid size %dx%d for edge %d and %d tokens", w, h, maxEdge, maxTokens)
	}
	if imageFits(w, h, maxEdge, maxTokens) {
		return w, h, nil
	}
	long, short := max(w, h), min(w, h)
	// fits(L) is monotone: a longer L never has a shorter short edge. L = 1 gives 1x1, one tile
	// under any positive budget and edge, so lo always fits. When hi fits it is the answer;
	// otherwise the search keeps lo fitting and hi not.
	lo, hi := 1, min(long, maxEdge)
	if imageFits(hi, fitShort(hi, short, long), maxEdge, maxTokens) {
		lo = hi
	}
	for hi-lo > 1 {
		mid := lo + (hi-lo)/2
		if imageFits(mid, fitShort(mid, short, long), maxEdge, maxTokens) {
			lo = mid
		} else {
			hi = mid
		}
	}
	s := fitShort(lo, short, long)
	if w >= h {
		return lo, s, nil
	}
	return s, lo, nil
}

// fitShort is the short edge of an l x s image scaled to long edge L: L*s/l rounded half to even
// in exact 128-bit arithmetic, at least 1. With 1 <= L <= l and 1 <= s <= l it never exceeds s.
func fitShort(L, s, l int) int {
	hi, lo := bits.Mul64(uint64(L), uint64(s))
	// hi < l because L*s <= l*l < 2^63*l, so Div64 cannot panic.
	q, r := bits.Div64(hi, lo, uint64(l))
	// r < l <= MaxInt, so 2r fits in a uint64.
	if twice := 2 * r; twice > uint64(l) || (twice == uint64(l) && q&1 == 1) {
		q++
	}
	// q <= s <= MaxInt: rounding L*s/l <= s up never passes the integer s.
	return max(1, int(q))
}
