package layout

import "image"

// DetectTaskbar locates the standard Windows bottom taskbar using its narrow
// right-edge Show Desktop divider, which stays visible even on black consoles.
func DetectTaskbar(g *image.Gray, active image.Rectangle) image.Rectangle {
	p := plane{g, active.Intersect(g.Bounds())}
	return p.taskbar()
}

// RefineScene applies generic (non-app-specific) pixel-level geometric refinement
// to coarse window candidates (such as VLM detections):
//   - ensures taskbar bounds and work area;
//   - snaps coarse edges to screen/taskbar bounds or strong straight luma edges;
//   - infers titleBar, scrollBar, content, dense-console hint, and label OCR box;
//   - marks non-maximized screen-edge-clipped windows as Fragment.
func RefineScene(g *image.Gray, active image.Rectangle, raw Scene) Scene {
	area := active.Intersect(g.Bounds())
	if area.Empty() {
		return Scene{}
	}
	p := plane{g, area}
	tb := raw.Taskbar.Intersect(area)
	if tb.Empty() {
		tb = p.taskbar()
	}
	work := area
	if !tb.Empty() && tb.Min.Y > area.Min.Y && tb.Max.Y == area.Max.Y {
		work.Max.Y = tb.Min.Y
	}
	wp := plane{g, work}
	out := Scene{
		Taskbar: tb,
		Windows: make([]Candidate, 0, len(raw.Windows)),
	}
	for _, c := range raw.Windows {
		r := c.Bounds.Intersect(work)
		if r.Dx() < 40 || r.Dy() < 32 {
			continue
		}
		refined := wp.refineCandidate(c, r)
		if !refined.Bounds.Empty() && refined.Bounds.In(area) {
			out.Windows = append(out.Windows, refined)
		}
	}
	return out
}

func (p plane) refineCandidate(c Candidate, r image.Rectangle) Candidate {
	const snapEdge = 18
	const snapTaskbar = 22
	const search = 36

	x0, y0, x1, y1 := r.Min.X, r.Min.Y, r.Max.X, r.Max.Y
	if c.Maximized {
		x0, y0, x1, y1 = p.Min.X, p.Min.Y, p.Max.X, p.Max.Y
	} else {
		if x0-p.Min.X <= snapEdge {
			x0 = p.Min.X
		}
		if y0-p.Min.Y <= snapEdge {
			y0 = p.Min.Y
		}
		if p.Max.X-x1 <= snapEdge {
			x1 = p.Max.X
		}
		if abs(p.Max.Y-y1) <= snapTaskbar {
			y1 = p.Max.Y
		}
		// Snap floating edges to strongest straight luma discontinuity within +-search px.
		if y0 > p.Min.Y {
			y0 = p.snapHorizontal(y0, x0, x1, search)
		}
		if y1 < p.Max.Y {
			y1 = p.snapHorizontal(y1, x0, x1, search)
		}
		if x0 > p.Min.X {
			x0 = p.snapVertical(x0, y0, y1, search)
		}
		if x1 < p.Max.X {
			x1 = p.snapVertical(x1, y0, y1, search)
		}
	}
	if x1 <= x0+20 || y1 <= y0+20 {
		return Candidate{}
	}
	bounds := image.Rect(x0, y0, x1, y1)
	isMax := c.Maximized || (x0 == p.Min.X && y0 == p.Min.Y && x1 == p.Max.X && y1 == p.Max.Y)
	clipped := !isMax && (x0 == p.Min.X || y0 == p.Min.Y || x1 == p.Max.X || y1 == p.Max.Y)

	res := c
	res.Bounds = bounds
	res.Maximized = isMax
	res.Fragment = c.Fragment || clipped
	if res.Source == "" {
		res.Source = "model"
	}

	// Infer title bar height if not supplied.
	title := c.Title.Intersect(bounds)
	if title.Empty() {
		th := p.inferTitleHeight(bounds)
		if th > 0 && bounds.Min.Y+th < bounds.Max.Y {
			title = image.Rect(bounds.Min.X, bounds.Min.Y, bounds.Max.X, bounds.Min.Y+th)
		}
	}
	res.Title = title

	// Derive readable body, scrollbars, dense console hint, and title OCR label box.
	inset := 0
	if bounds.Min.Y > p.Min.Y {
		inset = 1
	}
	if !res.Fragment && !title.Empty() {
		bodyTop := title.Max.Y
		body := image.Rect(bounds.Min.X+inset, bodyTop, bounds.Max.X-inset, bounds.Max.Y-inset)
		if !body.Empty() {
			body, res.Vertical, res.Horizontal = p.stripScrollbars(body)
			res.Content = body
			res.Dense = !res.Vertical.Empty() && p.isDarkPane(body)
		}
	} else {
		res.Content = image.Rectangle{}
		res.Vertical = image.Rectangle{}
		res.Horizontal = image.Rectangle{}
		res.Dense = false
	}

	if !title.Empty() && res.Label.Empty() {
		res.Label = p.inferLabel(title, inset)
	} else {
		res.Label = res.Label.Intersect(title)
	}
	if len(res.ExtraRegions) > 0 {
		clean := make(map[string]image.Rectangle, len(res.ExtraRegions))
		for k, er := range res.ExtraRegions {
			if clipped := er.Intersect(bounds); !clipped.Empty() {
				clean[k] = clipped
			}
		}
		res.ExtraRegions = clean
	}
	return res
}

