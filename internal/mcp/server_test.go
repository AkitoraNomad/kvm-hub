package mcp

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"kvm-hub/internal/ocr"
	"kvm-hub/internal/vision"
)

func fixture(t *testing.T) *vision.Engine {
	p := filepath.Join(t.TempDir(), "test.png")
	f, e := os.Create(p)
	if e != nil {
		t.Fatal(e)
	}
	e = png.Encode(f, image.NewGray(image.Rect(0, 0, 16, 16)))
	f.Close()
	if e != nil {
		t.Fatal(e)
	}
	v, e := vision.OpenImage(p, ocr.Tesseract{})
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func TestServerPermissions(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		g := New(fixture(t), Options{Images: allowed})
		c, s := sdk.NewInMemoryTransports()
		if _, e := g.server.Connect(t.Context(), s, nil); e != nil {
			t.Fatal(e)
		}
		client, e := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), c, nil)
		if e != nil {
			t.Fatal(e)
		}
		res, e := client.ListTools(t.Context(), nil)
		if e != nil {
			t.Fatal(e)
		}
		seen := false
		for _, v := range res.Tools {
			if v.Name == "kvm_screenshot" {
				seen = true
			}
			if !v.Annotations.ReadOnlyHint {
				t.Fatal(v)
			}
		}
		if allowed != seen {
			t.Fatal(res)
		}
		result, e := client.CallTool(t.Context(), &sdk.CallToolParams{Name: "kvm_screenshot", Arguments: map[string]any{}})
		if allowed && (e != nil || result.IsError || len(result.Content) == 0) {
			t.Fatal(result, e)
		}
		if !allowed && e == nil && !result.IsError {
			t.Fatal("image permission bypass")
		}
		client.Close()
	}
}
func TestPrivateSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private", "mcp.sock")
	g := New(fixture(t), Options{})
	server, e := g.Listen(path)
	if e != nil {
		t.Fatal(e)
	}
	defer server.Close()
	if e := checkDir(filepath.Dir(path)); e != nil {
		t.Fatal(e)
	}
	if other, e := g.Listen(path); e == nil {
		other.Close()
		t.Fatal("overwrote active socket")
	}
	server.Close()
	select {
	case <-server.Done():
	case <-time.After(time.Second):
		t.Fatal("listener did not stop")
	}
	if _, e = os.Stat(path); !os.IsNotExist(e) {
		t.Fatal(e)
	}
}
