package gui

import (
	"image"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"kvm-hub/internal/capture"
	"kvm-hub/internal/kvm"
)

// Nearest lookup is performed on YUYV pairs, never interpolate across
// packed channels. M encodes Rv, Gu, Gv and Bu. Levels normalizes Y and C.
const packedShader = `package main
var M vec4
var Levels vec3
func Fragment(dst vec4, pos vec2) vec4 {
 size := image0Size()*vec2(2.0,1.0)
 pixel := floor(pos*size/rectSize())
 pair := image0At(vec2(floor(pixel.x*0.5),pixel.y)+vec2(0.5,0.5))
 y := (mix(pair.r,pair.b,mod(pixel.x,2.0))*255.0-Levels.x)/Levels.y
 u := (pair.g*255.0-128.0)/Levels.z
 v := (pair.a*255.0-128.0)/Levels.z
 rgb := vec3(y+M.x*v,y+M.y*u+M.z*v,y+M.w*u)
 return vec4(clamp(rgb,vec3(0.0),vec3(1.0)),1.0)
}`

type preview struct {
	grid                bool
	bitmap              *ui.Bitmap
	fx                  *shader.Shader
	options             shader.Options
	held                *capture.Frame
	rgb                 [2]*image.RGBA
	planes              [2][]byte
	index               int
	mode                string
	format              capture.Format
	viewport            kvm.Viewport
	version, generation uint64
	frames              int
	latency             time.Duration
}

func (p *preview) clear() {
	if p.held != nil {
		// Detach the borrowed mmap before releasing it, even on disconnect.
		p.bitmap.Update(image.NewRGBA(image.Rect(0, 0, 1, 1)))
		p.held.Release()
	}
	*p = preview{}
}

// update takes ownership of f. MyGo may use the pixels until the next
// bitmap update. The driver cannot requeue that mapping before then.
func (p *preview) update(f *capture.Frame, mode string) error {
	if f.Pixel == "MJPG" {
		mode = "rgba"
	}
	if p.bitmap == nil {
		p.bitmap = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))
	}
	idx := 1 - p.index
	w, h := f.Width, f.Height
	var lease *capture.Frame
	switch mode {
	case "packed":
		if p.fx == nil || f.Format != p.format || p.mode != mode {
			if p.fx == nil {
				p.fx = shader.MustCompile(packedShader)
			}
			levels := [3]float32{16, 219, 224}
			if f.Full {
				levels = [3]float32{0, 255, 255}
			}
			p.options = shader.Options{Images: [4]*ui.Bitmap{p.bitmap}, Uniforms: map[string]any{"Levels": levels, "M": f.Coefficients()}}
		}
		if f.Stride == w*2 {
			p.bitmap.Update(&image.RGBA{Pix: f.Data[:w*h*2], Stride: f.Stride, Rect: image.Rect(0, 0, w/2, h)})
			lease = f
		} else {
			// Remove padding without sending packed samples through color conversion.
			r := image.Rect(0, 0, w/2, h)
			if p.rgb[idx] == nil || p.rgb[idx].Rect != r {
				p.rgb[idx] = image.NewRGBA(r)
			}
			for y := 0; y < h; y++ {
				copy(p.rgb[idx].Pix[y*w*2:], f.Data[y*f.Stride:y*f.Stride+w*2])
			}
			p.bitmap.Update(p.rgb[idx])
		}
	case "nv12":
		n := w * h
		if len(p.planes[idx]) != n*3/2 {
			p.planes[idx] = make([]byte, n*3/2)
		}
		y, uv := p.planes[idx][:n], p.planes[idx][n:]
		f.NV12(y, uv)
		matrix := ui.BT601
		if f.Matrix == "709" {
			matrix = ui.BT709
		}
		p.bitmap.UpdateYUV(&ui.YUVImage{Format: ui.NV12, Width: w, Height: h, Planes: [3][]byte{y, uv}, Strides: [3]int{w, w}, Matrix: matrix, FullRange: f.Full})
	default:
		img, e := f.RGBA(p.rgb[idx])
		if e != nil {
			f.Release()
			return e
		}
		p.rgb[idx] = img
		p.bitmap.Update(img)
	}
	p.mode, p.format, p.index, p.generation = mode, f.Format, idx, f.Generation
	p.frames++
	p.latency = time.Since(f.At)
	if lease == nil {
		f.Release()
	}
	if p.held != nil {
		p.held.Release()
	}
	p.held = lease
	return nil
}

func (p *preview) draw(pt *ui.Painter, r ui.Rect) {
	if p.bitmap == nil || p.format.Width == 0 {
		return
	}
	v := &p.viewport
	v.W, v.H, v.Scale, v.Frame = r.W, r.H, pt.Scale(), image.Pt(p.format.Width, p.format.Height)
	x, y, w, h := v.Rect()
	rect := ui.Rect{X: r.X + x, Y: r.Y + y, W: w, H: h}
	if p.mode == "packed" {
		p.fx.Draw(pt, rect, p.options)
	} else {
		pt.Image(p.bitmap, rect, ui.Contain)
	}
	if p.grid {
		area := v.Active
		if area.Empty() {
			area = image.Rectangle{Max: v.Frame}
		}
		for _, fraction := range [][2]float32{{.05, .05}, {.95, .05}, {.5, .5}, {.05, .95}, {.95, .95}} {
			cx := rect.X + (float32(area.Min.X)+fraction[0]*float32(area.Dx()))*rect.W/float32(v.Frame.X)
			cy := rect.Y + (float32(area.Min.Y)+fraction[1]*float32(area.Dy()))*rect.H/float32(v.Frame.Y)
			pt.Line(cx-14, cy, cx+14, cy, 4, ui.RGB(0, 0, 0))
			pt.Line(cx, cy-14, cx, cy+14, 4, ui.RGB(0, 0, 0))
			pt.Line(cx-14, cy, cx+14, cy, 2, mint)
			pt.Line(cx, cy-14, cx, cy+14, 2, mint)
		}
	}
}
