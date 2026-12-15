package layout

import (
	"bytes"
	"image"
)

const lumaNoiseTol = 10

// ChangeReason classifies why the fast layout gate invalidated a cached scene.
type ChangeReason string

const (
	StableScene     ChangeReason = ""
	ReasonFrame     ChangeReason = "frame_dimensions"
	ReasonEmpty     ChangeReason = "empty_scene"
	ReasonTaskbar   ChangeReason = "taskbar_apps"
	ReasonTitleBar  ChangeReason = "title_bar"
	ReasonBorder    ChangeReason = "window_border"
	ReasonOutside   ChangeReason = "outside_content"
	ReasonPopupBox  ChangeReason = "in_content_popup"
	ReasonPopupDim  ChangeReason = "modal_dim"
	ReasonPopupIcon ChangeReason = "popup_close_glyph"
)

// Stable reports whether the window layout in scene still holds between prev
// and curr without running the layout provider. It operates strictly on luma
// bytes in O(pixels) with SIMD row skips and zero heap allocations.
func Stable(prev, curr *image.Gray, active image.Rectangle, scene Scene) (bool, ChangeReason) {
	if prev == nil || curr == nil || prev.Bounds() != curr.Bounds() {
		return false, ReasonFrame
	}
	if prev == curr {
		return true, StableScene
	}
	area := active.Intersect(curr.Bounds())
	if area.Empty() {
		return false, ReasonFrame
	}
	work := area
	if !scene.Taskbar.Empty() {
		tb := scene.Taskbar.Intersect(area)
		if !tb.Empty() {
			// Signal 1: Taskbar application area (exclude Start button & right clock/IME tray).
			leftSkip := min(48, tb.Dx()/10)
			rightSkip := min(280, tb.Dx()/4)
			appStrip := image.Rect(tb.Min.X+leftSkip, tb.Min.Y, tb.Max.X-rightSkip, tb.Max.Y)
			if !appStrip.Empty() && stripChanged(prev, curr, appStrip, 14, 0.002) {
				return false, ReasonTaskbar
			}
			if tb.Min.Y > area.Min.Y && tb.Max.Y == area.Max.Y {
				work.Max.Y = tb.Min.Y
			}
		}
	}
	if len(scene.Windows) == 0 {
		if rectHasDelta(prev, curr, work, lumaNoiseTol) {
			return false, ReasonEmpty
		}
		return true, StableScene
	}

	// Signal 2a & 2b: Window skeleton (unoccluded title bars and outer 2px borders).
	for i, w := range scene.Windows {
		if !w.Title.Empty() {
			if unoccludedChanged(prev, curr, w.Title.Intersect(work), i, scene.Windows, lumaNoiseTol, 1) {
				return false, ReasonTitleBar
			}
		}
		// Check 2px border strips on floating sides strictly inside work (never treat
		// maximized screen/taskbar boundaries inside Content as floating borders).
		b := w.Bounds.Intersect(work)
		if b.Empty() {
			continue
		}
		minHits := 12
		if b.Dx() < 200 || b.Dy() < 200 {
			minHits = 1
		}
		var edges [4]image.Rectangle
		if b.Min.Y > work.Min.Y {
			edges[0] = image.Rect(b.Min.X, b.Min.Y-1, b.Max.X, min(work.Max.Y, b.Min.Y+1))
		}
		if b.Max.Y < work.Max.Y {
			edges[1] = image.Rect(b.Min.X, max(work.Min.Y, b.Max.Y-1), b.Max.X, b.Max.Y+1)
		}
		if b.Min.X > work.Min.X {
			edges[2] = image.Rect(b.Min.X-1, b.Min.Y, min(work.Max.X, b.Min.X+1), b.Max.Y)
		}
		if b.Max.X < work.Max.X {
			edges[3] = image.Rect(max(work.Min.X, b.Max.X-1), b.Min.Y, b.Max.X+1, b.Max.Y)
		}
		for _, edge := range edges {
			if !edge.Empty() && unoccludedChanged(prev, curr, edge, i, scene.Windows, lumaNoiseTol, minHits) {
				return false, ReasonBorder
			}
		}
	}

	// Precompute unobstructed-body bitmask once (max 64 windows) for O(1) inner-loop checks.
	var readableMask uint64
	for i, w := range scene.Windows {
		if i < 64 && !w.Fragment && !w.Content.Empty() && !isCoveredByAny(i, w, scene.Windows) {
			readableMask |= 1 << i
		}
	}

	// Signal 2c: Changes strictly outside all full-visibility content/scrollbar rects.
	if outsideContentChanged(prev, curr, work, scene.Windows, readableMask) {
		return false, ReasonOutside
	}

	// Signal 3: In-content modal popup / dialog signature.
	pCurr := plane{curr, work}
	pPrev := plane{prev, work}
	for i, w := range scene.Windows {
		if i >= 64 || (readableMask&(1<<i)) == 0 {
			continue
		}
		c := w.Content.Intersect(work)
		if c.Empty() {
			continue
		}
		if reason := checkInContentPopup(pPrev, pCurr, c); reason != StableScene {
			return false, reason
		}
	}
	return true, StableScene
}

