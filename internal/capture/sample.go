package capture

import (
	"context"
	"errors"
	"image"
	"image/draw"
	"time"
)

// Version is the immutable content version, not a driver sequence number.
// A reconnect must change Generation even when pixels are identical.
type Stamp struct {
	Generation, Version uint64
}

// Sample owns its pixels. A repeated nonzero stamp may omit Gray on luma
// requests. The acquisition timestamp still advances for identical frames.
type Sample struct {
	Stamp
	At    time.Time
	Gray  *image.Gray
	Color image.Image
}

// Fresh uses the consumer's monotonic clock. A remote adapter must supply
// local receipt times and account for upstream delay separately.
func Fresh(at time.Time) bool {
	age := time.Since(at)
	return age >= 0 && age < 750*time.Millisecond
}

const MaxSamplePixels = 4096 * 2304

// Sample holds the capture buffer only while detaching the requested pixels.
// Read the stamp and timestamp with the frame to avoid mixing two streams.
func (s *Feed) Sample(ctx context.Context, after Stamp, rgb bool) (Sample, error) {
	if err := ctx.Err(); err != nil {
		return Sample{}, err
	}
	s.mu.Lock()
	f := s.current
	if f == nil {
		s.mu.Unlock()
		return Sample{}, errors.New("video not ready")
	}
	v := Sample{Stamp: Stamp{Generation: f.Generation, Version: s.version}, At: s.stats.Last}
	if s.err != nil || !Fresh(v.At) {
		s.mu.Unlock()
		return Sample{}, errors.New("video unavailable or stale")
	}
	if !rgb && after == v.Stamp && after.Version != 0 {
		s.mu.Unlock()
		return v, nil
	}
	f.Retain()
	s.mu.Unlock()
	defer f.Release()
	if f.Width < 2 || f.Height < 2 || f.Width > MaxSamplePixels/f.Height {
		return Sample{}, errors.New("frame exceeds vision budget")
	}
	if f.Pixel != "YUYV" && f.Pixel != "MJPG" {
		return Sample{}, errors.New("unsupported sample pixel format")
	}
	if f.Pixel == "YUYV" && (f.Width%2 != 0 || f.Stride < 2*f.Width || len(f.Data) < 2*f.Width || f.Stride > (len(f.Data)-2*f.Width)/(f.Height-1)) {
		return Sample{}, errors.New("invalid YUYV frame layout")
	}
	if rgb || f.Pixel != "YUYV" {
		img, err := f.RGBA(nil)
		if err != nil {
			return Sample{}, err
		}
		if rgb {
			v.Color = img
			return v, nil
		}
		g := image.NewGray(img.Bounds())
		draw.Draw(g, g.Bounds(), img, img.Bounds().Min, draw.Src)
		v.Gray = g
		return v, nil
	}
	g := image.NewGray(image.Rect(0, 0, f.Width, f.Height))
	for y := 0; y < f.Height; y++ {
		src := f.Data[y*f.Stride:][:2*f.Width]
		dst := g.Pix[y*g.Stride:][:f.Width]
		// Unpack eight Y samples per iteration with one bounds check per slice.
		for len(dst) >= 8 && len(src) >= 16 {
			dst[0], dst[1], dst[2], dst[3] = src[0], src[2], src[4], src[6]
			dst[4], dst[5], dst[6], dst[7] = src[8], src[10], src[12], src[14]
			dst, src = dst[8:], src[16:]
		}
		for x := range dst {
			dst[x] = src[2*x]
		}
	}
	v.Gray = g
	return v, nil
}