func (p plane) snapHorizontal(yEst, x0, x1, search int) int {
	lo := max(p.Min.Y+1, yEst-search)
	hi := min(p.Max.Y-1, yEst+search)
	margin := min(12, max(4, (x1-x0)/10))
	sx0, sx1 := min(p.Max.X-1, x0+margin), max(p.Min.X+1, x1-margin)
	span := sx1 - sx0
	if span < 20 {
		return yEst
	}
	bestY, bestScore := yEst, 0.0
	for y := lo; y <= hi; y++ {
		hits, sum := 0, 0
		rowA := p.Pix[p.PixOffset(sx0, y-1):]
		rowB := p.Pix[p.PixOffset(sx0, y):]
		for i := 0; i < span; i++ {
			d := abs(int(rowB[i]) - int(rowA[i]))
			if d >= 14 {
				hits++
			}
			if d > 128 {
				d = 128
			}
			sum += d
		}
		frac := float64(hits) / float64(span)
		if frac < 0.35 {
			continue
		}
		strength := float64(sum) / (128.0 * float64(span))
		distPen := 1.0 - 0.15*float64(abs(y-yEst))/float64(max(1, search))
		score := (0.7*frac + 0.3*strength) * distPen
		if score > bestScore {
			bestScore = score
			bestY = y
		}
	}
	return bestY
}

func (p plane) snapVertical(xEst, y0, y1, search int) int {
	lo := max(p.Min.X+1, xEst-search)
	hi := min(p.Max.X-1, xEst+search)
	margin := min(12, max(4, (y1-y0)/10))
	sy0, sy1 := min(p.Max.Y-1, y0+margin), max(p.Min.Y+1, y1-margin)
	span := sy1 - sy0
	if span < 20 {
		return xEst
	}
	bestX, bestScore := xEst, 0.0
	stride := p.Stride
	for x := lo; x <= hi; x++ {
		hits, sum := 0, 0
		off := p.PixOffset(x, sy0)
		for y := 0; y < span; y++ {
			d := abs(int(p.Pix[off]) - int(p.Pix[off-1]))
			off += stride
			if d >= 14 {
				hits++
			}
			if d > 128 {
				d = 128
			}
			sum += d
		}
		frac := float64(hits) / float64(span)
		if frac < 0.30 {
			continue
		}
		strength := float64(sum) / (128.0 * float64(span))
		distPen := 1.0 - 0.15*float64(abs(x-xEst))/float64(max(1, search))
		score := (0.7*frac + 0.3*strength) * distPen
		if score > bestScore {
			bestScore = score
			bestX = x
		}
	}
	return bestX
}

func (p plane) inferTitleHeight(b image.Rectangle) int {
	w := b.Dx()
	if w < 80 || b.Dy() < 64 {
		return 0
	}
	minH, maxH := 20, min(44, b.Dy()/3)
	bestY, best := b.Min.Y+32, w/2
	if bestY > b.Min.Y+maxH {
		bestY = b.Min.Y + maxH
	}
	for y := b.Min.Y + minH; y <= b.Min.Y+maxH; y++ {
		n := p.edge(y, y-1, b.Min.X, b.Max.X)
		if n > best {
			best = n
			bestY = y
		}
	}
	return bestY - b.Min.Y
}

// stripScrollbars excludes high-contrast classic vertical and horizontal scrollbars
// from the OCR content rectangle.
func (p plane) stripScrollbars(body image.Rectangle) (image.Rectangle, image.Rectangle, image.Rectangle) {
	var vert, horiz image.Rectangle
	if body.Dx() >= 48 && body.Dy() >= 48 {
		for x := body.Max.X - 12; x >= body.Max.X-24 && x > body.Min.X; x-- {
			n := 0
			off := p.PixOffset(x, body.Min.Y)
			for y := body.Min.Y; y < body.Max.Y; y++ {
				if abs(int(p.Pix[off])-int(p.Pix[off-1])) > 90 {
					n++
				}
				off += p.Stride
			}
			if n*4 > body.Dy()*3 {
				vert = image.Rect(x, body.Min.Y, body.Max.X, body.Max.Y)
				body.Max.X = x
				break
			}
		}
		for y := body.Max.Y - 12; y >= body.Max.Y-24 && y > body.Min.Y; y-- {
			n := p.edge(y, y-1, body.Min.X, body.Max.X)
			if n*4 > body.Dx()*3 {
				horiz = image.Rect(body.Min.X, y, body.Max.X, body.Max.Y)
				body.Max.Y = y
				break
			}
		}
	}
	return body, vert, horiz
}

func (p plane) isDarkPane(body image.Rectangle) bool {
	if body.Empty() {
		return false
	}
	dark, total := 0, 0
	for y := body.Min.Y; y < body.Max.Y; y += 5 {
		row := p.Pix[p.PixOffset(0, y):]
		for x := body.Min.X; x < body.Max.X; x += 7 {
			total++
			if row[x] < 48 {
				dark++
			}
		}
	}
	return total > 0 && dark*5 > total*4
}

func (p plane) inferLabel(title image.Rectangle, inset int) image.Rectangle {
	if title.Dy() < 8 || title.Dx() < 160 {
		return image.Rectangle{}
	}
	start := title.Min.X + min(25, title.Dy()-2)
	limit := min(title.Max.X-130, start+520)
	if limit <= start {
		return image.Rectangle{}
	}
	last := start
	bgX := max(title.Min.X, title.Max.X-34)
	bg := p.at(bgX, title.Min.Y+title.Dy()/2)
	for x := start; x < limit; x++ {
		for y := title.Min.Y + 3; y < title.Max.Y-3; y++ {
			if abs(p.at(x, y)-bg) > 65 {
				last = x + 1
				break
			}
		}
		if x-last >= 20 {
			break
		}
	}
	if last-start >= 12 {
		return image.Rect(start, title.Min.Y+inset, min(title.Max.X, last+6), title.Max.Y)
	}
	return image.Rectangle{}
}
