package vision

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/layout"
)

type Box [4]int

func box(r image.Rectangle) Box { return Box{r.Min.X, r.Min.Y, r.Max.X, r.Max.Y} }
func (b Box) Rect() image.Rectangle {
	return image.Rectangle{Min: image.Pt(b[0], b[1]), Max: image.Pt(b[2], b[3])}
}
func region(b []int, active image.Rectangle) (image.Rectangle, error) {
	if b == nil {
		return active, nil
	}
	if len(b) == 4 {
		r := Box(b).Rect()
		if !r.Empty() && r.In(active) {
			return r, nil
		}
	}
	return image.Rectangle{}, errors.New("roi must be [x1,y1,x2,y2] inside the active image, right/bottom exclusive")
}

type Observation struct {
	Revision      string `json:"revision,omitempty"`
	Refreshed     []Box  `json:"refreshed,omitempty"`
	sourceVersion uint64
	Dark          bool      `json:"dark,omitempty"`
	Mode          string    `json:"mode,omitempty"`
	Cached        bool      `json:"cached,omitempty"`
	ID            string    `json:"frame_id"`
	Generation    uint64    `json:"generation"`
	Timestamp     time.Time `json:"timestamp"`
	Width         int       `json:"width"`
	Height        int       `json:"height"`
	Active        Box       `json:"active"`
	ROI           Box       `json:"roi"`
	Elements      []Element `json:"elements"`
	Truncated     bool      `json:"truncated,omitempty"`
	Change        *Change   `json:"change,omitempty"`
	Hint          string    `json:"hint,omitempty"`
	OCRMillis     int64     `json:"ocr_ms"`
}
type Change struct {
	ID       string  `json:"frame_id"`
	Changed  bool    `json:"changed"`
	Bounds   Box     `json:"bounds"`
	Ratio    float64 `json:"ratio"`
	TimedOut bool    `json:"timed_out,omitempty"`
	Stable   bool    `json:"stable,omitempty"`
}
type Status struct {
	sourceVersion uint64
	Online        bool    `json:"online"`
	Source        string  `json:"source"`
	Width         int     `json:"width"`
	Height        int     `json:"height"`
	FPS           float64 `json:"fps"`
	Generation    uint64  `json:"generation"`
	LastFrameMS   int64   `json:"last_frame_ms"`
	OCR           string  `json:"ocr"`
	Layout        string  `json:"layout,omitempty"`
}
type Sample struct {
	Version uint64
	ID      string
	At      time.Time
	Gen     uint64
	Active  image.Rectangle
	Gray    *image.Gray
}

func (s Sample) Stamp() capture.Stamp {
	return capture.Stamp{Generation: s.Gen, Version: s.Version}
}

type record struct {
	sample Sample
	obs    Observation
	issued time.Time
}
type Engine struct {
	layout               layoutTracker
	feed                 backend.Frames
	still                image.Image
	immutableStill       bool
	active               image.Rectangle
	provider             PerceptionProvider
	prefix               string
	mu                   sync.RWMutex
	last                 *record
	serial               uint64
	epoch, elementSerial uint64
	cache                []*entry
	claimed              bool
	slots                chan struct{}
	ocr                  chan struct{}
}

func New(feed backend.Frames, active image.Rectangle, provider PerceptionProvider) *Engine {
	var seed [8]byte
	rand.Read(seed[:])
	return &Engine{layout: newLayoutTracker(nil), feed: feed, active: active, provider: provider, prefix: hex.EncodeToString(seed[:]), slots: make(chan struct{}, 3), ocr: make(chan struct{}, 1)}
}

const maxPixels = capture.MaxSamplePixels

func OpenImage(path string, provider PerceptionProvider) (*Engine, error) {
	return OpenImageWithLayout(path, provider, nil)
}

