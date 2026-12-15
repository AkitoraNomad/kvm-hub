package layout

import (
	"context"
	"errors"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWorkerProtocolAndRefinement(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "mock_layout_worker.py")
	code := `#!/usr/bin/env python3
import json, sys
print(json.dumps({"version": 1, "ready": True}), flush=True)
src = sys.stdin.buffer
for line in src:
    h = json.loads(line)
    w, ht, fmt = h["width"], h["height"], h["format"]
    nbytes = w * ht * (3 if fmt == "rgb24" else 1)
    data = src.read(nbytes)
    assert len(data) == nbytes
    resp = {
        "windows": [
            {"app": "Windows PowerShell", "maximized": False, "bbox": [108, 76, 512, 355], "z_index": 0, "active": True},
            {"app": "Google Chrome", "maximized": True, "bbox": [0, 0, w, ht - 40], "z_index": 1, "active": False},
        ]
    }
    print(json.dumps(resp), flush=True)
`
	if err := os.WriteFile(script, []byte(code), 0o755); err != nil {
		t.Fatal(err)
	}
	w := &worker{path: script}
	defer w.Close()

	g := image.NewGray(image.Rect(0, 0, 640, 480))
	fill(g, image.Rect(0, 0, 640, 440), 230)
	fill(g, image.Rect(0, 440, 640, 480), 30)
	fill(g, image.Rect(635, 440, 636, 480), 210) // taskbar show desktop divider
	win := image.Rect(100, 80, 520, 360)
	fill(g, win, 100)
	fill(g, win.Inset(1), 12)
	fill(g, image.Rect(100, 80, 520, 110), 90)

	rgba := image.NewRGBA(g.Bounds())
	for y := 0; y < 480; y++ {
		for x := 0; x < 640; x++ {
			v := g.GrayAt(x, y).Y
			rgba.SetRGBA(x, y, color.RGBA{v, v, v, 255})
		}
	}

	scene, err := w.DetectColor(t.Context(), rgba, g, g.Bounds())
	if err != nil {
		t.Fatal(err)
	}
	if scene.Taskbar != image.Rect(0, 440, 640, 480) {
		t.Fatalf("unexpected taskbar: %v", scene.Taskbar)
	}
	if len(scene.Windows) != 2 {
		t.Fatalf("expected 2 windows, got %d", len(scene.Windows))
	}
	if scene.Windows[0].Bounds != win || scene.Windows[0].App != "Windows PowerShell" {
		t.Fatalf("unexpected refined foreground window: %+v", scene.Windows[0])
	}
	if scene.Windows[1].Bounds != image.Rect(0, 0, 640, 440) || !scene.Windows[1].Maximized {
		t.Fatalf("unexpected background window: %+v", scene.Windows[1])
	}
}

func TestWorkerFailsFastWithoutReadyHandshake(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "broken_worker.py")
	if err := os.WriteFile(script, []byte("#!/usr/bin/env python3\nimport sys\nsys.exit(2)\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	w := &worker{path: script, startTimeout: 2 * time.Second}
	defer w.Close()
	g := image.NewGray(image.Rect(0, 0, 64, 64))
	if _, err := w.Detect(t.Context(), g, g.Bounds()); err == nil {
		t.Fatal("expected error for broken worker")
	}
}

type failingLayout struct {
	calls int
	err   error
}

func (f *failingLayout) Name() string { return "broken" }
func (f *failingLayout) Detect(context.Context, *image.Gray, image.Rectangle) (Scene, error) {
	f.calls++
	return Scene{}, f.err
}

func TestFallbackCircuitBreaker(t *testing.T) {
	g := image.NewGray(image.Rect(0, 0, 800, 600))
	fill(g, g.Bounds(), 240)
	caption(g, image.Rect(0, 0, 800, 32))

	now := time.Unix(1000, 0)
	primary := &failingLayout{err: errors.New("timeout")}
	fb := NewFallback(primary, Windows{})
	fb.now = func() time.Time { return now }

	// First call fails Primary and trips 30s cooldown.
	scene, err := fb.DetectColor(t.Context(), nil, g, g.Bounds())
	if err != nil || len(scene.Windows) != 1 || primary.calls != 1 {
		t.Fatalf("first fallback failed: scene=%+v err=%v calls=%d", scene, err, primary.calls)
	}
	if fb.Name() != "fallback/geometry/windows" {
		t.Fatalf("unexpected fallback name: %s", fb.Name())
	}

	// During cooldown, Primary must NOT be retried.
	now = now.Add(15 * time.Second)
	if _, err := fb.DetectColor(t.Context(), nil, g, g.Bounds()); err != nil || primary.calls != 1 {
		t.Fatalf("circuit breaker failed to short-circuit: err=%v calls=%d", err, primary.calls)
	}

	// After 30s cooldown expires, Primary is probed once and trips 2m cooldown.
	now = now.Add(20 * time.Second)
	if _, err := fb.DetectColor(t.Context(), nil, g, g.Bounds()); err != nil || primary.calls != 2 {
		t.Fatalf("expected single probe after cooldown: err=%v calls=%d", err, primary.calls)
	}
	now = now.Add(60 * time.Second)
	if _, err := fb.DetectColor(t.Context(), nil, g, g.Bounds()); err != nil || primary.calls != 2 {
		t.Fatalf("expected 2m backoff to stay open: err=%v calls=%d", err, primary.calls)
	}

	// Explicit Reset immediately re-enables Primary.
	fb.Reset()
	if fb.Name() != "broken" {
		t.Fatalf("expected primary name after Reset, got %s", fb.Name())
	}
}
