// Package layout infers visible desktop geometry from detached luma frames.
// It has no dependency on capture devices, OCR runtimes, or MCP.
package layout

import (
	"context"
	"image"
)

// Candidate separates visible evidence from an inferred full window.
// A fragment never supplies a readable body.
type Candidate struct {
	Bounds, Title, Label, Content image.Rectangle
	Vertical, Horizontal          image.Rectangle
	Fragment, Dense               bool
}

type Scene struct {
	Windows []Candidate
	Taskbar image.Rectangle
}

type Provider interface {
	Detect(context.Context, *image.Gray, image.Rectangle) (Scene, error)
}

// Windows detects conventional Windows caption buttons at desktop scale.
type Windows struct{}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

type plane struct {
	*image.Gray
	image.Rectangle
}

func (p plane) at(x, y int) int { return int(p.Pix[p.PixOffset(x, y)]) }

// The narrow Show Desktop divider remains visible on a black terminal.
func (p plane) taskbar() image.Rectangle {
	if p.Dy() < 120 || p.Dx() < 180 {
		return image.Rectangle{}
	}
	for x := p.Max.X - 3; x >= p.Max.X-12; x-- {
		y := p.Max.Y
		for y > max(p.Min.Y, p.Max.Y-100) {
			v := p.at(x, y-1)
			if abs(v-p.at(x-1, y-1)) < 45 || abs(v-p.at(x+1, y-1)) < 45 {
				break
			}
			y--
		}
		if h := p.Max.Y - y; h >= 24 && h < 100 {
			return image.Rect(p.Min.X, y, p.Max.X, p.Max.Y)
		}
	}
	return image.Rectangle{}
}

// Require both diagonals of a close button and the horizontal minimize
// glyph two button pitches to its left. This rejects most text and icons.
func (p plane) controls(x, y int) bool {
	bg := p.at(x-8, y)
	if abs(p.at(x, y)-bg) < 55 || abs(p.at(x+7, y)-bg) > 24 || abs(p.at(x, y-7)-bg) > 24 {
		return false
	}
	hits := 0
	for d := -5; d < 5; d++ {
		for _, i := range []int{d, -d - 1} {
			if abs(p.at(x+i, y+d)-bg) > 48 {
				hits++
			}
		}
	}
	if hits < 17 {
		return false
	}
	for _, dy := range []int{0, -1, 1} {
		run := 0
		for i := x - 106; i <= x-60; i++ {
			if abs(p.at(i, y+dy)-bg) > 48 && abs(p.at(i, y-4)-bg) < 22 && abs(p.at(i, y+4)-bg) < 22 {
				run++
				if run >= 8 {
					return true
				}
			} else {
				run = 0
			}
		}
	}
	return false
}

func (p plane) edge(y, other, l, r int) int {
	count := 0
	for x := l; x < r; x++ {
		if abs(p.at(x, y)-p.at(x, other)) >= 18 {
			count++
		}
	}
	return count
}

