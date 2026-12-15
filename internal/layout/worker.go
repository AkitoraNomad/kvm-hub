package layout

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// Config holds CLI/runtime options for selecting a desktop layout provider.
type Config struct {
	worker string
	strict bool
}

// Flags registers layout provider flags on fs.
func Flags(fs *flag.FlagSet) *Config {
	c := new(Config)
	fs.StringVar(&c.worker, "layout-worker", "", "trusted local layout detection executable (falls back to geometric detector on failure)")
	fs.BoolVar(&c.strict, "layout-strict", false, "do not fall back to geometric detection when -layout-worker fails")
	return c
}

// Open constructs the configured layout provider and its shutdown hook.
// Both standalone kvm-mcp and GUI share identical fallback semantics unless -layout-strict is set.
func (c *Config) Open() (Provider, func()) {
	return c.OpenWithFallback(Windows{})
}

// OpenWithFallback wraps an explicit layout worker with circuit-breaking fallback
// to base (typically layout.Windows{}). Lifecycle follows the caller via close.
func (c *Config) OpenWithFallback(base Provider) (Provider, func()) {
	if base == nil {
		base = Windows{}
	}
	if c == nil || c.worker == "" {
		return base, func() {}
	}
	w := &worker{path: c.worker, startTimeout: 20 * time.Second, timeout: 45 * time.Second}
	if c.strict {
		return w, w.Close
	}
	return NewFallback(w, base), w.Close
}

// Fallback delegates to Primary and opens a cooldown circuit breaker on failures
// so repeated 45s timeouts cannot stall desktop inspection.
type Fallback struct {
	Primary  Provider
	Fallback Provider

	mu       sync.Mutex
	now      func() time.Time
	failures int
	until    time.Time
	tripped  bool
}

// NewFallback wraps primary with exponential backoff cooldown (30s, 2m, 5m)
// before retrying after a failure.
func NewFallback(primary, fallback Provider) *Fallback {
	return &Fallback{Primary: primary, Fallback: fallback, now: time.Now}
}

func (f *Fallback) clock() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Now()
}

func (f *Fallback) Name() string {
	f.mu.Lock()
	tripped := f.tripped && f.clock().Before(f.until)
	f.mu.Unlock()
	if tripped {
		return "fallback/" + providerName(f.Fallback)
	}
	return providerName(f.Primary)
}

func providerName(p Provider) string {
	if n, ok := p.(Namer); ok {
		return n.Name()
	}
	return "layout"
}

// Reset clears the circuit breaker so the next call attempts Primary immediately.
func (f *Fallback) Reset() {
	f.mu.Lock()
	f.failures = 0
	f.until = time.Time{}
	f.tripped = false
	f.mu.Unlock()
}

func (f *Fallback) skipPrimary() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tripped && f.clock().Before(f.until)
}

func (f *Fallback) recordSuccess() {
	f.mu.Lock()
	f.failures = 0
	f.until = time.Time{}
	f.tripped = false
	f.mu.Unlock()
}

func (f *Fallback) recordFailure(err error) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures++
	var cooldown time.Duration
	switch {
	case errors.Is(err, os.ErrNotExist) || errors.Is(err, exec.ErrNotFound):
		cooldown = 10 * time.Minute
	case f.failures == 1:
		cooldown = 30 * time.Second
	case f.failures == 2:
		cooldown = 2 * time.Minute
	default:
		cooldown = 5 * time.Minute
	}
	f.until = f.clock().Add(cooldown)
	f.tripped = true
	return cooldown
}

func (f *Fallback) Detect(ctx context.Context, g *image.Gray, active image.Rectangle) (Scene, error) {
	return f.detect(ctx, nil, g, active)
}

func (f *Fallback) DetectColor(ctx context.Context, img image.Image, g *image.Gray, active image.Rectangle) (Scene, error) {
	return f.detect(ctx, img, g, active)
}

func (f *Fallback) detect(ctx context.Context, img image.Image, g *image.Gray, active image.Rectangle) (Scene, error) {
	if f.skipPrimary() {
		return f.Fallback.Detect(ctx, g, active)
	}
	var scene Scene
	var err error
	if cp, ok := f.Primary.(ColorProvider); ok && img != nil {
		scene, err = cp.DetectColor(ctx, img, g, active)
	} else {
		scene, err = f.Primary.Detect(ctx, g, active)
	}
	if err == nil {
		f.recordSuccess()
		return scene, nil
	}
	if ctx.Err() != nil {
		return Scene{}, ctx.Err()
	}
	cooldown := f.recordFailure(err)
	fmt.Fprintf(os.Stderr, "layout worker unavailable (%v), falling back for %s\n", err, cooldown)
	return f.Fallback.Detect(ctx, g, active)
}

