package mcp

import (
	"context"
	"encoding/json"
	"image"
	"slices"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/vision"
)

func TestCodeSections(t *testing.T) {
	o := vision.Observation{ID: "one", Elements: []vision.Element{
		{Text: "import a.Store;", Confidence: .8},
		{Text: "class Reader {", Confidence: .8},
		{Text: "private Store store = new Store();", Confidence: .8},
		{Text: "public Book get() { return store.read(); }", Confidence: .8},
		{Text: "int bogus()", Confidence: .59},
		{Text: "return get();", Confidence: 1},
	}}
	all := summarize(o, "all", 3)
	if !all.Truncated || !slices.Equal(all.Types, []string{"class Reader"}) || all.Methods != nil {
		t.Fatal(all)
	}
	methods := summarize(o, "methods", 1)
	if methods.Truncated || methods.FrameID != "one" || !slices.Equal(methods.Methods, []string{"public Book get()"}) || methods.Types != nil {
		t.Fatal(methods)
	}
	deps := summarize(o, "dependencies", 2)
	if deps.Truncated || !slices.Equal(deps.Imports, []string{"import a.Store"}) || !slices.Equal(deps.Fields, []string{"private Store store"}) {
		t.Fatal(deps)
	}
}

type editorOCR struct{}

func (editorOCR) Name() string { return "fixture" }
func (editorOCR) Recognize(_ context.Context, g *image.Gray, r image.Rectangle) ([]vision.Element, error) {
	items := []vision.Element{
		{Bounds: vision.Box{1, 1, 25, 6}, Text: "Books.java", Confidence: .95},
		{Bounds: vision.Box{1, 9, 60, 15}, Text: "public class Reader {", Confidence: .96},
		{Bounds: vision.Box{1, 16, 60, 23}, Text: "private Store store;", Confidence: .97},
		{Bounds: vision.Box{1, 24, 60, 30}, Text: "public void refresh() {", Confidence: .45},
	}
	if g.Pix[0] == 80 {
		items[1].Text = "public interface Store {"
	}
	return slices.DeleteFunc(items, func(el vision.Element) bool { return !el.Bounds.Rect().In(r) }), nil
}

func TestSymbolWaitMCP(t *testing.T) {
	d := &desktop{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	feed := &capture.Feed{Open: func(capture.Config) (capture.Source, error) { return d, nil }}
	go feed.Run(ctx, capture.Config{}, true, func() {})
	engine := vision.New(feed, image.Rectangle{}, editorOCR{})
	until(t, func() bool { return engine.Status().Online })
	g := New(engine, Options{})
	c, s := sdk.NewInMemoryTransports()
	if _, err := g.server.Connect(ctx, s, nil); err != nil {
		t.Fatal(err)
	}
	client, err := sdk.NewClient(&sdk.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	call := func(name string, args map[string]any, out any) {
		t.Helper()
		res, err := client.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError != (out == nil) {
			t.Fatal(name, args, res, err)
		}
		if out != nil {
			if err := json.Unmarshal([]byte(res.Content[0].(*sdk.TextContent).Text), out); err != nil {
				t.Fatal(err)
			}
		}
	}
	call("kvm_code", map[string]any{"section": "unknown"}, nil)
	call("kvm_code", map[string]any{"limit": 257}, nil)
	call("kvm_wait_symbol", map[string]any{"name": "Books.java", "kind": "file"}, nil)
	call("kvm_wait_symbol", map[string]any{"name": "Store", "kind": "type", "after_frame_id": "stale"}, nil)
	var file symbolResult
	call("kvm_wait_symbol", map[string]any{"name": "Books.java", "kind": "file", "roi": []int{0, 0, 30, 7}}, &file)
	if file.Status != "visible" || file.FrameID == "" {
		t.Fatal(file)
	}
	for _, args := range []map[string]any{
		{"kind": "method", "name": "refresh"}, // low confidence
		{"kind": "type", "name": "Store"},     // field reference only
		{"kind": "type", "name": "reader"},    // case
		{"kind": "type", "name": "Read"},      // prefix
	} {
		args["timeout_ms"] = 40
		var miss symbolResult
		call("kvm_wait_symbol", args, &miss)
		if miss.Status != "timed_out" || miss.FrameID != "" {
			t.Fatal(miss)
		}
	}
	// The pre-action ROI is narrow. The service should compare the actual
	// editor ROI in the old frame and not grant the consumed input ID again.
	o, err := engine.Observe(ctx, []int{0, 16, 64, 24})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := engine.Claim(o.ID); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"kind": "type", "name": "Reader", "after_frame_id": o.ID, "roi": []int{0, 8, 64, 32}, "timeout_ms": 1500}
	var old symbolResult
	call("kvm_wait_symbol", args, &old)
	if old.Status != "already_visible" || old.FrameID != "" {
		t.Fatal(old)
	}
	if _, _, err := engine.Claim(o.ID); err == nil {
		t.Fatal("input replay")
	}
	time.AfterFunc(80*time.Millisecond, func() { d.mu.Lock(); d.state = 80; d.mu.Unlock() })
	args["name"] = "Store"
	var fresh symbolResult
	call("kvm_wait_symbol", args, &fresh)
	if fresh.Status != "appeared" || fresh.Evidence != "public interface Store" || fresh.FrameID == o.ID {
		t.Fatal(fresh)
	}
	if _, _, err := engine.Claim(fresh.FrameID); err != nil {
		t.Fatal(err)
	}
}