func (p plane) caption(x, y int) (image.Rectangle, bool) {
	left, top, right := p.Min.X, p.Min.Y, p.Max.X
	if y-p.Min.Y <= 20 {
		// A snapped window may only occupy part of the desktop.
		if p.Max.X-x > 32 {
			right = x + 24
		}
		if right > p.Max.X {
			return image.Rectangle{}, false
		}
		bg := p.at(x-8, y)
		for i := x - 132; i >= p.Min.X+1; i-- {
			if abs(p.at(i, y)-bg) < 28 {
				continue
			}
			differing := 0
			for j := y - 7; j <= y+7; j++ {
				if abs(p.at(i, j)-bg) > 28 {
					differing++
				}
			}
			if differing == 15 && i+1-p.Min.X > 150 && x-i > 180 {
				left = i + 1
				break
			}
		}
	} else {
		best := 0
		for t := max(p.Min.Y+1, y-25); t <= y-10; t++ {
			// Search outward from the caption. A bright/dark frame may cross
			// another window, so permit a short interruption in its top edge.
			end, start, n := 0, 0, 0
			for i := min(x+29, p.Max.X-1); i >= p.Min.X; i-- {
				if abs(p.at(i, t)-p.at(i, t-1)) >= 18 || abs(p.at(i, t+1)-p.at(i, t-1)) >= 18 {
					if n == 0 {
						end = i + 1
					}
					n++
					start = i
				} else if n > 0 && start-i > 24 {
					break
				}
			}
			if end-x < 12 || n < 160 || n*4 < (end-start)*3 || n <= best {
				continue
			}
			best = n
			left, top, right = start, t, end
		}
		if best == 0 {
			return image.Rectangle{}, false
		}
	}
	if top > p.Min.Y {
		n := p.edge(top, top-1, left, right)
		if n*2 < right-left {
			top++
		}
	}
	if right-left < 160 {
		return image.Rectangle{}, false
	}
	bottom := 2*y - top
	best := (right - left) / 2
	for b := y + 9; b <= min(y+26, p.Max.Y-1); b++ {
		n := p.edge(b, b-1, left, right)
		if n > best {
			best = n
			bottom = b
		}
	}
	if bottom >= p.Max.Y-30 {
		return image.Rectangle{}, false
	}
	return image.Rect(left, top, right, bottom), true
}

// Trace a connected side to the bottom frame. A side which ends under
// another window only gives a lower bound on the original window height.
func (p plane) bottom(title image.Rectangle) (int, bool) {
	if title.Min.Y == p.Min.Y {
		return p.Max.Y, true
	}
	l, r := title.Min.X, title.Max.X
	if l == p.Min.X || r == p.Max.X {
		return title.Max.Y, false
	}
	last := title.Max.Y
	for y := title.Max.Y; y < p.Max.Y; y++ {
		if abs(p.at(l, y)-p.at(l-1, y)) >= 16 || abs(p.at(r-1, y)-p.at(r, y)) >= 16 {
			last = y + 1
		} else if y-last >= 5 {
			break
		}
	}
	if last-title.Max.Y < 32 {
		return last, false
	}
	if last == p.Max.Y {
		return last, true
	}
	n := p.edge(last-1, last, l, r)
	return last, n*2 > r-l
}

func (p plane) window(title image.Rectangle) Candidate {
	bottom, complete := p.bottom(title)
	b := image.Rect(title.Min.X, title.Min.Y, title.Max.X, bottom)
	c := Candidate{Bounds: b, Title: title, Fragment: !complete}
	if !complete {
		return c
	}
	inset := 0
	if title.Min.Y != p.Min.Y {
		inset = 1
	}
	body := image.Rect(b.Min.X+inset, title.Max.Y, b.Max.X-inset, bottom-inset)
	// A classic high-contrast scrollbar has a long inner seam. Check both
	// orientations before excluding it from the OCR rectangle.
	for x := body.Max.X - 12; x >= body.Max.X-24; x-- {
		n := 0
		for y := body.Min.Y; y < body.Max.Y; y++ {
			if abs(p.at(x, y)-p.at(x-1, y)) > 90 {
				n++
			}
		}
		if n*4 > body.Dy()*3 {
			c.Vertical = image.Rect(x, body.Min.Y, body.Max.X, body.Max.Y)
			body.Max.X = x
			break
		}
	}
	for y := body.Max.Y - 12; y >= body.Max.Y-24; y-- {
		n := p.edge(y, y-1, body.Min.X, body.Max.X)
		if n*4 > body.Dx()*3 {
			c.Horizontal = image.Rect(body.Min.X, y, body.Max.X, body.Max.Y)
			body.Max.Y = y
			break
		}
	}
	c.Content = body
	// Infer a text-block hint from a uniform dark pane with a high-contrast
	// scroll track. A window title is untrusted and cannot select a reader.
	if !c.Vertical.Empty() {
		dark, total := 0, 0
		for y := body.Min.Y; y < body.Max.Y; y += 5 {
			for x := body.Min.X; x < body.Max.X; x += 7 {
				total++
				if p.at(x, y) < 48 {
					dark++
				}
			}
		}
		c.Dense = dark*5 > total*4
	}
	// Skip the app icon and stop at the first long gap after title text.
	start := title.Min.X + min(25, title.Dy()-2)
	limit := min(title.Max.X-130, start+520)
	last := start
	bg := p.at(title.Max.X-34, title.Min.Y+title.Dy()/2)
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
		c.Label = image.Rect(start, title.Min.Y+inset, last+6, title.Max.Y)
	}
	return c
}

