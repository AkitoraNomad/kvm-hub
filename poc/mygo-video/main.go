package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"time"
)

var (
	mode     = flag.String("mode", "packed", "rgba, nv12, packed")
	device   = flag.String("device", "/dev/video4", "V4L2 capture node")
	replay   = flag.String("replay", "", "one 1920x1080 YUYV frame, replayed at 60 Hz")
	warmup   = flag.Duration("warmup", 3*time.Second, "excluded startup time")
	duration = flag.Duration("duration", 30*time.Second, "measurement interval")
	headless = flag.Bool("headless", false, "measure capture and frame preparation only")
	launch   func(*pipeline) error // installed by the mygo build tag
)

type distribution struct {
	P50, P95, P99, Max float64
}

func stats(samples []float64) *distribution {
	if len(samples) == 0 {
		return nil
	}
	slices.Sort(samples)
	q := func(p float64) float64 { return samples[int(math.Ceil(p*float64(len(samples))))-1] }
	return &distribution{q(.5), q(.95), q(.99), q(1)}
}

type result struct {
	Cadence                                          *cadence `json:",omitempty"`
	Mode, Source, Format, GoVersion                  string
	Headless                                         bool
	Seconds, CPUPercent, PeakRSSMiB, AllocMiB        float64
	Prepared, Invalid, SequenceGaps, Replaced, Views int
	PreparedFPS, ViewFPS                             float64
	PrepareMS, ViewAgeMS, ViewIntervalMS             *distribution
}

type frame struct {
	*surface
	dequeued time.Time
}
type pipeline struct {
	free             chan *frame
	mu               sync.Mutex
	pending, active  *frame
	ages, intervals  []float64
	last, start, end time.Time
	replaced         int
}

// The producer never overwrites the bitmap's backing bytes until the next
// Update. At most one queued, one displayed and one in preparation.
func (p *pipeline) publish(f *frame, notify func()) {
	if *headless {
		p.free <- f
		return
	}
	p.mu.Lock()
	old := p.pending
	p.pending = f
	if old != nil && !f.dequeued.Before(p.start) && f.dequeued.Before(p.end) {
		p.replaced++
	}
	p.mu.Unlock()
	if old != nil {
		p.free <- old
	} else {
		notify()
	}
}

func (p *pipeline) consume(update func(*surface)) {
	p.mu.Lock()
	f := p.pending
	p.pending = nil
	p.mu.Unlock()
	if f == nil {
		return
	}
	update(f.surface)
	now := time.Now()
	if p.active != nil {
		p.free <- p.active
	}
	p.active = f
	p.mu.Lock()
	if !now.Before(p.start) && now.Before(p.end) {
		p.ages = append(p.ages, ms(now.Sub(f.dequeued)))
		if !p.last.IsZero() {
			p.intervals = append(p.intervals, ms(now.Sub(p.last)))
		}
		p.last = now
	}
	p.mu.Unlock()
}

func ms(d time.Duration) float64 { return float64(d) / 1e6 }

func usage() (float64, float64, uint64) {
	var u syscall.Rusage
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		panic(err)
	}
	return float64(u.Utime.Nano()+u.Stime.Nano()) / 1e9, float64(u.Maxrss) / 1024, mem.TotalAlloc
}

func (p *pipeline) run(notify func()) error {
	r := result{Mode: *mode, Source: *device, Headless: *headless, GoVersion: runtime.Version()}
	var c *camera
	var raw []byte
	var err error
	stride := row
	if *replay != "" {
		raw, err = os.ReadFile(*replay)
		if err != nil {
			return err
		}
		if len(raw) != pixels*2 {
			return fmt.Errorf("expected %d YUYV bytes, got %d", pixels*2, len(raw))
		}
		r.Source = "single-frame replay"
		r.Format = "YUYV 1920x1080 paced at 60 Hz"
	} else {
		c, err = openCamera(*device)
		if err != nil {
			return err
		}
		defer c.close()
		r.Cadence = new(cadence)
		stride, r.Format = c.stride, c.format
	}
	count := int(duration.Seconds()*65) + 128
	times := make([]float64, 0, count)
	p.ages = make([]float64, 0, count)
	p.intervals = make([]float64, 0, count)
	origin := time.Now()
	p.start = origin.Add(*warmup)
	p.end = p.start.Add(*duration)
	var previous uint32
	var seen, measuring bool
	var cpu0 float64
	var alloc0 uint64
	var began time.Time
	for i := 0; ; i++ {
		var b buffer
		if c != nil {
			b, err = c.next()
			if err != nil {
				return err
			}
			if int(b.Index) >= len(c.maps) {
				return fmt.Errorf("invalid buffer index %d", b.Index)
			}
			raw = c.maps[b.Index]
		} else {
			time.Sleep(time.Until(origin.Add(time.Duration(i) * time.Second / 60)))
		}
		t := time.Now()
		if !t.Before(p.end) {
			break
		}
		if !measuring && !t.Before(p.start) {
			measuring = true
			cpu0, _, alloc0 = usage()
			began = time.Now()
		}
		ok := true
		if c != nil {
			if measuring {
				r.Cadence.add(b.Seq, b.Time.Nano(), t.Sub(origin).Nanoseconds())
			}
			if measuring && seen && b.Seq-previous > 1 && b.Seq-previous < 1<<31 {
				r.SequenceGaps += int(b.Seq - previous - 1)
			}
			previous, seen = b.Seq, true
			ok = valid(int(b.Used), len(raw), stride, b.Flags)
		}
		var f *frame
		if ok {
			f = <-p.free
			f.dequeued = t
			before := time.Now()
			f.prepare(*mode, raw, stride)
			if measuring {
				times = append(times, ms(time.Since(before)))
			}
		} else if measuring {
			r.Invalid++
		}
		if c != nil {
			if err := ioctl(c.fd, queueBuffer, &b); err != nil {
				return fmt.Errorf("QBUF: %w", err)
			}
		}
		if ok {
			p.publish(f, notify)
		}
	}
	if len(times) == 0 {
		return fmt.Errorf("no valid frames in measurement interval")
	}
	cpu1, rss, alloc1 := usage()
	r.Seconds = duration.Seconds()
	r.PeakRSSMiB = rss
	r.AllocMiB = float64(alloc1-alloc0) / (1 << 20)
	r.CPUPercent = (cpu1 - cpu0) * 100 / time.Since(began).Seconds()
	r.Prepared = len(times)
	r.PreparedFPS = float64(r.Prepared) / r.Seconds
	r.PrepareMS = stats(times)
	p.mu.Lock()
	r.Views, r.Replaced = len(p.ages), p.replaced
	r.ViewFPS = float64(r.Views) / r.Seconds
	r.ViewAgeMS = stats(p.ages)
	r.ViewIntervalMS = stats(p.intervals)
	p.mu.Unlock()
	if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
		return err
	}
	if !*headless && r.Views == 0 {
		return fmt.Errorf("no MyGo views consumed frames")
	}
	return nil
}

func main() {
	flag.Parse()
	if *duration < time.Second || *warmup < 0 || (*mode != "packed" && *mode != "nv12" && *mode != "rgba") {
		log.Fatal("invalid mode or time interval")
	}
	p := &pipeline{free: make(chan *frame, 3)}
	for i := 0; i < cap(p.free); i++ {
		p.free <- &frame{surface: newSurface(*mode)}
	}
	if *headless {
		if err := p.run(nil); err != nil {
			log.Fatal(err)
		}
		return
	}
	if launch == nil {
		log.Fatal("use -tags mygo or supply -headless")
	}
	if err := launch(p); err != nil {
		log.Fatal(err)
	}
}
