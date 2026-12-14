package gui

import (
	"context"
	"image"
	"testing"
	"time"

	"kvm-hub/internal/capture"
	"kvm-hub/internal/vision"
)

// A static 1080p source. Refresh the capture timestamp without changing pixels.
type benchSource struct {
	data  []byte
	tick  *time.Ticker
	first bool
}

func (s *benchSource) Next(ctx context.Context) (*capture.Frame, error) {
	if !s.first {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-s.tick.C:
		}
	}
	s.first = false
	return capture.NewFrame(capture.Format{Width: 1920, Height: 1080, Stride: 3840, Pixel: "YUYV"}, s.data, nil), nil
}
func (s *benchSource) Close()              { s.tick.Stop() }
func (*benchSource) InvalidFrames() uint64 { return 0 }

func BenchmarkLocal(b *testing.B) {
	for _, name := range []string{"Latest", "Packed", "Luma", "CachedROI"} {
		b.Run(name, func(b *testing.B) {
			ctx, cancel := context.WithCancel(b.Context())
			data := make([]byte, 1920*1080*2)
			feed := &capture.Feed{Open: func(capture.Config) (capture.Source, error) {
				return &benchSource{data, time.NewTicker(100 * time.Millisecond), true}, nil
			}}
			a := app{feed: feed}
			ready, done := make(chan struct{}, 1), make(chan struct{})
			go func() {
				defer close(done)
				feed.Run(ctx, capture.Config{}, true, func() {
					select {
					case ready <- struct{}{}:
					default:
					}
				})
			}()
			defer func() { cancel(); <-done; a.preview.clear() }()
			<-ready
			v := vision.New(a.feed, image.Rectangle{}, sampleOCR{})
			roi := []int{0, 0, 300, 120}
			if _, err := v.Read(ctx, roi, ""); err != nil {
				b.Fatal(err)
			}
			f, _ := a.feed.Latest(0)
			if err := a.preview.update(f, "packed"); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				switch name {
				case "Latest":
					f, _ := a.feed.Latest(0)
					f.Release()
				case "Packed":
					f, _ := a.feed.Latest(0)
					if err := a.preview.update(f, "packed"); err != nil {
						b.Fatal(err)
					}
				case "Luma":
					if _, err := v.Snapshot(); err != nil {
						b.Fatal(err)
					}
				case "CachedROI":
					if o, err := v.Read(ctx, roi, ""); err != nil || !o.Cached {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