func isCoveredByAny(idx int, w Candidate, all []Candidate) bool {
	for j, other := range all {
		if j != idx && (covers(other, w) || (w.Bounds.Overlaps(other.Bounds) && !covers(w, other))) {
			return true
		}
	}
	return false
}

func coveredPoint(x, y, idx int, all []Candidate) bool {
	w := all[idx]
	pt := image.Pt(x, y)
	for j, other := range all {
		if j != idx && covers(other, w) && pt.In(other.Bounds) {
			return true
		}
	}
	return false
}

func rectHasDelta(a, b *image.Gray, r image.Rectangle, tol int) bool {
	dx := r.Dx()
	for y := r.Min.Y; y < r.Max.Y; y++ {
		pa := a.Pix[a.PixOffset(r.Min.X, y) : a.PixOffset(r.Min.X, y)+dx]
		pb := b.Pix[b.PixOffset(r.Min.X, y) : b.PixOffset(r.Min.X, y)+dx]
		if bytes.Equal(pa, pb) {
			continue
		}
		for i := 0; i < dx; i++ {
			d := int(pa[i]) - int(pb[i])
			if d < -tol || d > tol {
				return true
			}
		}
	}
	return false
}

func stripChanged(a, b *image.Gray, r image.Rectangle, tol int, minRatio float64) bool {
	dx := r.Dx()
	area := dx * r.Dy()
	if area <= 0 {
		return false
	}
	thresh := max(1, int(float64(area)*minRatio))
	hits := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		pa := a.Pix[a.PixOffset(r.Min.X, y) : a.PixOffset(r.Min.X, y)+dx]
		pb := b.Pix[b.PixOffset(r.Min.X, y) : b.PixOffset(r.Min.X, y)+dx]
		if bytes.Equal(pa, pb) {
			continue
		}
		for i := 0; i < dx; i++ {
			d := int(pa[i]) - int(pb[i])
			if d < -tol || d > tol {
				hits++
				if hits >= thresh {
					return true
				}
			}
		}
	}
	return false
}

func unoccludedChanged(a, b *image.Gray, r image.Rectangle, idx int, all []Candidate, tol, minHits int) bool {
	if r.Empty() {
		return false
	}
	dx := r.Dx()
	hasCover := false
	for j, other := range all {
		if j != idx && covers(other, all[idx]) && other.Bounds.Overlaps(r) {
			hasCover = true
			break
		}
	}
	hits := 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		pa := a.Pix[a.PixOffset(r.Min.X, y) : a.PixOffset(r.Min.X, y)+dx]
		pb := b.Pix[b.PixOffset(r.Min.X, y) : b.PixOffset(r.Min.X, y)+dx]
		if bytes.Equal(pa, pb) {
			continue
		}
		for i := 0; i < dx; i++ {
			d := int(pa[i]) - int(pb[i])
			if d >= -tol && d <= tol {
				continue
			}
			if hasCover && coveredPoint(r.Min.X+i, y, idx, all) {
				continue
			}
			hits++
			if hits >= minHits {
				return true
			}
		}
	}
	return false
}

