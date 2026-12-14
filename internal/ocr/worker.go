package ocr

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

	"kvm-hub/internal/vision"
)

type Config struct{ language, worker string }

func Flags(fs *flag.FlagSet) *Config {
	c := new(Config)
	fs.StringVar(&c.language, "ocr", "auto", "Tesseract language, e.g. chi_sim+eng")
	fs.StringVar(&c.worker, "ocr-worker", "", "trusted local OCR executable (replaces Tesseract)")
	return c
}

func (c *Config) Open() (vision.PerceptionProvider, func()) {
	if c.worker == "" {
		return Detect(c.language), func() {}
	}
	w := &worker{path: c.worker}
	return w, w.close
}

// A worker is lazy and lives across observations. Calls are serialized, so a
// timeout must discard the entire pipe before a new request can be sent.
type worker struct {
	path      string
	args, env []string
	mu        sync.Mutex
	closed    bool
	cmd       *exec.Cmd
	in        io.WriteCloser
	out       *bufio.Scanner
}

func (w *worker) Name() string { return "worker/" + filepath.Base(w.path) }
func (w *worker) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	w.stop()
}
func (w *worker) stop() {
	if w.cmd == nil {
		return
	}
	w.in.Close()
	_ = w.cmd.Process.Kill()
	_ = w.cmd.Wait()
	w.cmd, w.in, w.out = nil, nil, nil
}
func (w *worker) start() error {
	cmd := exec.Command(w.path, w.args...)
	if len(w.env) != 0 {
		cmd.Env = append(os.Environ(), w.env...)
	}
	cmd.Stderr = os.Stderr
	in, e := cmd.StdinPipe()
	if e != nil {
		return e
	}
	out, e := cmd.StdoutPipe()
	if e != nil {
		in.Close()
		return e
	}
	if e := cmd.Start(); e != nil {
		return e
	}
	w.cmd, w.in, w.out = cmd, in, bufio.NewScanner(out)
	w.out.Buffer(nil, 1<<20)
	return nil
}

func (w *worker) Recognize(ctx context.Context, g *image.Gray, r image.Rectangle) ([]vision.Element, error) {
	return w.recognize(ctx, g, r, "sparse")
}
func (w *worker) RecognizeBlock(ctx context.Context, g *image.Gray, r image.Rectangle) ([]vision.Element, error) {
	return w.recognize(ctx, g, r, "block")
}

func (w *worker) recognize(parent context.Context, g *image.Gray, r image.Rectangle, mode string) ([]vision.Element, error) {
	if r.Empty() || !r.In(g.Bounds()) {
		return nil, errors.New("invalid worker region")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil, errors.New("OCR worker closed")
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}
	if w.cmd == nil {
		if err := w.start(); err != nil {
			return nil, fmt.Errorf("start OCR worker: %w", err)
		}
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	process := w.cmd.Process
	abort := context.AfterFunc(ctx, func() { _ = process.Kill() })
	lines, err := w.exchange(g, r, mode)
	if !abort() || ctx.Err() != nil {
		w.stop()
		return nil, ctx.Err()
	}
	if err != nil {
		w.stop()
		return nil, err
	}
	return lines, nil
}

func (w *worker) exchange(g *image.Gray, r image.Rectangle, mode string) ([]vision.Element, error) {
	// Copy only pixels inside the requested region, never stride padding.
	payload := make([]byte, r.Dx()*r.Dy())
	for y := 0; y < r.Dy(); y++ {
		i := g.PixOffset(r.Min.X, r.Min.Y+y)
		copy(payload[y*r.Dx():], g.Pix[i:i+r.Dx()])
	}
	_, err := fmt.Fprintf(w.in, "{\"version\":1,\"width\":%d,\"height\":%d,\"mode\":%q}\n", r.Dx(), r.Dy(), mode)
	if err != nil {
		return nil, err
	}
	if _, err = w.in.Write(payload); err != nil {
		return nil, err
	}
	if !w.out.Scan() {
		return nil, errors.New("OCR worker disconnected or response exceeded 1 MiB")
	}
	var items []vision.Element
	if json.Unmarshal(w.out.Bytes(), &items) != nil || items == nil || len(items) > 257 {
		return nil, errors.New("invalid OCR worker response")
	}
	for i, item := range items {
		b := item.Bounds.Rect()
		if b.Empty() || !b.In(image.Rect(0, 0, r.Dx(), r.Dy())) || item.Confidence < 0 || item.Confidence > 1 || item.Text == "" {
			return nil, errors.New("invalid OCR worker element")
		}
		b = b.Add(r.Min)
		items[i] = vision.Element{Kind: "text", Text: item.Text, Confidence: item.Confidence, Bounds: vision.Box{b.Min.X, b.Min.Y, b.Max.X, b.Max.Y}}
	}
	return items, nil
}
