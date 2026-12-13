package capture

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshot(t *testing.T) {
	dir := t.TempDir()
	f := NewFrame(Format{Width: 2, Height: 2, Stride: 4, Pixel: "YUYV", Matrix: "601"},
		[]byte{16, 128, 235, 128, 16, 128, 235, 128}, nil)
	defer f.Release()
	for ext, want := range map[string]string{".png": "png", ".jpg": "jpeg", ".JPEG": "jpeg"} {
		path := filepath.Join(dir, "desktop"+ext)
		if err := f.Save(path); err != nil {
			t.Fatal(err)
		}
		if err := f.Save(path); !errors.Is(err, os.ErrExist) {
			t.Fatalf("second save: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		img, format, err := image.Decode(bytes.NewReader(data))
		if err != nil || format != want || img.Bounds() != image.Rect(0, 0, 2, 2) {
			t.Fatalf("%s: %s %v", ext, format, err)
		}
	}
	if err := f.Save(filepath.Join(dir, "desktop.bmp")); err == nil {
		t.Fatal("unsupported extension")
	}
}

func TestMJPEG(t *testing.T) {
	f := NewFrame(Format{Width: 2, Height: 2, Pixel: "MJPG"}, nil, nil)
	defer f.Release()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	f.Data = b.Bytes()
	dst := image.NewRGBA(image.Rect(0, 0, 2, 2))
	if got, err := f.RGBA(dst); err != nil || got != dst || dst.Pix[3] != 255 {
		t.Fatal("decode", err)
	}
	for _, data := range [][]byte{nil, b.Bytes()[:10], b.Bytes()[:b.Len()/2]} {
		f.Data = data
		if _, err := f.RGBA(nil); err == nil {
			t.Fatal("accepted truncated MJPEG")
		}
	}
	f.Data = b.Bytes()
	f.Width = 4
	if _, err := f.RGBA(nil); err == nil {
		t.Fatal("accepted wrong dimensions")
	}
}