func OpenImageWithLayout(path string, provider PerceptionProvider, detector layout.Provider) (*Engine, error) {
	f, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	c, _, e := image.DecodeConfig(f)
	if e != nil || c.Width < 2 || c.Height < 2 || c.Width > maxPixels/c.Height {
		return nil, errors.New("expected PNG/JPEG up to 4096x2304 pixels")
	}
	if _, e = f.Seek(0, 0); e != nil {
		return nil, e
	}
	img, _, e := image.Decode(f)
	if e != nil {
		return nil, e
	}
	v := NewWithLayout(nil, img.Bounds(), provider, detector)
	v.still = img
	v.immutableStill = true
	return v, nil
}
func (v *Engine) Status() Status {
	s := Status{OCR: v.provider.Name()}
	if n, ok := v.layout.detector.(layout.Namer); ok {
		s.Layout = n.Name()
	}
	if v.still != nil {
		r := v.still.Bounds()
		s.Source = "image"
		s.Online = true
		s.Width = r.Dx()
		s.Height = r.Dy()
		s.Generation = 1
		return s
	}
	st, err := v.feed.Status()
	s.Width, s.Height = st.Width, st.Height
	rate, _ := st.Rates()
	s.FPS = math.Round(rate*10) / 10
	if !st.Last.IsZero() {
		s.LastFrameMS = time.Since(st.Last).Milliseconds()
	}
	s.Generation, s.sourceVersion, s.Source = st.Generation, st.Version, st.Source
	s.Online = err == nil && st.Generation != 0 && st.Version != 0 && capture.Fresh(st.Last)
	return s
}
func (v *Engine) acquire() error {
	select {
	case v.slots <- struct{}{}:
		return nil
	default:
		return errors.New("vision busy, try later")
	}
}
func (v *Engine) release() { <-v.slots }

// Live samples are detached by the backend. Repeated stamps borrow the
// previous immutable luma plane, never a capture buffer.
func (v *Engine) read(ctx context.Context, rgb bool, previous *record) (Sample, image.Image, error) {
	var sample Sample
	color := v.still
	var bounds image.Rectangle
	if color != nil {
		bounds = color.Bounds()
		sample = Sample{Gen: 1, ID: v.prefix + "-still", At: time.Now()}
		if previous != nil && v.immutableStill && !rgb {
			sample.Active, sample.Gray = v.active, previous.sample.Gray
			return sample, nil, nil
		}
	} else {
		var after capture.Stamp
		if previous != nil && !rgb {
			after = previous.sample.Stamp()
		}
		f, err := v.feed.Sample(ctx, after, rgb)
		if err != nil {
			return Sample{}, nil, err
		}
		if f.Version == 0 || f.Generation == 0 || !capture.Fresh(f.At) {
			return Sample{}, nil, errors.New("video unavailable or stale")
		}
		if f.Stamp == after {
			sample = previous.sample
			sample.At = f.At
			return sample, nil, nil
		}
		sample = Sample{Version: f.Version, Gen: f.Generation, At: f.At, ID: fmt.Sprintf("%s-%d-%d", v.prefix, f.Generation, f.Version), Gray: f.Gray}
		color = f.Color
		switch {
		case rgb && color != nil:
			bounds = color.Bounds()
		case !rgb && f.Gray != nil:
			bounds = f.Gray.Bounds()
		default:
			return Sample{}, nil, errors.New("missing sample pixels")
		}
		if bounds.Min != (image.Point{}) || bounds.Dy() < 2 || bounds.Dx() < 2 || bounds.Dx() > maxPixels/bounds.Dy() {
			return Sample{}, nil, errors.New("invalid sample dimensions")
		}
	}
	sample.Active = v.active
	if sample.Active.Empty() {
		sample.Active = bounds
	}
	if !sample.Active.In(bounds) || sample.Active.Dx() < 2 || sample.Active.Dy() < 2 {
		return sample, nil, errors.New("invalid active rectangle for capture mode")
	}
	if rgb {
		return sample, color, nil
	}
	if sample.Gray == nil {
		g := image.NewGray(bounds)
		draw.Draw(g, bounds, color, bounds.Min, draw.Src)
		sample.Gray = g
	}
	return sample, nil, nil
}

// Recheck uses a prior observation only if the source confirms the exact
// generation and content version are still live.
func (v *Engine) Recheck(ctx context.Context, base Sample) (Sample, error) {
	return v.snapshot(ctx, &record{sample: base})
}

func (v *Engine) Snapshot() (Sample, error) {
	return v.SnapshotContext(context.Background())
}

func (v *Engine) SnapshotContext(ctx context.Context) (Sample, error) {
	return v.snapshot(ctx, nil)
}

