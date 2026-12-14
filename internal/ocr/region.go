package ocr

import (
	"context"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"sync/atomic"

	"kvm-hub/internal/vision"
	"kvm-hub/scripts"
)

// OpenRegion selects a local provider for interactive selections only. An
// explicit backend always wins and remains shared with MCP.
func (c *Config) OpenRegion(base vision.PerceptionProvider) (vision.PerceptionProvider, func()) {
	if c.language != "auto" || c.worker != "" {
		return base, func() {}
	}
	dir := os.Getenv("KVM_OCR_MODELS")
	if dir == "" {
		exe, err := os.Executable()
		if err != nil || filepath.Base(filepath.Dir(exe)) != "bin" {
			return base, func() {}
		}
		dir = filepath.Join(filepath.Dir(exe), "..", ".cache", "ocr")
	}
	for _, file := range []string{"ch_PP-OCRv5_det_mobile.onnx", "ch_PP-OCRv5_rec_mobile.onnx", "ppocrv5_dict.txt"} {
		info, err := os.Stat(filepath.Join(dir, file))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return base, func() {}
		}
	}
	// Do not execute a script or import Python modules from the current directory.
	w := &worker{path: "python3", args: []string{"-I", "-c", scripts.PPOCR}, env: []string{"KVM_OCR_MODELS=" + dir}}
	return &regionOCR{primary: w, fallback: base}, w.close
}

type regionOCR struct {
	primary  *worker
	fallback vision.PerceptionProvider
	failed   atomic.Bool
}

func (p *regionOCR) Name() string {
	if p.failed.Load() {
		return "回退 " + p.fallback.Name()
	}
	return "PP-OCRv5"
}

func (p *regionOCR) Recognize(ctx context.Context, g *image.Gray, r image.Rectangle) ([]vision.Element, error) {
	return p.read(ctx, g, r, "sparse")
}

func (p *regionOCR) RecognizeBlock(ctx context.Context, g *image.Gray, r image.Rectangle) ([]vision.Element, error) {
	return p.read(ctx, g, r, "block")
}

func (p *regionOCR) read(ctx context.Context, g *image.Gray, r image.Rectangle, mode string) ([]vision.Element, error) {
	items, err := p.primary.recognize(ctx, g, r, mode)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	p.failed.Store(err != nil)
	if err == nil {
		return items, nil
	}
	fmt.Fprintln(os.Stderr, "region PP-OCR unavailable:", err)
	if b, ok := p.fallback.(vision.BlockProvider); mode == "block" && ok {
		return b.RecognizeBlock(ctx, g, r)
	}
	return p.fallback.Recognize(ctx, g, r)
}
