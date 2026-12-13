//go:build mygo

package main

import (
	"fmt"
	"image"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"
)

// Experimental byte transport: R=Y0 G=Cb B=Y1 A=Cr. Nearest fetch is
// essential: linear interpolation here would mix unrelated pixel pairs.
const packedShader = `package main

func Fragment(dst vec4, pos vec2) vec4 {
	size := image0Size() * vec2(2.0, 1.0)
	pixel := floor(pos * size / rectSize())
	pair := image0At(vec2(floor(pixel.x * 0.5), pixel.y) + vec2(0.5, 0.5))
	y := mix(pair.r, pair.b, mod(pixel.x, 2.0))
	y = (y * 255.0 - 16.0) / 219.0
	u := (pair.g * 255.0 - 128.0) / 224.0
	v := (pair.a * 255.0 - 128.0) / 224.0
	rgb := vec3(y + 1.5748*v, y - 0.187324*u - 0.468124*v, y + 1.8556*u)
	return vec4(clamp(rgb, vec3(0.0), vec3(1.0)), 1.0)
}`

func init() { launch = window }

func window(pipe *pipeline) error {
	done := make(chan error, 1)
	mygo.App.WhenReady(func() {
		var fx *shader.Shader
		if *mode == "packed" {
			fx = shader.MustCompile(packedShader)
		}
		bitmap := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))
		view := func(ctx *ui.Context) {
			pipe.consume(func(s *surface) {
				if *mode == "nv12" {
					bitmap.UpdateYUV(&ui.YUVImage{
						Format: ui.NV12, Width: width, Height: height, Matrix: ui.BT709,
						Planes: [3][]byte{s.y, s.uv}, Strides: [3]int{width, width},
					})
				} else {
					bitmap.Update(s.rgba)
				}
			})
			ui.Box(ctx).Fill().Draw(func(p *ui.Painter, r ui.Rect) {
				if pipe.active == nil {
					return
				}
				if fx == nil {
					p.Image(bitmap, r, ui.Contain)
					return
				}
				scale := min(r.W/width, r.H/height)
				r.X += (r.W - scale*width) / 2
				r.Y += (r.H - scale*height) / 2
				r.W, r.H = scale*width, scale*height
				fx.Draw(p, r, shader.Options{Images: [4]*ui.Bitmap{bitmap}})
			})
		}
		w := mygo.NewWindow(mygo.WindowOptions{
			Title: "KVM-Hub  ·  YUYV 1080p  ·  " + *mode, Width: 1920, Height: 1080, Content: ui.View(view),
		})
		go func() {
			done <- pipe.run(w.Invalidate)
			w.Update(func() { mygo.App.Quit() })
		}()
	})
	if err := mygo.App.Run(); err != nil {
		return err
	}
	select {
	case err := <-done:
		return err
	default:
		return fmt.Errorf("window closed before measurement completed")
	}
}
