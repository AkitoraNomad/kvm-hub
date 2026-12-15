package vision

import (
	"context"
	"errors"
	"fmt"
	"image"
	"slices"
	"strings"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/layout"
)

// NewWithLayout allows a workstation to replace geometry inference without
// changing the OCR provider or asking the capture backend for a second frame.
func NewWithLayout(feed backend.Frames, active image.Rectangle, provider PerceptionProvider, detector layout.Provider) *Engine {
	v := New(feed, active, provider)
	v.detector = detector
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
	return v.desktop
}

func (v *Engine) caption(ctx context.Context, gray *image.Gray, r image.Rectangle) (string, error) {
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

// Serialized with ordinary OCR. Never publish a title scan as an input
// observation, and never OCR the body using a different sample than layout.
func (v *Engine) inspect(ctx context.Context, s Sample, epoch uint64) (layout.Desktop, error) {
	old := v.previousDesktop()
	size := s.Gray.Bounds().Size()
	if v.detector == nil {
		return layout.Desktop{}, errors.New("layout detection unavailable")
	}
	if old != nil && (old.sample.Gen != s.Gen || old.sample.Active != s.Active || old.sample.Gray.Bounds() != s.Gray.Bounds()) {
		old = nil
	}
	if old != nil && old.sample.Gray == s.Gray {
		return old.scene.Describe(size, old.revision, old.names), nil
	}
	scene, err := v.detector.Detect(ctx, s.Gray, s.Active)
	if err != nil {
		return layout.Desktop{}, err
	}
	same := old != nil && old.scene.Taskbar == scene.Taskbar && slices.Equal(old.scene.Windows, scene.Windows)
	names := make([]string, len(scene.Windows))
	for i, c := range scene.Windows {
		if c.Bounds.Empty() || !c.Bounds.In(s.Active) || !c.Title.In(c.Bounds) || !c.Content.In(c.Bounds) || !c.Label.In(c.Title) || !c.Vertical.In(c.Bounds) || !c.Horizontal.In(c.Bounds) {
			return layout.Desktop{}, errors.New("invalid window geometry")
		}
		if c.Title.Empty() {
			continue
		}
		if old != nil && i < len(old.scene.Windows) && old.scene.Windows[i].Label == c.Label && old.scene.Windows[i].Title == c.Title && samePixels(old.sample.Gray, s.Gray, c.Title) {
			names[i] = old.names[i]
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
		v.layoutSerial++
	}
	revision := fmt.Sprintf("%s-l%x", v.prefix, v.layoutSerial)
	v.desktop = &desktopRecord{s, scene, names, revision}
	return scene.Describe(size, revision, names), nil
}

func (v *Engine) Desktop(ctx context.Context) (layout.Desktop, error) {
	select {
	case v.ocr <- struct{}{}:
		defer func() { <-v.ocr }()
	default:
		return layout.Desktop{}, errors.New("OCR busy")
	}
	v.mu.RLock()
	epoch, old := v.epoch, v.desktop
	v.mu.RUnlock()
	var prev *record
	if old != nil {
		prev = &record{sample: old.sample}
	}
	s, err := v.snapshot(ctx, prev)
	if err != nil {
		return layout.Desktop{}, err
	}
	return v.inspect(ctx, s, epoch)
}

func (v *Engine) ReadWindow(ctx context.Context, sel layout.Selection, mode string) (Observation, error) {
	if sel.WindowID == "" || sel.Revision == "" {
		return Observation{}, errors.New("window_id and layout_revision required together")
	}
	return v.readRegion(ctx, nil, mode, &sel)
}
