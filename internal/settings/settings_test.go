package settings

import (
	"image"
	"testing"
)

func TestSettings(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := Defaults()
	cfg.Area = "10,20,800,600"
	if r, err := cfg.Active(); err != nil || r != image.Rect(10, 20, 810, 620) {
		t.Fatal(r, err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if actual, err := Load(); err != nil || actual != cfg {
		t.Fatal(actual, err)
	}
	cfg.Area = "0,0,1921,1080"
	if cfg.Validate() == nil {
		t.Fatal("invalid crop")
	}
}
