package kvm

import (
	"fmt"
	"image"
	"math"
)

// Viewport is the visible window box in DIPs. Active is the target within
// the captured frame (excludes any borders from the HDMI source).
type Viewport struct {
	W, H, Scale float32
	Frame       image.Point
	Active      image.Rectangle
	Mode        string
}

func (v Viewport) Rect() (x, y, w, h float32) {
	fw, fh := float32(v.Frame.X), float32(v.Frame.Y)
	s := min(v.W/fw, v.H/fh)
	switch v.Mode {
	case "fill":
		s = max(v.W/fw, v.H/fh)
	case "1:1":
		s = 1 / max(v.Scale, 0.01)
	}
	w, h = fw*s, fh*s
	return (v.W - w) / 2, (v.H - h) / 2, w, h
}

func (v Viewport) Abs(x, y float32) (int, int, bool) {
	if x < 0 || y < 0 || x >= v.W || y >= v.H || v.Frame.X < 2 || v.Frame.Y < 2 {
		return 0, 0, false
	}
	l, t, w, h := v.Rect()
	a := v.Active
	if a.Empty() {
		a = image.Rectangle{Max: v.Frame}
	}
	if a.Dx() < 2 || a.Dy() < 2 || !a.In(image.Rectangle{Max: v.Frame}) {
		return 0, 0, false
	}
	px := (x-l)*float32(v.Frame.X)/w - float32(a.Min.X)
	py := (y-t)*float32(v.Frame.Y)/h - float32(a.Min.Y)
	if px < 0 || py < 0 || px >= float32(a.Dx()) || py >= float32(a.Dy()) {
		return 0, 0, false
	}
	return axis(px, a.Dx()), axis(py, a.Dy()), true
}

func axis(p float32, n int) int { return min(32767, int(math.Round(float64(p)*32767/float64(n-1)))) }
func Move(x, y int) string      { return fmt.Sprintf("ABS %d %d", x, y) }