// outsideContentChanged scans the work area at stride 2 for changed pixels that
// do not belong to any unobstructed window's content or scrollbar area.
func outsideContentChanged(a, b *image.Gray, work image.Rectangle, wins []Candidate, readableMask uint64) bool {
	dx := work.Dx()
	step, minHits := 2, 24
	if dx < 256 || work.Dy() < 256 {
		step, minHits = 1, 1
	}
	hits := 0
	for y := work.Min.Y; y < work.Max.Y; y += step {
		pa := a.Pix[a.PixOffset(work.Min.X, y) : a.PixOffset(work.Min.X, y)+dx]
		pb := b.Pix[b.PixOffset(work.Min.X, y) : b.PixOffset(work.Min.X, y)+dx]
		if bytes.Equal(pa, pb) {
			continue
		}
		for i := 0; i < dx; {
			x := work.Min.X + i
			if skipTo := readableSpanEnd(x, y, wins, readableMask); skipTo > x {
				// Align next offset past this readable window body.
				next := skipTo - work.Min.X
				if step == 2 && next&1 != 0 {
					next++
				}
				i = next
				continue
			}
			d := int(pa[i]) - int(pb[i])
			if d < -lumaNoiseTol || d > lumaNoiseTol {
				hits++
				if hits >= minHits {
					return true
				}
			}
			i += step
		}
	}
	return false
}

func readableSpanEnd(x, y int, wins []Candidate, readableMask uint64) int {
	pt := image.Pt(x, y)
	for i, w := range wins {
		if i >= 64 || (readableMask&(1<<i)) == 0 {
			continue
		}
		if pt.In(w.Content) {
			return w.Content.Max.X
		}
		if !w.Vertical.Empty() && pt.In(w.Vertical) {
			return w.Vertical.Max.X
		}
		if !w.Horizontal.Empty() && pt.In(w.Horizontal) {
			return w.Horizontal.Max.X
		}
	}
	return 0
}

