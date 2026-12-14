package ocr

import (
	"context"
	"errors"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kvm-hub/internal/vision"
)

type testFallback struct{ mode string }

func (*testFallback) Name() string { return "test" }
func (f *testFallback) Recognize(context.Context, *image.Gray, image.Rectangle) ([]vision.Element, error) {
	f.mode = "sparse"
	return nil, nil
}
func (f *testFallback) RecognizeBlock(context.Context, *image.Gray, image.Rectangle) ([]vision.Element, error) {
	f.mode = "block"
	return nil, nil
}

func TestRegionAuto(t *testing.T) {
	base := new(testFallback)
	dir := t.TempDir()
	t.Setenv("KVM_OCR_MODELS", dir)
	auto := Config{language: "auto"}
	p, closeProvider := auto.OpenRegion(base)
	closeProvider()
	if p != base {
		t.Fatal("missing weights must preserve default")
	}
	for _, name := range []string{"ch_PP-OCRv5_det_mobile.onnx", "ch_PP-OCRv5_rec_mobile.onnx", "ppocrv5_dict.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, cfg := range []Config{{language: "eng"}, {language: "auto", worker: "custom"}} {
		p, closeProvider := cfg.OpenRegion(base)
		closeProvider()
		if p != base {
			t.Fatal("explicit provider overwritten")
		}
	}
	t.Setenv("PATH", dir) // missing interpreter
	p, closeProvider = auto.OpenRegion(base)
	defer closeProvider()
	if p.Name() != "PP-OCRv5" {
		t.Fatal(p.Name())
	}
	g := image.NewGray(image.Rect(0, 0, 12, 12))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Recognize(ctx, g, g.Rect); !errors.Is(err, context.Canceled) || base.mode != "" {
		t.Fatal(err, base.mode)
	}
	if _, err := p.(vision.BlockProvider).RecognizeBlock(t.Context(), g, g.Rect); err != nil || base.mode != "block" || !strings.Contains(p.Name(), "test") {
		t.Fatal(err, base.mode, p.Name())
	}
	if _, err := p.Recognize(t.Context(), g, g.Rect); err != nil || base.mode != "sparse" {
		t.Fatal(err, base.mode)
	}
}
