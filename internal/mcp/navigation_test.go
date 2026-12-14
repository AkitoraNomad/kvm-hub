package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"kvm-hub/internal/backend"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/vision"
)

func navigationClient(t *testing.T, g *Gateway) *sdk.ClientSession {
	t.Helper()
	ctx := t.Context()
	c, s := sdk.NewInMemoryTransports()
	if _, err := g.server.Connect(ctx, s, nil); err != nil {
		t.Fatal(err)
	}
	client, err := sdk.NewClient(&sdk.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestNavigationAndEditTools(t *testing.T) {
	for _, tc := range []struct {
		name, mode, tool, keys string
		edit, enter, ok        bool
	}{
		{"move", "diff", "move", "", false, false, true},
		{"scroll", "diff", "scroll", "", false, false, true},
		{"escape", "diff", "key_combo", "ESC", false, false, true},
		{"click", "diff", "click", "", true, true, false},
		{"shift", "diff", "scroll", "SHIFT", true, true, false},
		{"edit needs OCR", "diff", "key_combo", "BACKSPACE", true, false, false},
		{"edit needs permission", "", "key_combo", "DELETE", false, true, false},
		{"ide does not imply undo", "", "key_combo", "CTRL Z", false, false, false},
		{"backspace", "", "key_combo", "BACKSPACE", true, false, true},
		{"delete", "", "key_combo", "DELETE", true, false, true},
		{"undo", "", "key_combo", "CTRL Z", true, false, true},
		{"edit excludes enter", "", "key_combo", "ENTER", true, false, false},
		{"enter", "", "key_combo", "ENTER", false, true, true},
		{"enter excludes launcher", "", "key_combo", "ALT F2", true, true, false},
		{"type", "diff", "type_text", "", true, true, false},
		{"java", "", "type_text", "", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			e := &endpoint{stamp: capture.Stamp{Generation: 1, Version: 2}}
			v := vision.New(e, image.Rectangle{}, &desktop{})
			g := New(v, Options{Input: e, IDEKeys: true, EditKeys: tc.edit, EnterKey: tc.enter})
			if s := g.status(); s.EditKeys != tc.edit || s.EnterKey != tc.enter || s.DesktopKeys {
				t.Fatal(s)
			}
			client := navigationClient(t, g)
			defer client.Close()
			obs, err := v.Read(ctx, nil, tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			args := map[string]any{"frame_id": obs.ID, "skip_wait": true}
			switch tc.tool {
			case "key_combo":
				args["keys"] = tc.keys
			case "type_text":
				args["text"] = "中文"
				args["java_unicode"] = true
			default:
				args["point"] = []int{20, 15}
				if tc.tool == "scroll" {
					args["horizontal"] = 1
					if tc.keys == "SHIFT" {
						args["shift_wheel"] = true
						args["allow_ime_switch"] = true
					}
				}
			}
			res, err := client.CallTool(ctx, &sdk.CallToolParams{Name: "kvm_" + tc.tool, Arguments: args})
			if err != nil || res.IsError == tc.ok {
				t.Fatal(res, err)
			}
			if !tc.ok {
				if len(e.requests) != 0 {
					t.Fatal(e.requests)
				}
				return
			}
			var r response
			if err := json.Unmarshal([]byte(res.Content[0].(*sdk.TextContent).Text), &r); err != nil || !r.Acknowledged || r.Outcome != "not_checked" || r.Evidence != nil || len(e.requests) != 1 || e.reads != 1 {
				t.Fatal(err, r, e)
			}
			if tc.tool == "type_text" && e.requests[0].Text != `\u4e2d\u6587` {
				t.Fatal(e.requests)
			}
			if _, _, err := v.Claim(obs.ID); err == nil {
				t.Fatal("reused observation")
			}
		})
	}
}

func TestTextTapLimits(t *testing.T) {
	for _, s := range []string{strings.Repeat("A", 138), strings.Repeat("B", 192), strings.Repeat("中", 32)} {
		if taps, err := (textInput{Text: s, JavaUnicode: true}).taps(); err != nil || len(taps) > 192 || len(taps) < 138 {
			t.Fatal(taps, err)
		}
	}
	for _, a := range []textInput{{Text: "中文"}, {Text: "\n", JavaUnicode: true}, {Text: "😀", JavaUnicode: true}, {Text: strings.Repeat("中", 33), JavaUnicode: true}, {Text: strings.Repeat("a", 193)}} {
		if _, err := a.taps(); err == nil {
			t.Fatal(a)
		}
	}
}

func TestCaretBlink(t *testing.T) {
	area := image.Rect(0, 0, 1920, 1080)
	a := vision.Sample{Gray: image.NewGray(area)}
	b := vision.Sample{Gray: image.NewGray(area)}
	for i := 0; i < 18; i++ {
		b.Gray.Pix[i*b.Gray.Stride+12] = 255
	}
	d := vision.Compare(a, b, area)
	nav := backend.Action{Kind: "key", Keys: "CTRL B"}
	if !caretBlink(d, nav, area) {
		t.Fatal(d)
	}
	for _, action := range []backend.Action{{Kind: "click"}, {Kind: "type"}, {Kind: "key", Keys: "DELETE"}, {Kind: "key", Keys: "CTRL Z"}, {Kind: "key", Keys: "ENTER"}} {
		if caretBlink(d, action, area) {
			t.Fatal(action)
		}
	}
	b.Gray.Pix[b.Gray.Stride+12] = 0
	if caretBlink(vision.Compare(a, b, area), nav, area) {
		t.Fatal("ignored disjoint changes")
	}
}

// Simulate a new thumbnail title inside the tooltip region with each move.
type scanFixture struct {
	*endpoint
	calls        int
	switchWindow bool
}

func (f *scanFixture) Sample(ctx context.Context, after capture.Stamp, rgb bool) (capture.Sample, error) {
	s, err := f.endpoint.Sample(ctx, after, rgb)
	if s.Gray != nil {
		s.Gray.Pix[8*s.Gray.Stride+8] = s.Gray.Pix[0]
		s.Gray.Pix[0] = 0
		if f.switchWindow && len(f.requests) > 0 {
			for i := range s.Gray.Pix {
				s.Gray.Pix[i] = 255
			}
		}
	}
	return s, err
}
func (*scanFixture) Name() string { return "scan fixture" }
func (f *scanFixture) Recognize(_ context.Context, _ *image.Gray, _ image.Rectangle) ([]vision.Element, error) {
	f.calls++
	text := "Other"
	if f.calls == 2 {
		text = "DBeaver 21.2"
	}
	return []vision.Element{{Bounds: vision.Box{8, 8, 30, 18}, Text: text, Confidence: .95}}, nil
}

func TestHoverTool(t *testing.T) {
	f := &scanFixture{endpoint: &endpoint{stamp: capture.Stamp{Generation: 1, Version: 1}}}
	v := vision.New(f, image.Rectangle{}, f)
	g := New(v, Options{Input: f, MoveOnly: true})
	client := navigationClient(t, g)
	defer client.Close()
	ctx := t.Context()
	obs, err := v.Read(ctx, []int{32, 20, 64, 32}, "diff")
	if err != nil {
		t.Fatal(err)
	}
	req := hoverRequest{FrameID: obs.ID, Points: [][]int{{54, 26}, {46, 26}}, ROI: []int{0, 0, 32, 20}, Query: "dbeaver", Dwell: 150}
	result, err := client.CallTool(ctx, &sdk.CallToolParams{Name: "kvm_hover_scan", Arguments: req})
	if err != nil || result.IsError {
		t.Fatal(result, err)
	}
	var got hoverResult
	if err := json.Unmarshal([]byte(result.Content[0].(*sdk.TextContent).Text), &got); err != nil || got.Checked != 2 || got.Point == nil || *got.Point != [2]int{46, 26} || got.Text != "DBeaver 21.2" {
		t.Fatal(got, err)
	}
}

func TestHoverScan(t *testing.T) {
	for _, mode := range []string{"match", "cancel", "outside", "window change", "restart"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &scanFixture{endpoint: &endpoint{stamp: capture.Stamp{Generation: 1, Version: 1}}, switchWindow: mode == "window change"}
				v := vision.New(f, image.Rectangle{}, f)
				g := New(v, Options{Input: f, MoveOnly: true})
				ctx := t.Context()
				obs, err := v.Read(ctx, []int{32, 20, 64, 32}, "diff")
				if err != nil {
					t.Fatal(err)
				}
				req := hoverRequest{FrameID: obs.ID, Points: [][]int{{54, 26}, {46, 26}, {58, 26}}, ROI: []int{0, 0, 32, 20}, Query: "dbeaver", Dwell: 150}
				switch mode {
				case "restart":
					f.stamp.Generation++
				case "outside":
					req.Points[2][0] = 20
				case "cancel":
					done := make(chan error, 1)
					go func() { _, err := g.hoverScan(ctx, req); done <- err }()
					synctest.Wait()
					g.cancelInput(false)
					if err := <-done; !errors.Is(err, context.Canceled) || len(f.requests) != 1 || f.calls != 0 {
						t.Fatal(err, f.requests, f.calls)
					}
					return
				}
				start := time.Now()
				out, err := g.hoverScan(ctx, req)
				switch mode {
				case "match":
					if err != nil || out.Checked != 2 || out.Point == nil || *out.Point != [2]int{46, 26} || out.Text != "DBeaver 21.2" || f.calls != 2 || len(f.requests) != 2 || time.Since(start) != 300*time.Millisecond {
						t.Fatal(err, out, f.calls, f.requests)
					}
				case "window change":
					if err == nil || len(f.requests) != 1 || f.calls != 0 {
						t.Fatal(err, f.requests)
					}
				default:
					if err == nil || len(f.requests) != 0 {
						t.Fatal(err, f.requests)
					}
				}
				for _, a := range f.requests {
					if a.Kind != "move" {
						t.Fatal(a)
					}
				}
				latest, ok := v.Latest()
				wantLatest := mode != "restart"
				if ok != wantLatest || (ok && latest.ID != obs.ID) {
					t.Fatal(latest)
				}
				if _, _, err := v.Claim(obs.ID); err == nil {
					t.Fatal("scan granted new input")
				}
			})
		})
	}
}