// Freeze returns a detached preview and a private observation history for
// that exact frame. The caller must treat the returned image as immutable.
func (v *Engine) Freeze() (*Engine, image.Image, error) {
	if err := v.acquire(); err != nil {
		return nil, nil, err
	}
	defer v.release()
	s, img, err := v.read(context.Background(), true, nil)
	if err != nil {
		return nil, nil, err
	}
	frozen := NewWithLayout(nil, s.Active, v.provider, v.layout.detector)
	frozen.still = img
	frozen.immutableStill = true
	return frozen, img, nil
}

func (v *Engine) snapshot(ctx context.Context, previous *record) (Sample, error) {
	if err := v.acquire(); err != nil {
		return Sample{}, err
	}
	defer v.release()
	s, _, e := v.read(ctx, false, previous)
	return s, e
}

func (v *Engine) Screenshot(ctx context.Context, roi []int) (string, Box, []byte, error) {
	if e := v.acquire(); e != nil {
		return "", Box{}, nil, e
	}
	defer v.release()
	s, img, err := v.read(ctx, true, nil)
	if err != nil {
		return "", Box{}, nil, err
	}
	r, e := region(roi, s.Active)
	if e != nil {
		return "", Box{}, nil, e
	}
	dst := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	draw.Draw(dst, dst.Bounds(), img, r.Min, draw.Src)
	var b bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if e = enc.Encode(&b, dst); e != nil {
		return "", Box{}, nil, e
	}
	return s.ID, box(r), b.Bytes(), nil
}

func (v *Engine) current() *record {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.last
}
func (v *Engine) Latest() (Observation, bool) {
	rec := v.current()
	if rec == nil {
		return Observation{}, false
	}
	s := v.Status()
	if !s.Online || s.Generation != rec.sample.Gen {
		return Observation{}, false
	}
	return rec.obs, true
}
func (v *Engine) Observe(ctx context.Context, roi []int) (Observation, error) {
	return v.Read(ctx, roi, "")
}

func samePixels(a, b *image.Gray, r image.Rectangle) bool {
	if a == b {
		return true
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		i, j := a.PixOffset(r.Min.X, y), b.PixOffset(r.Min.X, y)
		if !bytes.Equal(a.Pix[i:i+r.Dx()], b.Pix[j:j+r.Dx()]) {
			return false
		}
	}
	return true
}

// Limited-range YUYV commonly represents black as 16. This flag describes
// pixels only, not the power or lock state of the target.
func darkRegion(g *image.Gray, r image.Rectangle) bool {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		i := g.PixOffset(r.Min.X, y)
		for _, v := range g.Pix[i : i+r.Dx()] {
			if v > 24 {
				return false
			}
		}
	}
	return true
}

// Read issues a fresh observation even when no recognition is requested.
func (v *Engine) Read(ctx context.Context, roi []int, mode string) (Observation, error) {
	return v.readRegion(ctx, roi, mode, nil)
}

