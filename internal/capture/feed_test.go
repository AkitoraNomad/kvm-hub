package capture

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

type fakeSource struct {
	frames chan *Frame
	closed bool
}

func (s *fakeSource) Next(ctx context.Context) (*Frame, error) {
	select {
	case f := <-s.frames:
		return f, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *fakeSource) InvalidFrames() uint64 { return 1 }
func (s *fakeSource) Close()                { s.closed = true }

func TestSlowConsumer(t *testing.T) {
	source := &fakeSource{frames: make(chan *Frame)}
	feed := Feed{Open: func(Config) (Source, error) { return source, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan struct{})
	var returned, updates atomic.Int32
	go func() {
		defer close(done)
		feed.Run(ctx, Config{}, true, func() { updates.Add(1) })
	}()
	send := func(value byte) {
		f := NewFrame(Format{}, []byte{value}, func() { returned.Add(1) })
		select {
		case source.frames <- f:
		case <-ctx.Done():
			t.Fatal("reader blocked")
		}
	}
	send(1)
	send(1)
	first, v := feed.Latest(0)
	if first == nil {
		t.Fatal("missing first frame")
	}
	for i := range 100 {
		send(byte(i + 2))
	}
	send(101)
	last, _ := feed.Latest(v)
	cancel()
	<-done
	if last == nil || first.Data[0] != 1 || last.Data[0] != 101 || !source.closed {
		t.Fatal("frame lifetime")
	}
	s, _ := feed.Status()
	if s.Skipped != 2 || updates.Load() != 101 || returned.Load() != 101 {
		t.Fatal(s, updates.Load(), returned.Load())
	}
	first.Release()
	last.Release()
	if returned.Load() != 103 {
		t.Fatal("leak")
	}
}
