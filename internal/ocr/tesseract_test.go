package ocr

import (
	"image"
	"kvm-hub/internal/vision"
	"testing"
)

func TestTSV(t *testing.T) {
	tsv := "5\t1\t1\t1\t1\t1\t0\t2\t20\t20\t96\t设\n5\t1\t1\t1\t1\t2\t28\t2\t20\t20\t84\t备\n"
	items := lines([]byte(tsv), image.Rect(12, 50, 90, 90), 2)
	if len(items) != 1 || items[0].Bounds != (vision.Box{12, 51, 36, 61}) || items[0].Text != "设备" || items[0].Confidence != .9 {
		t.Fatal(items)
	}
}