func (v *Engine) readRegion(ctx context.Context, roi []int, mode string, sel *layout.Selection) (Observation, error) {
	if mode != "" && mode != "block" && mode != "diff" {
		return Observation{}, errors.New("expected default, block or diff mode")
	}
	select {
	case v.ocr <- struct{}{}:
		defer func() { <-v.ocr }()
	default:
		return Observation{}, errors.New("OCR busy")
	}
	v.mu.RLock()
	epoch := v.epoch
	v.mu.RUnlock()
	prev := v.current()
	baseline := prev
	if sel != nil {
		old := v.previousDesktop()
		if old == nil || old.revision != sel.Revision {
			return Observation{}, errors.New("stale window layout, call kvm_desktop again")
		}
		baseline = &record{sample: old.sample}
	}
	s, err := v.snapshot(ctx, baseline)
	if err != nil {
		return Observation{}, err
	}
	if sel != nil {
		d, e := v.verifyLayout(s, *sel)
		if e != nil {
			return Observation{}, e
		}
		b, suggested, e := d.Resolve(*sel)
		if e != nil {
			return Observation{}, e
		}
		roi = b[:]
		if mode == "" {
			mode = suggested
		}
	}
	r, err := region(roi, s.Active)
	if err != nil {
		return Observation{}, err
	}
	b := s.Gray.Bounds()
	o := Observation{sourceVersion: s.Version, ID: s.ID, Generation: s.Gen, Timestamp: s.At, Width: b.Dx(), Height: b.Dy(), ROI: box(r), Active: box(s.Active)}
	o.Mode = mode
	base := v.lookup(o.scope())
	same := prev != nil && prev.sample.Gen == s.Gen && prev.sample.Gray.Bounds() == b
	if same {
		diff := Compare(prev.sample, s, r)
		o.Change = &diff
	}
	if mode == "diff" {
		o.Elements = []Element{}
		o.Dark = darkRegion(s.Gray, r)
	} else if base != nil && samePixels(base.sample.Gray, s.Gray, r) {
		o.Cached = true
		o.Elements = base.latest().Elements
		o.Hint = base.latest().Hint
		o.Truncated = base.latest().Truncated
	} else {
		start := time.Now()
		elements, regions, e := v.recognize(ctx, s.Gray, r, mode, base)
		o.Refreshed = regions
		if e != nil {
			return Observation{}, e
		}
		o.OCRMillis = time.Since(start).Milliseconds()
		o.Elements = make([]Element, 0, min(len(elements), 256))
		high := 0
		for _, item := range elements {
			if len(o.Elements) >= 256 {
				o.Truncated = true
				break
			}
			rr := item.Bounds.Rect()
			if rr.Empty() || !rr.In(r) {
				continue
			}
			x, y := (rr.Min.X+rr.Max.X-1)/2, (rr.Min.Y+rr.Max.Y-1)/2

			item.Center = [2]int{x, y}
			item.Normalized = [2]float64{float64(x-s.Active.Min.X) / float64(s.Active.Dx()-1), float64(y-s.Active.Min.Y) / float64(s.Active.Dy()-1)}
			if item.Confidence >= 0.6 {
				high++
			}
			o.Elements = append(o.Elements, item)
		}
		if len(o.Elements) == 0 {
			o.Hint = "No text detected. Try a smaller ROI or an authorized screenshot."
		} else if high*2 < len(o.Elements) {
			o.Hint = "Low confidence. Verify the target using an ROI."
		}
	}
	if ctx.Err() != nil {
		return Observation{}, ctx.Err()
	}
	if now := v.Status(); !now.Online || now.Generation != s.Gen {
		return Observation{}, errors.New("stream changed during observation")
	}
	return v.publish(s, o, base, epoch)
}

func Find(o Observation, query string) (Observation, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return Observation{}, errors.New("query required")
	}
	items := []Element{}
	for _, el := range o.Elements {
		if strings.Contains(strings.ToLower(el.Text), q) {
			items = append(items, el)
		}
	}
	o.Elements = items
	return o, nil
}

// Compare ignores low-level luma noise. Coordinates are always full-frame.
func Compare(a, b Sample, r image.Rectangle) Change {
	d := Change{ID: b.ID}
	if a.Gen == b.Gen && a.Gray == b.Gray {
		return d
	}
	if a.Gen != b.Gen || a.Gray.Bounds() != b.Gray.Bounds() {
		d.Changed = true
		d.Bounds = box(r)
		d.Ratio = 1
		return d
	}
	x0, y0, x1, y1, n := r.Max.X, r.Max.Y, r.Min.X, r.Min.Y, 0
	for y := r.Min.Y; y < r.Max.Y; y++ {
		pa, pb := a.Gray.Pix[y*a.Gray.Stride:], b.Gray.Pix[y*b.Gray.Stride:]
		for x := r.Min.X; x < r.Max.X; x++ {
			delta := int(pa[x]) - int(pb[x])
			if delta >= -10 && delta <= 10 {
				continue
			}
			n++
			x0 = min(x0, x)
			x1 = max(x1, x+1)
			y0 = min(y0, y)
			y1 = y + 1
		}
	}
	if n > 0 {
		d.Changed = true
		d.Bounds = Box{x0, y0, x1, y1}
		d.Ratio = float64(n) / float64(r.Dx()*r.Dy())
	}
	return d
}

// Forget drops a disconnected client's cached OCR and invalidates its targets.
func (v *Engine) Forget() {
	v.mu.Lock()
	v.last = nil
	v.cache = nil
	v.layout.record = nil
	v.epoch++
	v.mu.Unlock()
}

