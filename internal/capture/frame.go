// Package capture exposes immutable frames independent of the preview backend.
package capture

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"sync/atomic"
	"time"
)

type Config struct {
	Device             string
	Width, Height, FPS int
	Format             string
	Matrix             string // auto, 601, 709
	Range              string // auto, full, limited
}

type Format struct {
	Width, Height, Stride int
	FPS                   float64
	Pixel, Matrix         string
	Full                  bool
}

func (f Format) String() string {
	return fmt.Sprintf("%dx%d %s %.2f fps BT.%s full=%t", f.Width, f.Height, f.Pixel, f.FPS, f.Matrix, f.Full)
}

// Each consumer owns a reference until Release. Do not write to Data.
type Frame struct {
	Format
	Data       []byte
	Sequence   uint32
	Generation uint64
	DriverNS   int64
	At         time.Time
	refs       atomic.Int32
	done       func()
}

func NewFrame(f Format, data []byte, done func()) *Frame {
	v := &Frame{Format: f, Data: data, At: time.Now(), done: done}
	v.refs.Store(1)
	return v
}

func (f *Frame) Retain() *Frame {
	if f.refs.Add(1) <= 1 {
		panic("retain after release")
	}
	return f
}

func (f *Frame) Release() {
	switch n := f.refs.Add(-1); {
	case n < 0:
		panic("double release")
	case n == 0 && f.done != nil:
		f.done()
	}
}

func (f *Frame) Clone() *Frame {
	v := NewFrame(f.Format, bytes.Clone(f.Data), nil)
	v.Sequence, v.At, v.Generation, v.DriverNS = f.Sequence, f.At, f.Generation, f.DriverNS
	return v
}

// Changes samples luma only. It returns a rectangle in frame coordinates
// and the fraction of changed samples. Incomparable frames require a full refresh.
func (f *Frame) Changes(prev *Frame, step, threshold int) (image.Rectangle, float64) {
	if step < 1 {
		step = 1
	}
	if prev == nil || f.Format != prev.Format || f.Pixel != "YUYV" || f.Generation != prev.Generation {
		return image.Rect(0, 0, f.Width, f.Height), 1
	}
	var r image.Rectangle
	var changed, samples int
	for y := 0; y < f.Height; y += step {
		for x := 0; x < f.Width; x += step {
			i := y*f.Stride + x*2
			samples++
			d := int(f.Data[i]) - int(prev.Data[i])
			if d > threshold || d < -threshold {
				changed++
				r = r.Union(image.Rect(x, y, min(x+step, f.Width), min(y+step, f.Height)))
			}
		}
	}
	return r, float64(changed) / float64(max(1, samples))
}

// Coefficients for Y + Rv*V, Y + Gu*U + Gv*V, Y + Bu*U.
func (f Format) Coefficients() [4]float32 {
	if f.Matrix == "709" {
		return [4]float32{1.5748, -0.187324, -0.468124, 1.8556}
	}
	return [4]float32{1.402, -0.344136, -0.714136, 1.772}
}

func (f *Frame) RGBA(dst *image.RGBA) (*image.RGBA, error) {
	r := image.Rect(0, 0, f.Width, f.Height)
	if dst == nil || dst.Rect != r {
		dst = image.NewRGBA(r)
	}
	if f.Pixel == "MJPG" {
		c, err := jpeg.DecodeConfig(bytes.NewReader(f.Data))
		if err != nil || c.Width != f.Width || c.Height != f.Height {
			return nil, fmt.Errorf("invalid MJPEG frame")
		}
		img, err := jpeg.Decode(bytes.NewReader(f.Data))
		if err != nil {
			return nil, err
		}
		draw.Draw(dst, r, img, image.Point{}, draw.Src)
		return dst, nil
	}
	m := f.Coefficients()
	offset, ys, cs := 16, 298, float32(256*255.0/224)
	if f.Full {
		offset, ys, cs = 0, 256, 256
	}
	clip := func(x int) byte { return byte(min(255, max(0, (x+128)>>8))) }
	for y := 0; y < f.Height; y++ {
		src := f.Data[y*f.Stride : y*f.Stride+f.Width*2]
		out := dst.Pix[y*dst.Stride:]
		for i := 0; i < len(src); i += 4 {
			u, v := float32(int(src[i+1])-128)*cs, float32(int(src[i+3])-128)*cs
			r, g, b := int(m[0]*v), int(m[1]*u+m[2]*v), int(m[3]*u)
			for j := 0; j < 4; j += 2 {
				l := ys * (int(src[i+j]) - offset)
				k := (i + j) * 2
				out[k], out[k+1], out[k+2], out[k+3] = clip(l+r), clip(l+g), clip(l+b), 255
			}
		}
	}
	return dst, nil
}

func (f *Frame) NV12(y, uv []byte) {
	w := f.Width
	for i := 0; i < f.Height; i += 2 {
		a, b := f.Data[i*f.Stride:], f.Data[(i+1)*f.Stride:]
		for x := 0; x < w; x++ {
			y[i*w+x], y[(i+1)*w+x] = a[2*x], b[2*x]
			uv[i/2*w+x] = byte((int(a[2*x+1]) + int(b[2*x+1]) + 1) >> 1)
		}
	}
}
