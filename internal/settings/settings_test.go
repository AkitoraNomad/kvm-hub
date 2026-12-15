package settings

import (
	"image"
	"testing"

	"kvm-hub/internal/capture"
)

func TestDefaultVideo(t *testing.T) {
	camera := capture.Device{Path: "/dev/video4", Name: "Integrated Camera", Formats: []string{"YUYV"}}
	card := capture.Device{Path: "/dev/video0", ByID: "/dev/v4l/by-id/card", Name: "USB3.0 UHD: USB3.0 UHD", Formats: []string{"YUYV"}}
	if path := defaultVideo([]capture.Device{camera, card}); path != card.ByID {
		t.Fatal(path)
	}
	other := card
	other.Path, other.ByID = "/dev/video6", ""
	if path := defaultVideo([]capture.Device{other}); path != other.Path {
		t.Fatal(path)
	}
	for _, list := range [][]capture.Device{nil, {camera}, {other, card}} {
		if path := defaultVideo(list); path != "" {
			t.Fatal("unexpected default", path)
		}
	}
}

func TestSettings(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := Defaults(nil, "off")
	if cfg.Video.FPS != 30 || cfg.PreviewFPS != 0 {
		t.Fatal("expected clarity-first capture without a separate preview limit", cfg)
	}
	cfg.Video.FPS = 60 // an explicit smooth-preview preference must survive a reload
	cfg.Area = "10,20,800,600"
	if r, err := cfg.Active(); err != nil || r != image.Rect(10, 20, 810, 620) {
		t.Fatal(r, err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if actual, err := Load(Base()); err != nil || actual != cfg {
		t.Fatal(actual, err)
	}
	cfg.Area = "0,0,1921,1080"
	if cfg.Validate() == nil {
		t.Fatal("invalid crop")
	}
}
