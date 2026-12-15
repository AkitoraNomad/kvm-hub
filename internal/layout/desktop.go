package layout

import (
	"context"
	"errors"
	"fmt"
	"image"
)

type Box [4]int

func box(r image.Rectangle) Box { return Box{r.Min.X, r.Min.Y, r.Max.X, r.Max.Y} }

// Candidate separates visible evidence from an inferred full window.
// A fragment never supplies a readable body.
type Candidate struct {
	Bounds, Title, Label, Content image.Rectangle
	Vertical, Horizontal          image.Rectangle
	Fragment, Dense               bool

	// Optional semantic metadata supplied by a vision model provider.
	// Nil pointers mean unknown and are never fabricated.
	App          string
	ZIndex       *int
	Active       *bool
	Maximized    bool
	Source       string
	ExtraRegions map[string]image.Rectangle
}

// EqualReports whether two candidates describe the exact same layout geometry and metadata.
func (c Candidate) Equal(other Candidate) bool {
	if c.Bounds != other.Bounds || c.Title != other.Title || c.Label != other.Label ||
		c.Content != other.Content || c.Vertical != other.Vertical || c.Horizontal != other.Horizontal ||
		c.Fragment != other.Fragment || c.Dense != other.Dense ||
		c.App != other.App || c.Maximized != other.Maximized || c.Source != other.Source {
		return false
	}
	if (c.ZIndex == nil) != (other.ZIndex == nil) || (c.ZIndex != nil && *c.ZIndex != *other.ZIndex) {
		return false
	}
	if (c.Active == nil) != (other.Active == nil) || (c.Active != nil && *c.Active != *other.Active) {
		return false
	}
	if len(c.ExtraRegions) != len(other.ExtraRegions) {
		return false
	}
	for k, v := range c.ExtraRegions {
		if ov, ok := other.ExtraRegions[k]; !ok || ov != v {
			return false
		}
	}
	return true
}

type Scene struct {
	Windows []Candidate
	Taskbar image.Rectangle
}

func (s Scene) Equal(other Scene) bool {
	if s.Taskbar != other.Taskbar || len(s.Windows) != len(other.Windows) {
		return false
	}
	for i := range s.Windows {
		if !s.Windows[i].Equal(other.Windows[i]) {
			return false
		}
	}
	return true
}

// Provider infers desktop window geometry from a detached luma frame.
// Implementations must be stateless across calls; caching and change gating live in vision.Engine.
type Provider interface {
	Detect(context.Context, *image.Gray, image.Rectangle) (Scene, error)
}

// ColorProvider is an optional capability for providers (such as local VLMs)
// that benefit from RGB pixels. Callers fetch RGB only on layout cache misses
// so steady-state observation keeps zero RGB conversion overhead.
type ColorProvider interface {
	Provider
	DetectColor(ctx context.Context, color image.Image, gray *image.Gray, active image.Rectangle) (Scene, error)
}

// Namer optionally exposes a human-readable backend label for status diagnostics.
type Namer interface {
	Name() string
}

type Position struct {
	X0 int `json:"x0"`
	Y0 int `json:"y0"`
	X1 int `json:"x1"`
	Y1 int `json:"y1"`
}

type Window struct {
	ID         string         `json:"id"`
	App        string         `json:"app,omitempty"`
	Name       string         `json:"windowName"`
	Position   Position       `json:"position"`
	Index      *int           `json:"index"`
	Fragment   bool           `json:"fragment,omitempty"`
	Active     *bool          `json:"active"`
	Visibility string         `json:"visibility"`
	Regions    map[string]Box `json:"regions"`
	OCRMode    string         `json:"ocrMode,omitempty"`
	Above      []string       `json:"above,omitempty"`
	Source     string         `json:"source,omitempty"`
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

// covers reports positive evidence that window a lies in front of overlapping window b.
// Explicit model z-order is combined with geometric containment invariants: a maximized
// window cannot cover a floating window that overlaps it.
func covers(a, b Candidate) bool {
	if a.Bounds == b.Bounds || !a.Bounds.Overlaps(b.Bounds) {
		return false
	}
	// A floating window strictly inset inside a larger/maximized window lies above it.
	if a.Bounds.In(b.Bounds) && (!a.Maximized || b.Maximized) {
		return true
	}
	if b.Bounds.In(a.Bounds) && (!b.Maximized || a.Maximized) {
		return false
	}
	// A maximized background window cannot cover a non-maximized window.
	if a.Maximized && !b.Maximized {
		return false
	}
	if b.Maximized && !a.Maximized {
		return true
	}
	// Explicit front-to-back stacking evidence from a vision model (smaller ZIndex = closer to front).
	if a.ZIndex != nil && b.ZIndex != nil && *a.ZIndex != *b.ZIndex {
		return *a.ZIndex < *b.ZIndex
	}
	// Geometric severed-side evidence for partially tracked fragments.
	if !b.Fragment || a.Bounds.In(b.Title) || a.Bounds.Min.Y <= b.Title.Min.Y {
		return false
	}
	y := b.Bounds.Max.Y - 1
	return image.Pt(b.Bounds.Min.X, y).In(a.Bounds) || image.Pt(b.Bounds.Max.X-1, y).In(a.Bounds)
}

// Describe assigns IDs scoped to one layout. Lack of overlap is not depth
// evidence unless explicit model z-order is present. Withhold content boxes
// whenever another window may cover them.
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
		w := Window{
			ID:         id(i),
			App:        c.App,
			Position:   Position{r.Min.X, r.Min.Y, r.Max.X, r.Max.Y},
			Visibility: "full",
			Regions:    map[string]Box{},
			Source:     c.Source,
		}
		if c.Active != nil {
			act := *c.Active
			w.Active = &act
		}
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
			} else if c.ZIndex != nil && other.ZIndex != nil && *c.ZIndex != *other.ZIndex {
				// Non-overlapping windows with explicit model stacking order preserve global rank.
				if *other.ZIndex < *c.ZIndex {
					rank++
				}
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
		if known && (!c.Fragment || rank > 0 || c.ZIndex != nil) {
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
			for k, er := range c.ExtraRegions {
				if k != "" && !er.Empty() && er.In(c.Bounds) {
					if _, exists := w.Regions[k]; !exists {
						w.Regions[k] = box(er)
					}
				}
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
