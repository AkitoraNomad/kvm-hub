package layout

import (
	"image"
	"image/color"
	"image/draw"
	"testing"
)

func fill(g *image.Gray, r image.Rectangle, v byte) {
	draw.Draw(g, r, image.NewUniform(color.Gray{Y: v}), image.Point{}, draw.Src)
}

func caption(g *image.Gray, r image.Rectangle) {
	fill(g, r, 85)
	x, y := r.Max.X-24, r.Min.Y+r.Dy()/2
	for i := -5; i < 5; i++ {
		g.SetGray(x+i, y+i, color.Gray{255})
		g.SetGray(x-1-i, y+i, color.Gray{255})
		g.SetGray(x-92+i, y, color.Gray{255})
	}
	fill(g, image.Rect(r.Min.X+31, y-4, r.Min.X+92, y+4), 230)
}

func TestSplit(t *testing.T) {
	g := image.NewGray(image.Rect(0, 0, 1100, 720))
	active := image.Rect(20, 10, 1050, 680)
	l, r := image.Rect(20, 10, 478, 680), image.Rect(478, 10, 1050, 680)
	for _, b := range []image.Rectangle{l, r} {
		caption(g, image.Rect(b.Min.X, b.Min.Y, b.Max.X, b.Min.Y+28))
	}
	s, err := (Windows{}).Detect(t.Context(), g, active)
	if err != nil || len(s.Windows) != 2 || s.Windows[0].Bounds != l || s.Windows[1].Bounds != r {
		t.Fatal(s, err)
	}
	d := s.Describe(g.Bounds().Size(), "r1", nil)
	for _, w := range d.Windows {
		if w.Index != nil || w.Active != nil || w.Visibility != "full" || w.Regions["content"][1] != 38 {
			t.Fatal(w)
		}
	}
}

func TestFloating(t *testing.T) {
	g := image.NewGray(image.Rect(0, 0, 1024, 700))
	fill(g, g.Bounds(), 245)
	caption(g, image.Rect(0, 0, 1024, 32))
	b := image.Rect(123, 72, 790, 601)
	fill(g, b, 100)
	fill(g, b.Inset(1), 0)
	title := image.Rect(123, 72, 790, 106)
	caption(g, title)
	fill(g, image.Rect(772, 106, 789, 600), 255)
	fill(g, image.Rect(124, 583, 789, 600), 255)
	s, err := (Windows{}).Detect(t.Context(), g, g.Bounds())
	if err != nil || len(s.Windows) != 2 {
		t.Fatal(s, err)
	}
	if c := s.Windows[1]; c.Title != title || c.Bounds != b || c.Content != image.Rect(124, 106, 772, 583) || !c.Dense {
		t.Fatal(c)
	}
	d := s.Describe(g.Bounds().Size(), "r1", nil)
	if d.Windows[0].Index == nil || *d.Windows[0].Index != 1 || *d.Windows[1].Index != 0 {
		t.Fatal(d)
	}
	if _, _, e := d.Resolve(Selection{WindowID: "w1", Revision: "r1"}); e == nil {
		t.Fatal("exposed obscured content")
	}
	if _, _, e := d.Resolve(Selection{WindowID: "w2", Revision: "r2"}); e == nil {
		t.Fatal("stale revision accepted")
	}
}

func TestAmbiguousAndUnsupported(t *testing.T) {
	g := image.NewGray(image.Rect(0, 0, 640, 480))
	for _, rect := range []image.Rectangle{g.Bounds(), image.Rect(5, 5, 10, 17)} {
		s, err := (Windows{}).Detect(t.Context(), g, rect)
		if err != nil || len(s.Windows) != 0 || s.Describe(rect.Size(), "x", nil).Hint == "" {
			t.Fatal(s, err)
		}
	}
	s := Scene{Windows: []Candidate{
		{Bounds: image.Rect(0, 0, 300, 300), Content: image.Rect(0, 25, 300, 300)},
		{Bounds: image.Rect(150, 100, 500, 400), Content: image.Rect(150, 125, 500, 400)},
	}}
	for _, w := range s.Describe(g.Bounds().Size(), "r1", nil).Windows {
		if _, ok := w.Regions["content"]; ok || w.Index != nil {
			t.Fatal("invented stacking order", w)
		}
	}
}

func TestClippedRightEdge(t *testing.T) {
	g := image.NewGray(image.Rect(0, 0, 800, 520))
	fill(g, g.Bounds(), 240)
	b := image.Rect(480, 97, 800, 407)
	fill(g, b, 120)
	fill(g, image.Rect(481, 98, 800, 406), 240)
	fill(g, image.Rect(560, 103, 561, 121), 0)
	s, err := (Windows{}).Detect(t.Context(), g, g.Bounds())
	if err != nil || len(s.Windows) != 1 || !s.Windows[0].Fragment || s.Windows[0].Bounds != b || s.Windows[0].Label.Empty() {
		t.Fatal(s, err)
	}
	d := s.Describe(g.Bounds().Size(), "rev", nil)
	if _, _, err := d.Resolve(Selection{WindowID: "w1", Revision: "rev"}); err == nil {
		t.Fatal("clipped content exposed")
	}
}
