package vision

import (
	"context"
	"image"
	"testing"

	"kvm-hub/internal/layout"
)

type fixedLayout struct{ body image.Rectangle }

func (f *fixedLayout) Detect(_ context.Context, _ *image.Gray, active image.Rectangle) (layout.Scene, error) {
	return layout.Scene{Windows: []layout.Candidate{{Bounds: active, Title: image.Rect(0, 0, 128, 12), Label: image.Rect(3, 1, 80, 10), Content: f.body, Dense: true}}}, nil
}

func TestWindowReadRevalidation(t *testing.T) {
	p := &scene{lines: []Element{{Text: "Caption", Bounds: Box{4, 2, 60, 8}, Confidence: .98}, {Text: "Body", Bounds: Box{5, 20, 70, 40}, Confidence: .98}}}
	f := &fixedLayout{body: image.Rect(0, 12, 128, 90)}
	g := image.NewGray(image.Rect(0, 0, 128, 96))
	v := NewWithLayout(nil, g.Bounds(), p, f)
	v.still = g
	ctx := t.Context()
	d, err := v.Desktop(ctx)
	if err != nil || len(d.Windows) != 1 || d.Windows[0].Name != "Caption" || len(p.calls) != 1 {
		t.Fatal(d, err, p.calls)
	}
	if _, ok := v.Latest(); ok {
		t.Fatal("desktop granted an input reference")
	}
	sel := layout.Selection{WindowID: "w1", Revision: d.Revision}
	g.Pix[128*20] = 255
	obs, err := v.ReadWindow(ctx, sel, "")
	if err != nil || obs.ROI.Rect() != f.body || obs.Mode != "block" || len(obs.Elements) != 1 || obs.Elements[0].Text != "Body" || len(p.calls) != 2 {
		t.Fatal(obs, err, p.calls)
	}
	if _, err = v.Desktop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err = v.Reference(obs.ID); err != nil {
		t.Fatal("desktop superseded observation", err)
	}
	g.Pix[8] = 255
	if _, err = v.ReadWindow(ctx, sel, ""); err == nil {
		t.Fatal("caption changed")
	}
	d, err = v.Desktop(ctx)
	if err != nil || d.Revision == sel.Revision {
		t.Fatal(d, err)
	}
	sel.Revision = d.Revision
	f.body.Max.Y--
	if _, err = v.ReadWindow(ctx, sel, "diff"); err == nil {
		t.Fatal("layout changed")
	}
	d, err = v.Desktop(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sel.Revision = d.Revision
	v.Forget()
	if _, err = v.ReadWindow(ctx, sel, ""); err == nil {
		t.Fatal("reference survived disconnect")
	}
	f.body.Max.X++
	if _, err = v.Desktop(ctx); err == nil {
		t.Fatal("invalid provider bounds")
	}
}
