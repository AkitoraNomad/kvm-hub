package settings

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"slices"

	"kvm-hub/internal/capture"
)

type Settings struct {
	PreviewFPS                int
	Video                     capture.Config
	Port, Render, Fit, Area   string
	Continuous, MyGoOnly      bool
	WindowWidth, WindowHeight int
}

func defaultVideo(devices []capture.Device) string {
	var path string
	for _, d := range devices {
		if d.Name == "USB3.0 UHD: USB3.0 UHD" && slices.Contains(d.Formats, "YUYV") {
			if path != "" {
				return "" // Multiple cards require explicit selection.
			}
			path = d.PreferredPath()
		}
	}
	return path
}

// Base sets defaults without enumerating hardware. Relay and offline clients
// must parse their flags before deciding whether device discovery is needed.
func Base() Settings {
	return Settings{WindowWidth: 1280, WindowHeight: 824, Video: capture.Config{Width: 1920, Height: 1080, FPS: 30, Format: "YUYV", Matrix: "auto", Range: "auto"}, Render: "packed", Fit: "fit"}
}

func Defaults(devices []capture.Device, port string) Settings {
	s := Base()
	s.Video.Device = defaultVideo(devices)
	s.Port = port
	return s
}

func (s *Settings) Flags(fs *flag.FlagSet) {
	c := &s.Video
	fs.StringVar(&c.Device, "device", c.Device, "V4L2 node")
	fs.IntVar(&c.Width, "width", c.Width, "capture width")
	fs.IntVar(&c.Height, "height", c.Height, "capture height")
	fs.IntVar(&c.FPS, "fps", c.FPS, "requested FPS")
	fs.StringVar(&c.Format, "format", c.Format, "YUYV or MJPG")
	fs.StringVar(&c.Matrix, "matrix", c.Matrix, "auto, 601 or 709")
	fs.StringVar(&c.Range, "range", c.Range, "auto, limited or full")
	fs.StringVar(&s.Port, "port", s.Port, "serial path, ble://AA:BB:CC:DD:EE:FF or off")
}

func (s Settings) Active() (image.Rectangle, error) {
	if s.Area == "" {
		return image.Rectangle{}, nil
	}
	var x, y, w, h int
	n, e := fmt.Sscanf(s.Area, "%d,%d,%d,%d", &x, &y, &w, &h)
	if e != nil || n != 4 || x > s.Video.Width || y > s.Video.Height || w > s.Video.Width || h > s.Video.Height || x < 0 || y < 0 || w < 2 || h < 2 || x+w > s.Video.Width || y+h > s.Video.Height {
		return image.Rectangle{}, errors.New("active rectangle must be x,y,width,height within frame")
	}
	return image.Rect(x, y, x+w, y+h), nil
}

func (s Settings) Validate() error {
	c := s.Video
	if s.PreviewFPS < 0 || s.PreviewFPS > 240 {
		return errors.New("preview fps must be 0–240")
	}
	if s.WindowWidth < 880 || s.WindowHeight < 480 || s.WindowWidth > 16384 || s.WindowHeight > 16384 {
		return errors.New("window size outside 880x480–16384x16384")
	}
	if c.Width < 2 || c.Height < 2 || c.FPS < 1 || c.Width > 16384 || c.Height > 16384 || c.FPS > 1000 {
		return errors.New("invalid size or fps")
	}
	for k, opts := range map[string][]string{"format": {c.Format, "YUYV", "MJPG"}, "matrix": {c.Matrix, "auto", "601", "709"}, "range": {c.Range, "auto", "limited", "full"}, "render": {s.Render, "packed", "nv12", "rgba"}, "fit": {s.Fit, "fit", "fill", "1:1"}} {
		valid := false
		for _, v := range opts[1:] {
			if opts[0] == v {
				valid = true
			}
		}
		if !valid {
			return fmt.Errorf("invalid %s %q", k, opts[0])
		}
	}
	_, e := s.Active()
	return e
}

func Path() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "kvm-hub", "settings.json")
}

func Load(s Settings) (Settings, error) {
	if Path() == "" {
		return s, nil
	}
	b, e := os.ReadFile(Path())
	if os.IsNotExist(e) {
		return s, nil
	}
	if e != nil {
		return s, e
	}
	if e = json.Unmarshal(b, &s); e != nil {
		return s, e
	}
	return s, s.Validate()
}

func (s Settings) Save() error {
	if e := s.Validate(); e != nil {
		return e
	}
	if Path() == "" {
		return errors.New("no user configuration directory")
	}
	dir := filepath.Dir(Path())
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	b, e := json.MarshalIndent(s, "", "  ")
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(dir, "settings-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(b)
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return os.Rename(f.Name(), Path())
}
