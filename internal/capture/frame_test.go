package capture

import (
	"bytes"
	"image"
	"testing"
	"time"
)

func TestFrame(t *testing.T) {
	fmt := Format{Width: 2, Height: 2, Stride: 8, Pixel: "YUYV", Matrix: "709"}
	for _, b := range []buffer{{Used: 11}, {Used: 12, Flags: 64}, {Used: 13}} {
		if valid(fmt, b, 12) {
			t.Fatal("accepted bad frame")
		}
	}
	if !valid(fmt, buffer{Used: 12}, 12) {
		t.Fatal("row padding")
	}
	data := []byte{16, 128, 235, 128, 0, 0, 0, 0, 63, 102, 63, 240}
	f := NewFrame(fmt, data, nil)
	img, _ := f.RGBA(nil)
	if img.Pix[0] != 0 || img.Pix[4] != 255 || img.Pix[8] != 255 {
		t.Fatal(img.Pix)
	}
	y, uv := make([]byte, 4), make([]byte, 2)
	f.NV12(y, uv)
	if !bytes.Equal(y, []byte{16, 235, 63, 63}) || !bytes.Equal(uv, []byte{115, 184}) {
		t.Fatal(y, uv)
	}
	v := f.Clone()
	v.Data[8] = 0
	if box, ratio := f.Changes(v, 1, 0); box != image.Rect(0, 1, 1, 2) || ratio != .25 {
		t.Fatal("diff")
	}
	if box, ratio := f.Changes(v, 1, 63); !box.Empty() || ratio != 0 {
		t.Fatal("diff threshold")
	}
	v.Generation++
	if box, ratio := f.Changes(v, 1, 63); box != img.Rect || ratio != 1 {
		t.Fatal("switched streams")
	}
}

func TestFeed(t *testing.T) {
	n := 0
	var s Feed
	s.replace(NewFrame(Format{}, nil, func() { n++ }), nil)
	a, v := s.Latest(0)
	b, _ := s.Latest(0)
	if x, _ := s.Latest(v); x != nil {
		t.Fatal("old frame")
	}
	s.replace(nil, nil)
	a.Release()
	if n != 0 {
		t.Fatal("early unmap")
	}
	b.Release()
	if n != 1 {
		t.Fatal("leak")
	}
}

func TestStats(t *testing.T) {
	var s Stats
	now := time.Now()
	for i, n := range []uint32{0xffffffff, 0, 2, 2, 1} {
		s.Observe(&Frame{At: now.Add(time.Duration(i) * time.Second), Sequence: n})
	}
	fps, _ := s.Rates()
	if fps != 1 || s.Gaps != 1 || s.Backwards != 1 || s.Repeated != 1 {
		t.Fatal(s)
	}
}
