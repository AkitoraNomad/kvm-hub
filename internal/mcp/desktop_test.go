package mcp

import (
	"context"
	"encoding/json"
	"image"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/layout"
	"kvm-hub/internal/vision"
)

type testLayout struct{}

func (testLayout) Detect(_ context.Context, _ *image.Gray, r image.Rectangle) (layout.Scene, error) {
	return layout.Scene{Windows: []layout.Candidate{{Bounds: r, Title: image.Rect(0, 0, 64, 8), Label: image.Rect(0, 0, 64, 8), Content: image.Rect(0, 8, 64, 32)}}}, nil
}

func TestDesktopProtocol(t *testing.T) {
	ctx := t.Context()
	source := &endpoint{stamp: capture.Stamp{Generation: 4, Version: 1}}
	v := vision.NewWithLayout(source, image.Rectangle{}, editorOCR{}, testLayout{})
	g := New(v, Options{})
	a, b := sdk.NewInMemoryTransports()
	ss, err := g.server.Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client, err := sdk.NewClient(&sdk.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	call := func(tool string, args map[string]any, success bool, dst any) {
		t.Helper()
		result, e := client.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: args})
		if e != nil || result.IsError == success {
			t.Fatal(tool, result, e)
		}
		if dst != nil {
			raw, e := json.Marshal(result.StructuredContent)
			if e != nil {
				t.Fatal(e)
			}
			if err := json.Unmarshal(raw, dst); err != nil {
				t.Fatal(err)
			}
		}
	}
	var desktop layout.Desktop
	call("kvm_desktop", map[string]any{}, true, &desktop)
	if len(desktop.Windows) != 1 || desktop.Windows[0].Name != "Books.java" {
		t.Fatal(desktop)
	}
	args := map[string]any{"window_id": "w1", "layout_revision": desktop.Revision}
	var out outline
	call("kvm_code", args, true, &out)
	if len(out.Types) != 1 || out.Types[0] != "public class Reader" || source.reads != 1 {
		t.Fatal(out, source.reads)
	}
	var text reading
	call("kvm_read", args, true, &text)
	if text.Text == "" || text.ID == "" {
		t.Fatal(text)
	}
	for _, bad := range []map[string]any{
		{"window_id": ""}, {"region": ""}, {"window_id": "w1"}, {"region": "content"}, {"window_id": "w1", "region": "invalid", "layout_revision": desktop.Revision},
		{"window_id": "w1", "layout_revision": desktop.Revision, "roi": []int{0, 0, 64, 32}},
	} {
		call("kvm_read", bad, false, nil)
		call("kvm_code", bad, false, nil)
	}
	source.stamp.Generation++
	call("kvm_read", args, false, nil)
}
