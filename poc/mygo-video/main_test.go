package main

import (
	"bytes"
	"testing"
	"time"
	"unsafe"
)

func TestBufferABI(t *testing.T) {
	var b buffer
	if unsafe.Sizeof(b) != 88 || unsafe.Offsetof(b.Time) != 24 || unsafe.Offsetof(b.Seq) != 56 ||
		unsafe.Offsetof(b.Memory) != 60 || unsafe.Offsetof(b.Offset) != 64 || unsafe.Offsetof(b.Length) != 72 {
		t.Fatal("incompatible V4L2 buffer layout")
	}
}

func TestFrameBounds(t *testing.T) {
	const stride = row + 64
	last := (height-1)*stride + row
	if !valid(last, height*stride, stride, 0) || valid(last-1, height*stride, stride, 0) ||
		valid(last, last-1, stride, 0) || valid(last, last, stride, 0x40) {
		t.Fatal("row padding, short frame or V4L2 error flag")
	}
}

func TestRGB(t *testing.T) {
	// Black, white and red in BT.709 studio range.
	src := []byte{16, 128, 235, 128, 63, 102, 63, 240}
	dst := make([]byte, 16)
	rgbRow(dst, src)
	want := []byte{0, 0, 0, 255, 255, 255, 255, 255, 255, 1, 0, 255, 255, 1, 0, 255}
	if !bytes.Equal(dst, want) {
		t.Fatalf("got %v", dst)
	}
}

func TestPlanesAndPadding(t *testing.T) {
	stride := row + 32
	src := make([]byte, (height-1)*stride+row)
	copy(src, []byte{1, 200, 2, 3})
	copy(src[stride:], []byte{4, 201, 5, 7})
	src[len(src)-1] = 250
	n := newSurface("nv12")
	n.prepare("nv12", src, stride)
	if n.y[0] != 1 || n.y[1] != 2 || n.y[width] != 4 || n.y[width+1] != 5 || n.uv[0] != 201 || n.uv[1] != 5 || n.uv[len(n.uv)-1] != 125 {
		t.Fatal("incorrect NV12 luma extraction or chroma averaging")
	}
	p := newSurface("packed")
	p.prepare("packed", src, stride)
	if p.rgba.Pix[row] != 4 || p.rgba.Pix[len(p.rgba.Pix)-1] != 250 {
		t.Fatal("packed stride")
	}
}

func TestReplacePending(t *testing.T) {
	now := time.Now()
	p := pipeline{free: make(chan *frame, 3), start: now, end: now.Add(time.Second)}
	n := 0
	notify := func() { n++ }
	for i := 0; i < 2; i++ {
		p.publish(&frame{surface: &surface{}, dequeued: now}, notify)
	}
	want := p.pending
	p.consume(func(s *surface) {
		if s != want.surface {
			t.Fatal("stale frame")
		}
	})
	if n != 1 || p.replaced != 1 || len(p.free) != 1 || p.active != want {
		t.Fatal("latest frame or ownership")
	}
	p.publish(&frame{surface: &surface{}, dequeued: now}, notify)
	p.consume(func(s *surface) {
		if len(p.free) != 1 {
			t.Fatal("recycled before update")
		}
	})
	if len(p.free) != 2 || n != 2 {
		t.Fatal("missed wakeup or frame leak")
	}
}

func TestSteadyState(t *testing.T) {
	src := make([]byte, pixels*2)
	for _, mode := range []string{"rgba", "nv12", "packed"} {
		s := newSurface(mode)
		if n := testing.AllocsPerRun(5, func() { s.prepare(mode, src, row) }); n != 0 {
			t.Errorf("%s: %v allocs", mode, n)
		}
	}
}

func TestCadence(t *testing.T) {
	var c cadence
	c.add(^uint32(0), 1e9, 2e9)
	c.add(0, 1020000000, 2040000000)
	if c.RepeatedSeq != 0 || c.BackwardSeq != 0 || c.DriverFPS != 50 || c.DequeueFPS != 25 {
		t.Fatal(c)
	}
	c.add(0, 1020000000, 2050000000)
	if c.DriverFPS != 0 || c.BadTimestamps != 1 || c.RepeatedSeq != 1 {
		t.Fatal(c)
	}
}
