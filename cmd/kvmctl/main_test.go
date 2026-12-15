package main

import (
	"testing"

	"kvm-hub/internal/capture"
)

func TestHorizontalDetail(t *testing.T) {
	// Odd columns are interpolated. Chroma and stride padding are unrelated.
	data := []byte{0, 128, 100, 255, 200, 0, 100, 129, 0, 128, 100, 255, 77, 77}
	f := capture.NewFrame(capture.Format{Width: 6, Height: 2, Stride: 14, Pixel: "YUYV"}, append(data, data[:12]...), nil)
	defer f.Release()
	if even, odd := horizontalDetail(f); even != 100 || odd != 0 {
		t.Fatal(even, odd)
	}
}
