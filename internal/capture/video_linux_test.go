//go:build linux && (amd64 || arm64)

package capture

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeviceLinks(t *testing.T) {
	dir := t.TempDir()
	byID := filepath.Join(dir, "by-id")
	if err := os.Mkdir(byID, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"video0", "video1"} {
		node := filepath.Join(dir, name)
		if err := os.WriteFile(node, nil, 0600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(byID, "card-"+name)
		if err := os.Symlink("../"+name, link); err != nil {
			t.Fatal(err)
		}
		if got := deviceLinks(byID)[node]; got != link {
			t.Fatal(got)
		}
	}
}

func TestNegotiatedFormat(t *testing.T) {
	cfg := Config{Device: "/dev/video4", Format: "YUYV"}
	f := [52]uint32{capture, 0, 360, 360, 0x59455247, 1, 360}
	err := checkFormat(cfg, f)
	if err == nil || !strings.Contains(err.Error(), "GREY") || !strings.Contains(err.Error(), cfg.Device) {
		t.Fatal(err)
	}
	f = [52]uint32{capture, 0, 1920, 1080, yuyv, 1, 3840}
	if err := checkFormat(cfg, f); err != nil {
		t.Fatal(err)
	}
	f[6]--
	if checkFormat(cfg, f) == nil {
		t.Fatal("accepted short stride")
	}
}
