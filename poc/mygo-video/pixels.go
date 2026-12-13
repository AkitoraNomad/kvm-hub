package main

import "image"

const (
	width  = 1920
	height = 1080
	pixels = width * height
	row    = width * 2
)

type surface struct {
	rgba  *image.RGBA
	y, uv []byte
}

func newSurface(mode string) *surface {
	switch mode {
	case "nv12":
		return &surface{y: make([]byte, pixels), uv: make([]byte, pixels/2)}
	case "packed":
		return &surface{rgba: image.NewRGBA(image.Rect(0, 0, width/2, height))}
	default:
		return &surface{rgba: image.NewRGBA(image.Rect(0, 0, width, height))}
	}
}

// Source is borrowed only until the V4L2 buffer is requeued.
func (s *surface) prepare(mode string, src []byte, stride int) {
	switch mode {
	case "packed":
		if stride == row {
			copy(s.rgba.Pix, src)
		} else {
			for i := 0; i < height; i++ {
				copy(s.rgba.Pix[i*row:], src[i*stride:i*stride+row])
			}
		}
	case "nv12":
		for i := 0; i < height; i += 2 {
			a := src[i*stride : i*stride+row]
			b := src[(i+1)*stride : (i+1)*stride+row]
			nvRows(s.y[i*width:(i+1)*width], s.y[(i+1)*width:(i+2)*width], s.uv[i/2*width:], a, b)
		}
	case "rgba":
		for i := 0; i < height; i++ {
			rgbRow(s.rgba.Pix[i*width*4:], src[i*stride:i*stride+row])
		}
	}
}

func nvRows(y0, y1, uv, a, b []byte) {
	for x := range y0 {
		y0[x], y1[x] = a[2*x], b[2*x]
		uv[x] = byte((int(a[2*x+1]) + int(b[2*x+1]) + 1) >> 1)
	}
}

// Fixed-point BT.709 limited range, with rounding before clipping.
func clip(v int) byte { return byte(min(255, max(0, v>>8))) }

func rgbRow(dst, src []byte) {
	for len(src) >= 4 {
		u, v := int(src[1])-128, int(src[3])-128
		r, g, b := 459*v, -55*u-136*v, 541*u
		y0, y1 := 298*(int(src[0])-16)+128, 298*(int(src[2])-16)+128
		_ = dst[7]
		dst[0], dst[1], dst[2], dst[3] = clip(y0+r), clip(y0+g), clip(y0+b), 255
		dst[4], dst[5], dst[6], dst[7] = clip(y1+r), clip(y1+g), clip(y1+b), 255
		dst, src = dst[8:], src[4:]
	}
}