// checkInContentPopup inspects a changed content region for generic modal popup
// signatures: a newly formed 4-sided high-contrast box, a sudden modal backdrop
// dim, or a newly appeared close button glyph in the upper-right of the diff box.
func checkInContentPopup(pPrev, pCurr plane, c image.Rectangle) ChangeReason {
	dx := c.Dx()
	x0, y0, x1, y1 := c.Max.X, c.Max.Y, c.Min.X, c.Min.Y
	changed := 0
	var prevSum, currSum int64
	sampled := 0
	for y := c.Min.Y; y < c.Max.Y; y += 2 {
		pa := pPrev.Pix[pPrev.PixOffset(c.Min.X, y) : pPrev.PixOffset(c.Min.X, y)+dx]
		pb := pCurr.Pix[pCurr.PixOffset(c.Min.X, y) : pCurr.PixOffset(c.Min.X, y)+dx]
		sampleRow := ((y - c.Min.Y) & 7) == 0
		if bytes.Equal(pa, pb) {
			if sampleRow {
				for i := 0; i < dx; i += 8 {
					v := int64(pa[i])
					prevSum += v
					currSum += v
					sampled++
				}
			}
			continue
		}
		for i := 0; i < dx; i += 2 {
			if sampleRow && (i&7) == 0 {
				prevSum += int64(pa[i])
				currSum += int64(pb[i])
				sampled++
			}
			d := int(pa[i]) - int(pb[i])
			if d >= -lumaNoiseTol && d <= lumaNoiseTol {
				continue
			}
			changed++
			x := c.Min.X + i
			if x < x0 {
				x0 = x
			}
			if x+2 > x1 {
				x1 = min(c.Max.X, x+2)
			}
			if y < y0 {
				y0 = y
			}
			y1 = min(c.Max.Y, y+2)
		}
	}
	if changed == 0 {
		return StableScene
	}
	diffBox := image.Rect(x0, y0, x1, y1)
	if diffBox.Dx() < 160 || diffBox.Dy() < 80 {
		return StableScene
	}

	// Signature 3a: Modal backdrop dimming (large area darkened noticeably).
	// changed counts stride-2 samples (~1/4 of area).
	areaSamples := max(1, (c.Dx()/2)*(c.Dy()/2))
	if sampled > 0 && changed*100 > areaSamples*35 {
		prevMean := prevSum / int64(sampled)
		currMean := currSum / int64(sampled)
		if prevMean >= 80 && prevMean-currMean >= 20 {
			return ReasonPopupDim
		}
	}

	// Signature 3b: Closed 4-sided high-contrast rectangular border newly formed on diffBox.
	if hasClosedBox(pCurr, diffBox) && !hasClosedBox(pPrev, diffBox) {
		return ReasonPopupBox
	}

	// Signature 3c: Newly appeared close glyph 'X' near the top-right of diffBox.
	topRight := image.Rect(
		max(c.Min.X+8, diffBox.Max.X-52),
		max(c.Min.Y+7, diffBox.Min.Y+4),
		min(c.Max.X-8, diffBox.Max.X-4),
		min(c.Max.Y-6, min(diffBox.Max.Y-6, diffBox.Min.Y+44)),
	)
	for y := topRight.Min.Y; y < topRight.Max.Y; y++ {
		for x := topRight.Min.X; x < topRight.Max.X; x++ {
			if pCurr.closeGlyph(x, y) && !pPrev.closeGlyph(x, y) {
				return ReasonPopupIcon
			}
		}
	}
	return StableScene
}

// hasClosedBox checks whether all four sides of b form strong straight luma edges
// (consistent with a floating modal/dialog frame, unlike scrolled text).
func hasClosedBox(p plane, b image.Rectangle) bool {
	if b.Min.X <= p.Min.X+1 || b.Max.X >= p.Max.X-1 || b.Min.Y <= p.Min.Y+1 || b.Max.Y >= p.Max.Y-1 {
		return false
	}
	if b.Dx() < 160 || b.Dy() < 80 {
		return false
	}
	// Require strong edge continuity (>= 65%) on all four sides (allowing 1px offset).
	horizOK := func(y int) bool {
		for _, off := range [3]int{0, 1, -1} {
			yy := y + off
			if yy <= p.Min.Y || yy >= p.Max.Y {
				continue
			}
			hits := 0
			rowA := p.Pix[p.PixOffset(b.Min.X+6, yy-1):]
			rowB := p.Pix[p.PixOffset(b.Min.X+6, yy):]
			span := b.Dx() - 12
			for i := 0; i < span; i++ {
				if abs(int(rowB[i])-int(rowA[i])) >= 16 {
					hits++
				}
			}
			if hits*100 >= span*65 {
				return true
			}
		}
		return false
	}
	vertOK := func(x int) bool {
		for _, off := range [3]int{0, 1, -1} {
			xx := x + off
			if xx <= p.Min.X || xx >= p.Max.X {
				continue
			}
			hits := 0
			span := b.Dy() - 12
			pos := p.PixOffset(xx, b.Min.Y+6)
			for i := 0; i < span; i++ {
				if abs(int(p.Pix[pos])-int(p.Pix[pos-1])) >= 16 {
					hits++
				}
				pos += p.Stride
			}
			if hits*100 >= span*65 {
				return true
			}
		}
		return false
	}
	return horizOK(b.Min.Y) && horizOK(b.Max.Y) && vertOK(b.Min.X) && vertOK(b.Max.X)
}