func (v *Engine) Reference(id string) (Sample, Observation, error) {
	rec := v.current()
	if rec == nil || id == "" || rec.obs.ID != id || time.Since(rec.issued) > 30*time.Second {
		return Sample{}, Observation{}, errors.New("unknown or expired frame_id, observe again")
	}
	return rec.sample, rec.obs, nil
}

func (v *Engine) Wait(ctx context.Context, base Sample, roi []int, timeout time.Duration) (Change, error) {
	return v.WaitChange(ctx, base, ChangeCondition{ROI: roi, Timeout: timeout})
}

type ChangeCondition struct {
	ROI             []int
	Timeout, Stable time.Duration
	MinRatio        float64
}

// Compare against the original frame for the result, and against a fixed
// candidate for stability so small successive changes cannot hide a redraw.
type settling struct {
	candidate Sample
}

func (w *settling) update(base, s Sample, r image.Rectangle, c ChangeCondition) (Change, bool) {
	d := Compare(base, s, r)
	if !d.Changed || d.Ratio < c.MinRatio {
		w.candidate = Sample{}
		return d, false
	}
	if c.Stable == 0 {
		return d, true
	}
	if w.candidate.Gray == nil {
		w.candidate = s
		return d, false
	}
	if delta := Compare(w.candidate, s, r); delta.Changed && delta.Ratio >= c.MinRatio {
		w.candidate = s
		return d, false
	}
	d.Stable = s.At.Sub(w.candidate.At) >= c.Stable
	return d, d.Stable
}

func (v *Engine) WaitChange(ctx context.Context, base Sample, c ChangeCondition) (Change, error) {
	if c.Timeout <= 0 || c.Timeout > 15*time.Second {
		return Change{}, errors.New("timeout must be 1..15000 ms")
	}
	if c.Stable < 0 || c.Stable >= c.Timeout || !(c.MinRatio >= 0 && c.MinRatio <= 1) {
		return Change{}, errors.New("stable_ms must be nonnegative and below timeout_ms; min_ratio must be in [0,1]")
	}
	r, e := region(c.ROI, base.Active)
	if e != nil {
		return Change{}, e
	}
	if e = v.acquire(); e != nil {
		return Change{}, e
	}
	defer v.release()
	timer := time.NewTimer(c.Timeout)
	defer timer.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var state settling
	prev := record{sample: base}
	for {
		s, _, e := v.read(ctx, false, &prev)
		if e != nil {
			return Change{}, e
		}
		if base.Gen != s.Gen || base.Active != s.Active || base.Gray.Bounds() != s.Gray.Bounds() {
			return Change{}, errors.New("stream restarted, observe again")
		}
		prev.sample = s
		if d, ok := state.update(base, s, r, c); ok {
			return d, nil
		}
		select {
		case <-ctx.Done():
			return Change{}, ctx.Err()
		case <-timer.C:
			return Change{ID: s.ID, TimedOut: true}, nil
		case <-tick.C:
		}
	}
}

// Claim consumes the newest observation once, even if a subsequent
// serial response is lost. A repeat requires a fresh observation.
func (v *Engine) Claim(id string) (Sample, Observation, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.last == nil || v.claimed || v.last.obs.ID != id || time.Since(v.last.sample.At) > 15*time.Second {
		return Sample{}, Observation{}, errors.New("expired, used or unknown frame_id; observe again")
	}
	v.claimed = true
	return v.last.sample, v.last.obs, nil
}

// Probe recognizes an already detached region without publishing a new
// observation, changing the OCR cache or granting an input token.
func (v *Engine) Probe(ctx context.Context, s Sample, r image.Rectangle) ([]Element, error) {
	if r.Empty() || !r.In(s.Active) || !r.In(s.Gray.Bounds()) {
		return nil, errors.New("invalid probe area")
	}
	select {
	case v.ocr <- struct{}{}:
		defer func() { <-v.ocr }()
	default:
		return nil, errors.New("OCR busy")
	}
	items, err := v.provider.Recognize(ctx, s.Gray, r)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if st := v.Status(); !st.Online || st.Generation != s.Gen {
		return nil, errors.New("stream changed during probe")
	}
	var result []Element
	for _, el := range items[:min(256, len(items))] {
		if b := el.Bounds.Rect(); !b.Empty() && b.In(r) {
			result = append(result, el)
		}
	}
	return result, nil
}
