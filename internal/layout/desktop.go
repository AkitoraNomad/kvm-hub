package layout

import (
	"errors"
	"fmt"
	"image"
)

type Box [4]int

func box(r image.Rectangle) Box { return Box{r.Min.X, r.Min.Y, r.Max.X, r.Max.Y} }

type Position struct {
	X0 int `json:"x0"`
	Y0 int `json:"y0"`
	X1 int `json:"x1"`
	Y1 int `json:"y1"`
}

type Window struct {
	ID         string         `json:"id"`
	Name       string         `json:"windowName"`
	Position   Position       `json:"position"`
	Index      *int           `json:"index"`
	Fragment   bool           `json:"fragment,omitempty"`
	Active     *bool          `json:"active"`
	Visibility string         `json:"visibility"`
	Regions    map[string]Box `json:"regions"`
	OCRMode    string         `json:"ocrMode,omitempty"`
	Above      []string       `json:"above,omitempty"`
}
type Taskbar struct {
	Position Box `json:"position"`
}
type Desktop struct {
	Resolution [2]int   `json:"resolution"`
	Revision   string   `json:"layout_revision"`
	Windows    []Window `json:"windows"`
	Taskbar    *Taskbar `json:"taskbar,omitempty"`
	Hint       string   `json:"hint,omitempty"`
}

// covers reports positive evidence only. A complete inset frame hides its
// container. A severed side also indicates an occluder crossing that edge.
func covers(a, b Candidate) bool {
	if a.Bounds == b.Bounds || !a.Bounds.Overlaps(b.Bounds) {
		return false
	}
	if a.Bounds.In(b.Bounds) {
		return true
	}
	if !b.Fragment || a.Bounds.In(b.Title) || a.Bounds.Min.Y <= b.Title.Min.Y {
		return false
	}
	y := b.Bounds.Max.Y - 1
	return image.Pt(b.Bounds.Min.X, y).In(a.Bounds) || image.Pt(b.Bounds.Max.X-1, y).In(a.Bounds)
}

// Describe assigns IDs scoped to one layout. Lack of overlap is not depth
// evidence. Withhold content boxes whenever another window may cover them.
func (s Scene) Describe(size image.Point, revision string, names []string) Desktop {
	d := Desktop{Resolution: [2]int{size.X, size.Y}, Revision: revision, Windows: []Window{}}
	if !s.Taskbar.Empty() {
		d.Taskbar = &Taskbar{box(s.Taskbar)}
	}
	if len(s.Windows) == 0 {
		d.Hint = "No supported window geometry. Use an explicit pixel ROI."
	}
	id := func(i int) string { return fmt.Sprintf("w%d", i+1) }
	for i, c := range s.Windows {
		r := c.Bounds
		w := Window{ID: id(i), Position: Position{r.Min.X, r.Min.Y, r.Max.X, r.Max.Y}, Visibility: "full", Regions: map[string]Box{}}
		if i < len(names) {
			w.Name = names[i]
		}
		if !c.Title.Empty() {
			w.Regions["titleBar"] = box(c.Title)
		}
		if c.Fragment {
			w.Fragment = true
			w.Visibility = "partial"
		}
		rank, known := 0, true
		for j, other := range s.Windows {
			if i == j {
				continue
			}
			if covers(c, other) {
				w.Above = append(w.Above, id(j))
				continue
			}
			if covers(other, c) {
				rank++
			} else {
				known = false
			}
			if r.Overlaps(other.Bounds) {
				w.Visibility = "partial"
				if c.Title.Overlaps(other.Bounds) {
					delete(w.Regions, "titleBar")
					w.Name = ""
				}
			}
		}
		if known && (!c.Fragment || rank > 0) {
			w.Index = &rank
		}
		if w.Visibility == "full" && !c.Content.Empty() {
			w.Regions["content"] = box(c.Content)
			if !c.Vertical.Empty() {
				w.Regions["scrollBar"] = box(c.Vertical)
			}
			if !c.Horizontal.Empty() {
				w.Regions["horizontalScrollBar"] = box(c.Horizontal)
			}
			if c.Dense {
				w.OCRMode = "block"
			}
		}
		d.Windows = append(d.Windows, w)
	}
	return d
}

type Selection struct {
	WindowID, Region, Revision string
}

func (d Desktop) Resolve(s Selection) (Box, string, error) {
	if s.Revision == "" || s.Revision != d.Revision {
		return Box{}, "", errors.New("stale window layout, inspect the desktop again")
	}
	if s.Region == "" {
		s.Region = "content"
	}
	for _, w := range d.Windows {
		if w.ID != s.WindowID {
			continue
		}
		b, ok := w.Regions[s.Region]
		if !ok {
			return Box{}, "", errors.New("window region missing or obscured, inspect the desktop again")
		}
		mode := ""
		if s.Region == "content" {
			mode = w.OCRMode
		}
		return b, mode, nil
	}
	return Box{}, "", errors.New("unknown window_id, inspect the desktop again")
}
