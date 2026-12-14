package ocr

import (
	"context"
	"image"
	"image/draw"
	"os"
	"sync/atomic"
	"testing"
	"time"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/vision"
)

// Optional integration test. Two immutable synthetic frames differ by one
// label. Repeated frames keep the simulated capture live during model loading.
type synthetic struct {
	frames [2][]byte
	index  atomic.Int32
}

func textFrame(label string) []byte {
	src := image.NewGray(image.Rect(0, 0, 640, 360))
	draw.Draw(src, src.Rect, image.White, image.Point{}, draw.Src)
	d := font.Drawer{Dst: src, Src: image.Black, Face: basicfont.Face7x13}
	for i, line := range []string{"Settings", label, "Terminal"} {
		d.Dot = fixed.P(40, 50+i*120)
		d.DrawString(line)
	}
	g := image.NewGray(image.Rect(0, 0, 1920, 1080))
	xdraw.BiLinear.Scale(g, g.Rect, src, src.Rect, draw.Src, nil)
	data := make([]byte, len(g.Pix)*2)
	for i, v := range g.Pix {
		data[i*2], data[i*2+1] = v, 128
	}
	return data
}

func (s *synthetic) Next(ctx context.Context) (*capture.Frame, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(40 * time.Millisecond):
	}
	return capture.NewFrame(capture.Format{Width: 1920, Height: 1080, Pixel: "YUYV", Stride: 3840}, s.frames[s.index.Load()], nil), nil
}
func (*synthetic) Close()                {}
func (*synthetic) InvalidFrames() uint64 { return 0 }

func TestModelDelta(t *testing.T) {
	if os.Getenv("KVM_TEST_PPOCR") != "1" {
		t.Skip("set KVM_TEST_PPOCR=1 with local worker dependencies")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	source := &synthetic{frames: [2][]byte{textFrame("Open Project"), textFrame("Close Project")}}
	feed := &capture.Feed{Open: func(capture.Config) (capture.Source, error) { return source, nil }}
	go feed.Run(ctx, capture.Config{}, true, func() {})
	w := &worker{path: "../../scripts/ppocr_worker.py"}
	defer w.close()
	v := vision.New(feed, image.Rectangle{}, w)
	for !v.Status().Online {
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(5 * time.Millisecond)
	}
	before, err := v.Observe(ctx, nil)
	if err != nil || len(before.Elements) != 3 || before.Elements[1].Text != "Open Project" {
		t.Fatal(before.Elements, err)
	}
	source.index.Store(1)
	m, err := v.WaitFor(ctx, vision.TextCondition{Query: "Close Project", IgnoreSpaces: true, Timeout: 3 * time.Second})
	if err != nil || m.TimedOut {
		last, _ := v.Latest()
		t.Log(last.Elements, last.Refreshed)
		t.Fatal(m, err)
	}
	current, ok := v.Latest()
	if !ok || len(current.Refreshed) != 1 || current.Refreshed[0].Rect().Dy() >= 540 {
		t.Fatal(current)
	}
	delta, err := v.Changes(ctx, nil, "", before.Revision)
	if err != nil || delta.Reset || len(delta.Updated) != 1 || len(delta.Removed) != 1 || delta.Updated[0].ID != m.Element.ID || delta.Removed[0] != before.Elements[1].ID {
		t.Fatal(delta, err)
	}
	t.Logf("full=%dms partial=%dms refreshed=%v updated=1 removed=1", before.OCRMillis, current.OCRMillis, current.Refreshed)
}
