package ocr

import (
	"image"
	"kvm-hub/internal/vision"
	"testing"
)

func TestTSV(t *testing.T) {
	tsv := "5\t1\t1\t1\t1\t1\t0\t2\t20\t20\t96\t设\n5\t1\t1\t1\t1\t2\t28\t2\t20\t20\t84\t备\n"
	items := lines([]byte(tsv), image.Rect(12, 50, 90, 90), 2, 0)
	if len(items) != 1 || items[0].Bounds != (vision.Box{12, 51, 36, 61}) || items[0].Text != "设备" || items[0].Confidence != .9 {
		t.Fatal(items)
	}
}

func TestPrepareUsesOnlySelectionAndKeepsLightBackground(t *testing.T) {
	r := image.Rect(5, 4, 9, 8)
	for _, bg := range []byte{15, 240} {
		g := image.NewGray(image.Rect(0, 0, 20, 20))
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				g.Pix[g.PixOffset(x, y)] = bg
			}
		}
		g.Pix[g.PixOffset(5, 4)] = 255 - bg
		img := prepare(g, r, 2, 10, true)
		if img.GrayAt(0, 0).Y != 240 || img.GrayAt(10, 10).Y != 15 || img.GrayAt(17, 17).Y != 240 {
			t.Fatal(bg, img.GrayAt(0, 0), img.GrayAt(10, 10), img.GrayAt(17, 17))
		}
	}
	tsv := "5\t1\t1\t1\t1\t1\t9\t10\t12\t6\t96\t@Foo\n"
	items := lines([]byte(tsv), r, 2, 10)
	if len(items) != 1 || items[0].Bounds != (vision.Box{5, 4, 9, 7}) {
		t.Fatal(items)
	}
}