// worker runs a lazy, persistent local child process speaking Layout Protocol v1.
// On startup the child must emit a JSON ready line {"version":1,"ready":true}
// so broken runtimes or missing weights fail fast instead of waiting for inference timeout.
type worker struct {
	path         string
	args, env    []string
	startTimeout time.Duration
	timeout      time.Duration
	mu           sync.Mutex
	closed       bool
	cmd          *exec.Cmd
	in           io.WriteCloser
	out          *bufio.Scanner
	buf          []byte // reused frame transfer buffer to avoid repeated 6 MiB allocations
}

func (w *worker) Name() string { return "worker/" + filepath.Base(w.path) }

func (w *worker) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	w.stop()
}

func (w *worker) stop() {
	if w.cmd == nil {
		return
	}
	_ = w.in.Close()
	_ = w.cmd.Process.Kill()
	_ = w.cmd.Wait()
	w.cmd, w.in, w.out = nil, nil, nil
}

type readyBanner struct {
	Version int  `json:"version"`
	Ready   bool `json:"ready"`
}

func (w *worker) start(parent context.Context) error {
	cmd := exec.Command(w.path, w.args...)
	if len(w.env) != 0 {
		cmd.Env = append(os.Environ(), w.env...)
	}
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	w.cmd, w.in, w.out = cmd, in, bufio.NewScanner(out)
	w.out.Buffer(nil, 1<<20)

	// Wait for the worker's startup ready handshake with a bounded timeout.
	st := w.startTimeout
	if st <= 0 {
		st = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, st)
	defer cancel()
	process := cmd.Process
	abort := context.AfterFunc(ctx, func() { _ = process.Kill() })
	ok := w.out.Scan()
	var banner readyBanner
	var parseErr error
	if ok {
		parseErr = json.Unmarshal(w.out.Bytes(), &banner)
	}
	if !abort() || ctx.Err() != nil {
		w.stop()
		return fmt.Errorf("layout worker startup timed out: %w", ctx.Err())
	}
	if !ok || parseErr != nil || banner.Version != 1 || !banner.Ready {
		w.stop()
		return errors.New("layout worker exited before ready handshake")
	}
	return nil
}

func (w *worker) Detect(ctx context.Context, g *image.Gray, active image.Rectangle) (Scene, error) {
	return w.run(ctx, nil, g, active)
}

func (w *worker) DetectColor(ctx context.Context, img image.Image, g *image.Gray, active image.Rectangle) (Scene, error) {
	return w.run(ctx, img, g, active)
}

type workerResponse struct {
	Windows []workerWindow `json:"windows"`
	Taskbar []int          `json:"taskbar,omitempty"`
}

type workerWindow struct {
	App       string           `json:"app,omitempty"`
	Maximized bool             `json:"maximized,omitempty"`
	BBox      []int            `json:"bbox"`
	ZIndex    *int             `json:"z_index,omitempty"`
	Active    *bool            `json:"active,omitempty"`
	Fragment  bool             `json:"fragment,omitempty"`
	Regions   map[string][]int `json:"regions,omitempty"`
}

func (w *worker) run(parent context.Context, img image.Image, g *image.Gray, active image.Rectangle) (Scene, error) {
	if g == nil {
		return Scene{}, errors.New("missing luma frame")
	}
	area := active.Intersect(g.Bounds())
	if area.Empty() {
		return Scene{}, errors.New("invalid layout region")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return Scene{}, errors.New("layout worker closed")
	}
	if err := parent.Err(); err != nil {
		return Scene{}, err
	}
	if w.cmd == nil {
		if err := w.start(parent); err != nil {
			return Scene{}, fmt.Errorf("start layout worker: %w", err)
		}
	}
	timeout := w.timeout
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	process := w.cmd.Process
	abort := context.AfterFunc(ctx, func() { _ = process.Kill() })
	raw, err := w.exchange(img, g, area)
	if !abort() || ctx.Err() != nil {
		w.stop()
		return Scene{}, ctx.Err()
	}
	if err != nil {
		w.stop()
		return Scene{}, err
	}
	return RefineScene(g, area, raw), nil
}

func (w *worker) ensureBuf(n int) []byte {
	if cap(w.buf) < n {
		w.buf = make([]byte, n)
	}
	return w.buf[:n]
}

