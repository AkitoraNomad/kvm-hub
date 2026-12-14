package vision

import (
	"context"
	"image"
	"testing"
	"time"
)

type fake struct{ calls int }

func (*fake) Name() string { return "fake" }
func (f *fake) Recognize(ctx context.Context, img *image.Gray, r image.Rectangle) ([]Element, error) {
	f.calls++
	return []Element{{Text: "Hello", Bounds: box(r), Confidence: .9}}, nil
}
func TestObservation(t *testing.T) {
	f := &fake{}
	v := New(nil, image.Rectangle{}, f)
	v.still = image.NewGray(image.Rect(0, 0, 30, 30))
	r := []int{10, 10, 18, 20}
	o, e := v.Observe(t.Context(), r)
	if e != nil || o.Elements[0].Center != [2]int{13, 14} {
		t.Fatal(o, e)
	}
	again, e := v.Observe(t.Context(), r)
	if e != nil || f.calls != 1 || again.Change.Changed {
		t.Fatal(again, e)
	}
	a, e := Find(o, "HEL")
	if e != nil || len(a.Elements) != 1 {
		t.Fatal(a, e)
	}
	if _, e = v.Observe(t.Context(), []int{1, 1, 0, 0}); e == nil {
		t.Fatal("inverted roi")
	}
	if _, _, err := v.Reference(o.ID); err == nil {
		t.Fatal("superseded observation")
	}
	s, _, e := v.Reference(again.ID)
	if e != nil {
		t.Fatal(e)
	}
	d, e := v.Wait(t.Context(), s, nil, time.Millisecond)
	if e != nil || !d.TimedOut || d.Changed {
		t.Fatal(d, e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := v.Wait(ctx, s, nil, time.Second); err == nil {
		t.Fatal("cancelled wait")
	}
	b, _ := v.Snapshot()
	b.Gray.Pix[1] = 255
	if diff := Compare(s, b, s.Active); !diff.Changed || diff.Bounds != (Box{1, 0, 2, 1}) {
		t.Fatal(diff)
	}
	if Compare(s, b, o.ROI.Rect()).Changed {
		t.Fatal("outside ROI")
	}
}
func TestRegionCacheAndDiff(t *testing.T) {
	p := &fake{}
	v := New(nil, image.Rectangle{}, p)
	img := image.NewGray(image.Rect(0, 0, 24, 24))
	v.still = img
	read := func(mode string) Observation {
		t.Helper()
		o, err := v.Read(t.Context(), []int{4, 4, 20, 20}, mode)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	first := read("")
	img.Pix[0]++
	cached := read("")
	if cached.ID == first.ID || !cached.Cached || p.calls != 1 {
		t.Fatal(cached, p.calls)
	}
	img.Pix[img.PixOffset(5, 5)]++
	if read("").Cached || p.calls != 2 {
		t.Fatal("reused changed ROI")
	}
	if read("block").Cached || p.calls != 3 {
		t.Fatal("reused different layout")
	}
	img.Pix[img.PixOffset(6, 6)] = 200
	d := read("diff")
	if d.Cached || len(d.Elements) != 0 || d.Change == nil || !d.Change.Changed || p.calls != 3 {
		t.Fatal(d, p.calls)
	}
	if o := read("block"); o.Cached || len(o.Elements) != 1 || p.calls != 4 {
		t.Fatal("cached a diff as OCR")
	}
	if _, e := v.Read(t.Context(), nil, "other"); e == nil {
		t.Fatal("invalid mode")
	}
	if d.Dark || !readDarkROI(t, v) {
		t.Fatal("incorrect dark region")
	}
}

func readDarkROI(t *testing.T, v *Engine) bool {
	t.Helper()
	o, err := v.Read(t.Context(), []int{7, 7, 12, 12}, "diff")
	if err != nil {
		t.Fatal(err)
	}
	return o.Dark
}
