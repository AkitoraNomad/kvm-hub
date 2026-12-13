//go:build mygo

package main

import (
	"image"
	"os"
	"testing"

	"github.com/egoist/mygo/plugins/render"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"
)

// Compares the actual MyGo shader and texture transport against the Go
// conversion. Use alternating luma and extreme Cr, including RGB > alpha.
func TestPackedShader(t *testing.T) {
	fx := shader.MustCompile(packedShader)
	src := make([]byte, pixels*2)
	for i := 0; i < len(src); i += 4 {
		src[i], src[i+1], src[i+2], src[i+3] = byte(16+(i/4)%220), byte(16+(i/row)%225), byte(235-(i/4)%220), byte(16+(i/16)%225)
	}
	if file := os.Getenv("CHECK_YUYV"); file != "" {
		data, err := os.ReadFile(file)
		if err != nil || len(data) != len(src) {
			t.Fatalf("expected 1080p YUYV: %d bytes, %v", len(data), err)
		}
		src = data
	}
	want := newSurface("rgba")
	want.prepare("rgba", src, row)
	s := newSurface("packed")
	s.prepare("packed", src, row)
	bm := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))
	bm.Update(s.rgba)
	comp := render.Composition{Width: width, Height: height, Frames: 1, View: func(c *ui.Context, _ render.Frame) {
		ui.Box(c).Fill().Draw(func(p *ui.Painter, r ui.Rect) {
			fx.Draw(p, r, shader.Options{Images: [4]*ui.Bitmap{bm}})
		})
	}}
	got, err := render.Still(comp, 0, render.Options{Workers: 1, Renderer: render.GPU})
	if err != nil {
		t.Fatal(err)
	}
	var worst, sum, bad int
	for i, b := range want.rgba.Pix {
		if i%4 == 3 {
			continue
		}
		d := int(b) - int(got.Pix[i])
		d = max(d, -d)
		sum += d
		worst = max(worst, d)
		if d > 2 {
			bad++
		}
	}
	t.Logf("RGB samples=%d MAE=%.5f max=%d over2=%d", pixels*3, float64(sum)/(pixels*3), worst, bad)
	if bad != 0 {
		t.Fatal("packed path changes sample values")
	}
}
