package mcp

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCallDetails(t *testing.T) {
	g := New(fixture(t), Options{Images: true, CallDetails: true})
	c, s := sdk.NewInMemoryTransports()
	if _, err := g.server.Connect(t.Context(), s, nil); err != nil {
		t.Fatal(err)
	}
	client, err := sdk.NewClient(&sdk.Implementation{Name: "history", Version: "1"}, nil).Connect(t.Context(), c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	call := func(name string, in map[string]any) Event {
		t.Helper()
		_, _ = client.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: in})
		m := g.Metrics()
		if len(m.Recent) == 0 || m.Recent[0].Tool != name {
			t.Fatal(m)
		}
		return m.Recent[0]
	}
	for range 6 {
		e := call("kvm_status", map[string]any{})
		if !e.OK || !strings.Contains(e.Result, "online") || e.Arguments != "{}" {
			t.Fatal(e)
		}
	}
	e := call("kvm_screenshot", map[string]any{"roi": []int{1, 2, 5, 6}})
	if !e.OK || !strings.Contains(e.Arguments, "roi") || !strings.Contains(e.Result, "image/png") || !strings.Contains(e.Result, "frame_id") || strings.Contains(e.Result, "iVBOR") {
		t.Fatal(e)
	}
	e = call("kvm_read", map[string]any{"limit": -1})
	if e.OK || !strings.Contains(e.Result, "limit") {
		t.Fatal(e)
	}
	e = call("kvm_type_text", map[string]any{"text": "secret"})
	if e.OK || strings.Contains(e.Result+e.Arguments, "secret") {
		t.Fatal(e)
	}
	m := g.Metrics()
	if len(m.Recent) != 6 || m.Calls != 9 || m.Failures != 2 {
		t.Fatal(m)
	}
	g.ClearRecent()
	if len(g.Metrics().Recent) != 0 || len(m.Recent) != 6 || g.Metrics().Calls != 9 {
		t.Fatal("invalid history after clear")
	}
}
func TestHistoryBounds(t *testing.T) {
	p := &sdk.CallToolParamsRaw{Name: "kvm_type_text", Arguments: json.RawMessage(`{"text":"password","frame_id":"f1"}`)}
	if s := argumentPreview(p); strings.Contains(s, "password") || !strings.Contains(s, "f1") {
		t.Fatal(s)
	}
	if s := previewJSON(strings.Repeat("文", detailLimit)); !utf8.ValidString(s) || len(s) > detailLimit+64 || !strings.Contains(s, "128 KiB") {
		t.Fatal(len(s))
	}
}
