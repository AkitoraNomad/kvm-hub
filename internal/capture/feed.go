package capture

import (
	"bytes"
	"context"
	"sync"
	"time"
)

// Source is the capture worker's sole device dependency. Next transfers
// one frame reference. Close must not invalidate outstanding references.
type Source interface {
	Next(context.Context) (*Frame, error)
	InvalidFrames() uint64
	Close()
}

type Opener func(Config) (Source, error)

type Stats struct {
	Format
	Stamp
	Source                                              string
	Frames, Skipped, Invalid, Gaps, Repeated, Backwards uint64
	First, Last                                         time.Time
	FirstDriverNS, LastDriverNS                         int64
	LastSequence                                        uint32
}

func (s *Stats) Observe(f *Frame) {
	if s.Frames == 0 {
		s.First, s.FirstDriverNS = f.At, f.DriverNS
	} else {
		d := f.Sequence - s.LastSequence
		switch {
		case d == 0:
			s.Repeated++
		case d >= 1<<31:
			s.Backwards++
		case d > 1:
			s.Gaps += uint64(d - 1)
		}
	}
	s.Format, s.Last, s.LastDriverNS, s.LastSequence = f.Format, f.At, f.DriverNS, f.Sequence
	s.Frames++
}

func (s Stats) Rates() (float64, float64) {
	var fps, driver float64
	if s.Last.After(s.First) {
		fps = float64(s.Frames-1) / s.Last.Sub(s.First).Seconds()
	}
	if s.LastDriverNS > s.FirstDriverNS {
		driver = float64(s.Frames-1) * 1e9 / float64(s.LastDriverNS-s.FirstDriverNS)
	}
	return fps, driver
}

// Feed keeps only the most recent changed frame. A slow client should Clone
// then Release before performing work. notify must not block.
type Feed struct {
	Open                Opener // optional, defaults to V4L2
	mu                  sync.Mutex
	current             *Frame
	version, generation uint64
	stats               Stats
	err                 error
}

func (s *Feed) Status() (Stats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stats
	st.Source = "v4l2"
	if s.current != nil {
		st.Generation, st.Version = s.current.Generation, s.version
	}
	return st, s.err
}
func (s *Feed) Latest(after uint64) (*Frame, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil || s.version == after {
		return nil, s.version
	}
	return s.current.Retain(), s.version
}

func (s *Feed) replace(f *Frame, e error) {
	s.mu.Lock()
	old := s.swapLocked(f, e)
	s.mu.Unlock()
	if old != nil {
		old.Release()
	}
}

func (s *Feed) swapLocked(f *Frame, e error) *Frame {
	old := s.current
	s.current, s.err = f, e
	s.version++
	return old
}

func (s *Feed) Run(ctx context.Context, cfg Config, dedup bool, notify func()) {
	defer s.replace(nil, nil)
	open := s.Open
	if open == nil {
		open = func(c Config) (Source, error) { return Open(c) }
	}
	for ctx.Err() == nil {
		cam, e := open(cfg)
		if e == nil {
			s.mu.Lock()
			s.stats = Stats{}
			s.mu.Unlock()
			s.generation++
			e = s.read(ctx, cam, s.generation, dedup, notify)
			cam.Close()
		}
		s.replace(nil, e)
		if ctx.Err() != nil {
			return
		}
		notify()
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (s *Feed) read(ctx context.Context, c Source, gen uint64, dedup bool, notify func()) error {
	for {
		f, e := c.Next(ctx)
		if e != nil {
			return e
		}
		f.Generation = gen
		// The reader alone replaces current. Exact comparison preserves small cursor changes.
		same := dedup && s.current != nil && s.current.Format == f.Format && bytes.Equal(s.current.Data, f.Data)
		s.mu.Lock()
		s.stats.Observe(f)
		s.stats.Invalid = c.InvalidFrames()
		if same {
			s.stats.Skipped++
			s.mu.Unlock()
			f.Release()
			continue
		}
		// Publish pixels and capture time together. Return the old buffer
		// outside the lock so driver work never stalls preview readers.
		old := s.swapLocked(f, nil)
		s.mu.Unlock()
		if old != nil {
			old.Release()
		}
		notify()
	}
}
