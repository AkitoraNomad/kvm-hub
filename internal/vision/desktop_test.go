package vision

import (
	"context"
	"image"
	"testing"

	"kvm-hub/internal/layout"
)

type fixedLayout struct {
	body  image.Rectangle
	calls int
}

func (f *fixedLayout) Detect(_ context.Context, _ *image.Gray, active image.Rectangle) (layout.Scene, error) {
	f.calls++
	return layout.Scene{Windows: []layout.Candidate{{Bounds: active, Title: image.Rect(0, 0, 128, 12), Label: image.Rect(3, 1, 80, 10), Content: f.body, Dense: true}}}, nil
}

type colorFixedLayout struct {
	fixedLayout
	colorCalls int
}

func (c *colorFixedLayout) DetectColor(_ context.Context, img image.Image, g *image.Gray, active image.Rectangle) (layout.Scene, error) {
	if img == nil {
		panic("expected non-nil RGB image")
	}
	c.colorCalls++
	return c.Detect(context.Background(), g, active)
}

func TestWindowReadRevalidation(t *testing.T) {
	p := &scene{lines: []Element{{Text: "Caption", Bounds: Box{4, 2, 60, 8}, Confidence: .98}, {Text: "Body", Bounds: Box{5, 20, 70, 40}, Confidence: .98}}}
	f := &fixedLayout{body: image.Rect(0, 12, 128, 90)}
	g := image.NewGray(image.Rect(0, 0, 128, 96))
	v := NewWithLayout(nil, g.Bounds(), p, f)
	v.still = g
	ctx := t.Context()

	d, err := v.Desktop(ctx)
	if err != nil || len(d.Windows) != 1 || d.Windows[0].Name != "Caption" || len(p.calls) != 1 || f.calls != 1 {
		t.Fatal(d, err, p.calls, f.calls)
	}
	if _, ok := v.Latest(); ok {
		t.Fatal("desktop granted an input reference")
	}
	sel := layout.Selection{WindowID: "w1", Revision: d.Revision}

	// Content-only change must NOT re-run the layout provider on ReadWindow or Desktop.
	g.Pix[128*20] = 255
	obs, err := v.ReadWindow(ctx, sel, "")
	if err != nil || obs.ROI.Rect() != f.body || obs.Mode != "block" || len(obs.Elements) != 1 || obs.Elements[0].Text != "Body" || len(p.calls) != 2 || f.calls != 1 {
		t.Fatal(obs, err, p.calls, f.calls)
	}
	if d2, err := v.Desktop(ctx); err != nil || d2.Revision != d.Revision || f.calls != 1 {
		t.Fatalf("content change should reuse cached layout without calling Detect: %v %v calls=%d", d2, err, f.calls)
	}
	if _, _, err = v.Reference(obs.ID); err != nil {
		t.Fatal("desktop superseded observation", err)
	}

	// Title bar change must invalidate ReadWindow immediately (without calling Detect),
	// and subsequent Desktop must re-run Detect and issue a fresh layout_revision.
	g.Pix[8] = 255
	if _, err = v.ReadWindow(ctx, sel, ""); err == nil || f.calls != 1 {
		t.Fatalf("caption changed should fail fast without Detect: err=%v calls=%d", err, f.calls)
	}
	d, err = v.Desktop(ctx)
	if err != nil || d.Revision == sel.Revision || f.calls != 2 {
		t.Fatal(d, err, f.calls)
	}
	sel.Revision = d.Revision

	// Change outside Content (below body.Max.Y) must also invalidate ReadWindow fast.
	g.Pix[128*91] = 255
	f.body.Max.Y--
	if _, err = v.ReadWindow(ctx, sel, "diff"); err == nil || f.calls != 2 {
		t.Fatalf("outside-content change should fail fast: err=%v calls=%d", err, f.calls)
	}
	d, err = v.Desktop(ctx)
	if err != nil || f.calls != 3 {
		t.Fatal(d, err, f.calls)
	}
	sel.Revision = d.Revision

	// Explicit force=true re-runs Detect even when frame is unchanged.
	if _, err = v.DesktopForce(ctx, true); err != nil || f.calls != 4 {
		t.Fatalf("force refresh did not call Detect: err=%v calls=%d", err, f.calls)
	}

	v.Forget()
	if _, err = v.ReadWindow(ctx, sel, ""); err == nil {
		t.Fatal("reference survived disconnect")
	}
	f.body.Max.X++
	if _, err = v.Desktop(ctx); err == nil {
		t.Fatal("invalid provider bounds")
	}
}

func TestColorProviderOnDemandOnly(t *testing.T) {
	p := &scene{lines: []Element{{Text: "Caption", Bounds: Box{4, 2, 60, 8}, Confidence: .98}}}
	cf := &colorFixedLayout{fixedLayout: fixedLayout{body: image.Rect(0, 12, 128, 90)}}
	img := image.NewRGBA(image.Rect(0, 0, 128, 96))
	v := NewWithLayout(nil, img.Bounds(), p, cf)
	v.still = img
	ctx := t.Context()

	// Cold call invokes DetectColor once.
	d, err := v.Desktop(ctx)
	if err != nil || cf.colorCalls != 1 {
		t.Fatalf("expected 1 color call, got %d err=%v", cf.colorCalls, err)
	}
	// Content-only pixel mutation does NOT invoke DetectColor again.
	img.Pix[4*(128*25+10)] = 255
	if d2, err := v.Desktop(ctx); err != nil || d2.Revision != d.Revision || cf.colorCalls != 1 {
		t.Fatalf("expected cache hit on content change, colorCalls=%d err=%v", cf.colorCalls, err)
	}
	// Title mutation triggers DetectColor once more.
	img.Pix[4*10] = 255
	if d3, err := v.Desktop(ctx); err != nil || d3.Revision == d.Revision || cf.colorCalls != 2 {
		t.Fatalf("expected color re-detect on title change, colorCalls=%d err=%v", cf.colorCalls, err)
	}
}

type blockingLayout struct {
	entered chan struct{}
	release chan struct{}
}

func (b *blockingLayout) Detect(ctx context.Context, _ *image.Gray, active image.Rectangle) (layout.Scene, error) {
	close(b.entered)
	select {
	case <-b.release:
		return layout.Scene{Windows: []layout.Candidate{{Bounds: active, Title: image.Rect(0, 0, 128, 12), Content: image.Rect(0, 12, 128, 90)}}}, nil
	case <-ctx.Done():
		return layout.Scene{}, ctx.Err()
	}
}

func TestLayoutDoesNotBlockConcurrentOCR(t *testing.T) {
	p := &scene{lines: []Element{{Text: "Hello", Bounds: Box{4, 20, 60, 32}, Confidence: .98}}}
	bl := &blockingLayout{entered: make(chan struct{}), release: make(chan struct{})}
	g := image.NewGray(image.Rect(0, 0, 128, 96))
	v := NewWithLayout(nil, g.Bounds(), p, bl)
	v.still = g
	ctx := t.Context()

	done := make(chan error, 1)
	go func() {
		_, err := v.Desktop(ctx)
		done <- err
	}()
	<-bl.entered

	// While layout detection is blocked (e.g. slow VLM on GPU), OCR Read must succeed immediately.
	obs, err := v.Read(ctx, nil, "")
	if err != nil || len(obs.Elements) != 1 || obs.Elements[0].Text != "Hello" {
		t.Fatalf("OCR blocked by layout detection: obs=%+v err=%v", obs, err)
	}
	close(bl.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