func (Windows) Detect(ctx context.Context, g *image.Gray, active image.Rectangle) (Scene, error) {
	p := plane{g, active.Intersect(g.Bounds())}
	scene := Scene{Taskbar: p.taskbar()}
	if !scene.Taskbar.Empty() {
		p.Max.Y = scene.Taskbar.Min.Y
	}
	for y := p.Min.Y + 8; y < p.Max.Y-40; y++ {
		if y%32 == 0 && ctx.Err() != nil {
			return Scene{}, ctx.Err()
		}
		for x := p.Min.X + 136; x < p.Max.X-12; x++ {
			if !p.controls(x, y) {
				continue
			}
			title, ok := p.caption(x, y)
			if !ok {
				continue
			}
			// Adjacent snapped windows can have identical caption colors.
			for _, other := range scene.Windows {
				if title.Min.Y == p.Min.Y && other.Title.Min.Y == p.Min.Y && other.Title.Max.X < x-150 && other.Title.Max.X > title.Min.X {
					title.Min.X = other.Title.Max.X
				}
			}
			duplicate := false
			for _, old := range scene.Windows {
				if old.Title.Overlaps(title) && abs(old.Title.Max.X-title.Max.X) < 12 {
					duplicate = true
					break
				}
			}
			if !duplicate {
				scene.Windows = append(scene.Windows, p.window(title))
				if len(scene.Windows) >= 16 {
					return Scene{}, nil
				}
			}
			x += 10
		}
	}
	p.fragments(&scene)
	return scene, nil
}

// A window extending past the right of the screen can lose its caption
// controls entirely. Require two long matching frame lines joined by a
// continuous vertical border. Never extrapolate beyond the visible pixels.
func (p plane) fragments(scene *Scene) {
	if p.Dx() < 240 {
		return
	}
	type edge struct{ x, y int }
	var tops []edge
	for y := p.Min.Y + 1; y < p.Max.Y-1; y++ {
		x := p.Max.X - 2
		for ; x > p.Min.X; x-- {
			v := p.at(x, y)
			if abs(v-p.at(x, y-1)) < 35 || abs(v-p.at(x, y+1)) < 35 {
				break
			}
		}
		if p.Max.X-x < 200 || x <= p.Min.X+1 {
			continue
		}
		for _, e := range tops {
			if abs(e.x-x) > 96 || y-e.y < 80 {
				continue
			}
			start := min(e.x, x)
			for l := max(p.Min.X+1, start-4); l < min(p.Max.X-1, start+5); l++ {
				n := 0
				for i := e.y; i <= y; i++ {
					if abs(p.at(l, i)-p.at(l+1, i)) >= 32 && abs(p.at(l, i)-p.at(l-1, i)) >= 32 {
						n++
					}
				}
				if n*5 < (y-e.y)*4 {
					continue
				}
				b := image.Rect(l, e.y, p.Max.X, y+1)
				title := image.Rect(l, e.y, p.Max.X, e.y+30)
				// A toolbar separator can delimit the caption after a row of icons.
				var label image.Rectangle
				for col := l + 38; col < min(l+145, p.Max.X-40); col++ {
					line := 0
					for i := e.y + 6; i < e.y+24; i++ {
						if abs(p.at(col, i)-p.at(col+1, i)) > 85 && abs(p.at(col, i)-p.at(col-1, i)) > 85 {
							line++
						}
					}
					if line >= 11 {
						label = image.Rect(col+3, e.y+1, min(col+205, p.Max.X), title.Max.Y)
					}
				}
				scene.Windows = append(scene.Windows, Candidate{Bounds: b, Title: title, Label: label, Fragment: true})
				return
			}
		}
		if len(tops) < 16 {
			tops = append(tops, edge{x, y})
		}
	}
}