func (w *worker) exchange(img image.Image, g *image.Gray, area image.Rectangle) (Scene, error) {
	dx, dy := area.Dx(), area.Dy()
	var format string
	var payload []byte
	if img != nil && area.In(img.Bounds()) {
		format = "rgb24"
		payload = w.packRGB(img, area)
	} else {
		format = "gray8"
		payload = w.packGray(g, area)
	}
	if _, err := fmt.Fprintf(w.in, "{\"version\":1,\"width\":%d,\"height\":%d,\"format\":%q}\n", dx, dy, format); err != nil {
		return Scene{}, err
	}
	if _, err := w.in.Write(payload); err != nil {
		return Scene{}, err
	}
	if !w.out.Scan() {
		return Scene{}, errors.New("layout worker disconnected or response exceeded 1 MiB")
	}
	var resp workerResponse
	if err := json.Unmarshal(w.out.Bytes(), &resp); err != nil {
		return Scene{}, fmt.Errorf("invalid layout worker response: %w", err)
	}
	if len(resp.Windows) > 32 {
		return Scene{}, errors.New("layout worker returned too many windows")
	}
	localBounds := image.Rect(0, 0, dx, dy)
	scene := Scene{Windows: make([]Candidate, 0, len(resp.Windows))}
	if len(resp.Taskbar) == 4 {
		tb := image.Rect(resp.Taskbar[0], resp.Taskbar[1], resp.Taskbar[2], resp.Taskbar[3]).Intersect(localBounds)
		if !tb.Empty() {
			scene.Taskbar = tb.Add(area.Min)
		}
	}
	for _, rw := range resp.Windows {
		if len(rw.BBox) != 4 {
			return Scene{}, errors.New("invalid layout worker window bbox")
		}
		b := image.Rect(rw.BBox[0], rw.BBox[1], rw.BBox[2], rw.BBox[3]).Intersect(localBounds)
		if b.Empty() {
			continue
		}
		c := Candidate{
			Bounds:    b.Add(area.Min),
			App:       rw.App,
			Maximized: rw.Maximized,
			Fragment:  rw.Fragment,
			Source:    "model",
		}
		if rw.ZIndex != nil {
			z := *rw.ZIndex
			c.ZIndex = &z
		}
		if rw.Active != nil {
			act := *rw.Active
			c.Active = &act
		}
		if len(rw.Regions) > 0 {
			c.ExtraRegions = make(map[string]image.Rectangle, len(rw.Regions))
			for name, box := range rw.Regions {
				if len(box) != 4 {
					continue
				}
				er := image.Rect(box[0], box[1], box[2], box[3]).Intersect(b)
				if !er.Empty() {
					c.ExtraRegions[name] = er.Add(area.Min)
				}
			}
		}
		scene.Windows = append(scene.Windows, c)
	}
	return scene, nil
}

func (w *worker) packGray(g *image.Gray, r image.Rectangle) []byte {
	dx, dy := r.Dx(), r.Dy()
	buf := w.ensureBuf(dx * dy)
	for y := 0; y < dy; y++ {
		i := g.PixOffset(r.Min.X, r.Min.Y+y)
		copy(buf[y*dx:(y+1)*dx], g.Pix[i:i+dx])
	}
	return buf
}

func (w *worker) packRGB(img image.Image, r image.Rectangle) []byte {
	dx, dy := r.Dx(), r.Dy()
	buf := w.ensureBuf(dx * dy * 3)
	switch src := img.(type) {
	case *image.RGBA:
		dst := 0
		for y := r.Min.Y; y < r.Max.Y; y++ {
			off := src.PixOffset(r.Min.X, y)
			row := src.Pix[off : off+dx*4]
			for i := 0; i < len(row); i += 4 {
				buf[dst] = row[i]
				buf[dst+1] = row[i+1]
				buf[dst+2] = row[i+2]
				dst += 3
			}
		}
	case *image.NRGBA:
		dst := 0
		for y := r.Min.Y; y < r.Max.Y; y++ {
			off := src.PixOffset(r.Min.X, y)
			row := src.Pix[off : off+dx*4]
			for i := 0; i < len(row); i += 4 {
				buf[dst] = row[i]
				buf[dst+1] = row[i+1]
				buf[dst+2] = row[i+2]
				dst += 3
			}
		}
	default:
		dst := 0
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				cr, cg, cb, _ := img.At(x, y).RGBA()
				buf[dst] = byte(cr >> 8)
				buf[dst+1] = byte(cg >> 8)
				buf[dst+2] = byte(cb >> 8)
				dst += 3
			}
		}
	}
	return buf
}
