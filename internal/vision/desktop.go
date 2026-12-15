package vision

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"strings"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/layout"
)

// layoutTracker isolates desktop window layout state, gating, and concurrency
// from the OCR channel so GPU layout inference never blocks NPU OCR requests.
type layoutTracker struct {
	detector layout.Provider
	busy     chan struct{}
	record   *desktopRecord
	serial   uint64
}

func newLayoutTracker(detector layout.Provider) layoutTracker {
	if detector == nil {
		detector = layout.Windows{}
	}
	return layoutTracker{detector: detector, busy: make(chan struct{}, 1)}
}

// NewWithLayout allows a workstation to replace geometry inference without
// changing the OCR provider or asking the capture backend for a second frame.
func NewWithLayout(feed backend.Frames, active image.Rectangle, provider PerceptionProvider, detector layout.Provider) *Engine {
	v := New(feed, active, provider)
	if detector != nil {
		v.layout.detector = detector
	}
	return v
}

type desktopRecord struct {
	sample   Sample
	scene    layout.Scene
	names    []string
	revision string
}

func (v *Engine) previousDesktop() *desktopRecord {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.layout.record
}

func (v *Engine) caption(ctx context.Context, gray *image.Gray, r image.Rectangle) (string, error) {
	select {
	case v.ocr <- struct{}{}:
		defer func() { <-v.ocr }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	var lines []Element
	var err error
	if p, ok := v.provider.(BlockProvider); ok {
		lines, err = p.RecognizeBlock(ctx, gray, r)
	} else {
		lines, err = v.provider.Recognize(ctx, gray, r)
	}
	if err != nil {
		return "", err
	}
	for _, line := range lines {
		if line.Confidence >= .6 && line.Bounds.Rect().In(r) {
			text := []rune(strings.TrimSpace(line.Text))
			return string(text[:min(len(text), 128)]), nil
		}
	}
	return "", nil
}

// snapshotColor acquires a color frame and derives a matching grayscale plane
// from that exact same capture so color VLM inference and luma refinement/OCR
// never observe different frames.
func (v *Engine) snapshotColor(ctx context.Context) (Sample, image.Image, error) {
	if err := v.acquire(); err != nil {
		return Sample{}, nil, err
	}
	defer v.release()
	s, img, err := v.read(ctx, true, nil)
	if err != nil {
		return Sample{}, nil, err
	}
	if s.Gray == nil {
		bounds := img.Bounds()
		g := image.NewGray(bounds)
		draw.Draw(g, bounds, img, bounds.Min, draw.Src)
		s.Gray = g
	}
	return s, img, nil
}

// verifyLayout validates a previously issued layout selection against a fresh
// grayscale sample using the fast 4-signal layout gate (< 0.4 ms, zero allocs).
// It never runs the slow layout provider during kvm_read / kvm_code.
func (v *Engine) verifyLayout(s Sample, sel layout.Selection) (layout.Desktop, error) {
	old := v.previousDesktop()
	if old == nil || old.revision != sel.Revision || old.sample.Gen != s.Gen || old.sample.Active != s.Active || old.sample.Gray.Bounds() != s.Gray.Bounds() {
		return layout.Desktop{}, errors.New("stale window layout, call kvm_desktop again")
	}
	if old.sample.Gray != s.Gray {
		if stable, _ := layout.Stable(old.sample.Gray, s.Gray, s.Active, old.scene); !stable {
			return layout.Desktop{}, errors.New("stale window layout, call kvm_desktop again")
		}
	}
	return old.scene.Describe(s.Gray.Bounds().Size(), old.revision, old.names), nil
}

// Serialized on v.layout.busy independently of v.ocr so slow GPU layout calls
// do not block concurrent NPU OCR reads. Never publishes a title scan as an
// input observation, and never OCRs the body using a different sample than layout.
func (v *Engine) inspect(ctx context.Context, s Sample, colorImg image.Image, epoch uint64, force bool) (layout.Desktop, error) {
	old := v.previousDesktop()
	size := s.Gray.Bounds().Size()
	detector := v.layout.detector
	if detector == nil {
		return layout.Desktop{}, errors.New("layout detection unavailable")
	}
	if old != nil && (old.sample.Gen != s.Gen || old.sample.Active != s.Active || old.sample.Gray.Bounds() != s.Gray.Bounds()) {
		old = nil
	}
	if !force && old != nil {
		if old.sample.Gray == s.Gray {
			return old.scene.Describe(size, old.revision, old.names), nil
		}
		if stable, _ := layout.Stable(old.sample.Gray, s.Gray, s.Active, old.scene); stable {
			return old.scene.Describe(size, old.revision, old.names), nil
		}
	}

	var scene layout.Scene
	var err error
	if cp, ok := detector.(layout.ColorProvider); ok {
		if colorImg == nil {
			s, colorImg, err = v.snapshotColor(ctx)
			if err != nil {
				return layout.Desktop{}, err
			}
			size = s.Gray.Bounds().Size()
		}
		scene, err = cp.DetectColor(ctx, colorImg, s.Gray, s.Active)
	} else {
		scene, err = detector.Detect(ctx, s.Gray, s.Active)
	}
	if err != nil {
		return layout.Desktop{}, err
	}

	same := old != nil && old.scene.Equal(scene)
	names := make([]string, len(scene.Windows))
	for i, c := range scene.Windows {
		if c.Bounds.Empty() || !c.Bounds.In(s.Active) || !c.Title.In(c.Bounds) || !c.Content.In(c.Bounds) || !c.Label.In(c.Title) || !c.Vertical.In(c.Bounds) || !c.Horizontal.In(c.Bounds) {
			return layout.Desktop{}, errors.New("invalid window geometry")
		}
		if c.Title.Empty() {
			continue
		}
		// Reuse prior title OCR whenever an identical title/label patch survived unchanged.
		reused := false
		if old != nil {
			for j, ow := range old.scene.Windows {
				if ow.Title == c.Title && ow.Label == c.Label && samePixels(old.sample.Gray, s.Gray, c.Title) {
					names[i] = old.names[j]
					reused = true
					break
				}
			}
		}
		if reused {
			continue
		}
		same = false
		if c.Label.Empty() {
			continue
		}
		names[i], err = v.caption(ctx, s.Gray, c.Label)
		if err != nil {
			return layout.Desktop{}, err
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.epoch != epoch {
		return layout.Desktop{}, errors.New("observation session ended")
	}
	if !same {
		v.layout.serial++
	}
	revision := fmt.Sprintf("%s-l%x", v.prefix, v.layout.serial)
	v.layout.record = &desktopRecord{s, scene, names, revision}
	return scene.Describe(size, revision, names), nil
}

func (v *Engine) Desktop(ctx context.Context) (layout.Desktop, error) {
	return v.DesktopForce(ctx, false)
}

func (v *Engine) DesktopForce(ctx context.Context, force bool) (layout.Desktop, error) {
	select {
	case v.layout.busy <- struct{}{}:
		defer func() { <-v.layout.busy }()
	default:
		return layout.Desktop{}, errors.New("layout detection busy")
	}
	v.mu.RLock()
	epoch, old := v.epoch, v.layout.record
	v.mu.RUnlock()
	var prev *record
	if old != nil {
		prev = &record{sample: old.sample}
	}
	s, err := v.snapshot(ctx, prev)
	if err != nil {
		return layout.Desktop{}, err
	}
	return v.inspect(ctx, s, nil, epoch, force)
}

func (v *Engine) ReadWindow(ctx context.Context, sel layout.Selection, mode string) (Observation, error) {
	if sel.WindowID == "" || sel.Revision == "" {
		return Observation{}, errors.New("window_id and layout_revision required together")
	}
	return v.readRegion(ctx, nil, mode, &sel)
}
