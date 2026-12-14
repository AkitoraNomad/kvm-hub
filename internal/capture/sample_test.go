package capture

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func TestSampleLifecycle(t *testing.T) {
	src := &fakeSource{frames: make(chan *Frame)}
	feed := Feed{Open: func(Config) (Source, error) { return src, nil }}
	var stamp Stamp
	for range 2 {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		done, ready := make(chan struct{}), make(chan struct{}, 1)
		go func() {
			defer close(done)
			feed.Run(ctx, Config{}, true, func() { ready <- struct{}{} })
		}()
		// Ten pixels exercise the vector-sized block, tail and stride padding.
		fmt := Format{Width: 10, Height: 2, Stride: 24, Pixel: "YUYV"}
		data := make([]byte, 48)
		for i := range data {
			data[i] = byte(i)
		}
		freed := make(chan struct{})
		frame := NewFrame(fmt, data, func() { clear(data); close(freed) })
		src.frames <- frame
		<-ready
		s, err := feed.Sample(ctx, stamp, false)
		if err != nil || s.Generation == stamp.Generation || s.Gray == nil {
			t.Fatal(s, err)
		}
		stamp = s.Stamp
		st, err := feed.Status()
		if err != nil || st.Last != s.At || st.Stamp != stamp {
			t.Fatal(st, err)
		}
		returned := make(chan struct{})
		newer := NewFrame(fmt, bytes.Clone(data), func() { close(returned) })
		src.frames <- newer
		<-returned
		again, err := feed.Sample(ctx, stamp, false)
		if err != nil || again.Gray != nil || again.Stamp != stamp || again.At != newer.At {
			t.Fatal(again, err)
		}
		color, err := feed.Sample(ctx, stamp, true)
		if err != nil || color.Color == nil || color.Stamp != stamp {
			t.Fatal(color, err)
		}
		cancel()
		<-done
		select {
		case <-freed:
		default:
			t.Fatal("sample pinned the capture buffer")
		}
		if !bytes.Equal(s.Gray.Pix, []byte{0, 2, 4, 6, 8, 10, 12, 14, 16, 18, 24, 26, 28, 30, 32, 34, 36, 38, 40, 42}) {
			t.Fatal(s.Gray.Pix)
		}
		if _, err := feed.Sample(t.Context(), stamp, false); err == nil {
			t.Fatal("served a disconnected feed")
		}
	}
}

func TestSampleMalformedAndStale(t *testing.T) {
	var feed Feed
	defer feed.replace(nil, nil)
	for _, bad := range []Format{
		{Width: 2, Height: 2, Stride: 2, Pixel: "GREY"},
		{Width: 2, Height: 2, Stride: 3, Pixel: "YUYV"},
		{Width: 4, Height: 2, Stride: 8, Pixel: "YUYV"},
		{Width: 2, Height: 2, Stride: 4, Pixel: "YUYV"},
	} {
		f := NewFrame(bad, make([]byte, 8), nil)
		f.Generation = 1
		if bad.Stride == 4 {
			f.At = f.At.Add(-time.Second)
		}
		feed.stats.Observe(f)
		feed.replace(f, nil)
		if _, err := feed.Sample(t.Context(), Stamp{}, false); err == nil {
			t.Fatal("accepted invalid or stale frame", bad)
		}
	}
}
