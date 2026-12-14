package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"kvm-hub/internal/backend"
	"kvm-hub/internal/backend/local"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/hid"
	"kvm-hub/internal/vision"
)

// A two-state test desktop changes only after HID reports. The provider
// reads that change from the feed, independently of the MCP result.
type desktop struct {
	mu    sync.Mutex
	state byte
	caret byte
	cmds  []string
	down  bool
}

func (d *desktop) Command(cmd string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if cmd == "STATUS" {
		st := hid.Status{USB: 1}
		if d.down {
			st.Buttons = 1
		}
		return "OK " + st.String(), nil
	}
	d.cmds = append(d.cmds, cmd)
	switch cmd {
	case "CLICK LEFT":
		d.state = 80
	case "KEY A":
		if d.state == 80 {
			d.state = 160
		}
	case "DOWN LEFT":
		d.down = true
	case "RELEASE", "UP LEFT":
		d.down = false
	}
	return "OK", nil
}
func (d *desktop) Next(ctx context.Context) (*capture.Frame, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(8 * time.Millisecond):
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	data := make([]byte, 64*32*2)
	for j := 0; j < len(data); j += 2 {
		data[j] = d.state
		data[j+1] = 128
	}
	data[len(data)-2] ^= d.caret
	return capture.NewFrame(capture.Format{Pixel: "YUYV", Width: 64, Height: 32, Stride: 128}, data, nil), nil
}
func (*desktop) Close()                {}
func (*desktop) InvalidFrames() uint64 { return 0 }
func (*desktop) Name() string          { return "simulator" }
func (*desktop) Recognize(_ context.Context, img *image.Gray, _ image.Rectangle) ([]vision.Element, error) {
	text := map[byte]string{0: "Open", 80: "Name", 160: "a"}[img.Pix[0]]
	return []vision.Element{{Bounds: vision.Box{8, 8, 30, 18}, Kind: "text", Text: text, Confidence: .95}}, nil
}
func (d *desktop) held() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.down }
func until(t *testing.T, test func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !test() {
		if time.Now().After(deadline) {
			t.Fatal("timeout")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
func TestControlMCP(t *testing.T) {
	d := &desktop{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	feed := &capture.Feed{Open: func(capture.Config) (capture.Source, error) { return d, nil }}
	go feed.Run(ctx, capture.Config{}, true, func() {})
	engine := vision.New(feed, image.Rectangle{}, d)
	session := local.NewControl(feed, d)
	defer session.Close()
	until(t, func() bool { return session.State().Ready && engine.Status().Online })
	g := New(engine, Options{Input: session})
	c, s := sdk.NewInMemoryTransports()
	if _, e := g.server.Connect(ctx, s, nil); e != nil {
		t.Fatal(e)
	}
	client, e := sdk.NewClient(&sdk.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, c, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer client.Close()
	call := func(tool string, ok bool, args map[string]any) string {
		t.Helper()
		res, e := client.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: args})
		if e != nil || res.IsError == ok {
			t.Fatalf("%s: %+v %v", tool, res, e)
		}
		return res.Content[0].(*sdk.TextContent).Text
	}
	observe := func(want string) vision.Observation {
		t.Helper()
		call("kvm_observe", true, map[string]any{})
		o, ok := engine.Latest()
		if !ok || o.Elements[0].Text != want {
			t.Fatal(want, o)
		}
		return o
	}
	first := observe("Open")
	for _, keys := range []string{"CTRL B", "CTRL ALT B", "ENTER"} {
		call("kvm_key_combo", false, map[string]any{"frame_id": first.ID, "keys": keys})
	}
	call("kvm_key_combo", false, map[string]any{"frame_id": first.ID, "keys": "ALT F2"})
	call("kvm_read", true, map[string]any{"mode": "diff"})
	diff, _ := engine.Latest()
	call("kvm_click", false, map[string]any{"frame_id": diff.ID, "point": []int{12, 10}})
	time.Sleep(160 * time.Millisecond)
	first = observe("Open")
	click := map[string]any{"frame_id": first.ID, "element_id": first.Elements[0].ID}
	if r := call("kvm_click", true, click); !strings.Contains(r, "screen_changed") {
		t.Fatal(r)
	}
	// The original observation remains a read-only baseline after the action.
	for _, args := range []map[string]any{{"stable_ms": -1}, {"stable_ms": 100, "timeout_ms": 100}, {"min_ratio": 1.01}, {"min_ratio": -1}} {
		call("kvm_wait_change", false, args)
	}
	result := call("kvm_wait_change", true, map[string]any{"frame_id": first.ID, "roi": []int{32, 0, 64, 32}, "stable_ms": 160, "min_ratio": 0.01})
	var settled vision.Change
	if err := json.Unmarshal([]byte(result), &settled); err != nil || !settled.Stable || !settled.Changed || settled.TimedOut {
		t.Fatal(result, err)
	}
	call("kvm_click", false, click)
	second := observe("Name")
	time.Sleep(160 * time.Millisecond)
	call("kvm_type_text", true, map[string]any{"frame_id": second.ID, "text": "a"})
	third := observe("a")
	call("kvm_key_combo", false, map[string]any{"frame_id": third.ID, "keys": "CTRL ALT DELETE"})
	call("kvm_type_text", false, map[string]any{"frame_id": third.ID, "text": "a\n"})
	d.mu.Lock()
	d.state = 0
	d.mu.Unlock()
	until(t, func() bool { s, _ := engine.Snapshot(); return s.Gray != nil && s.Gray.Pix[0] == 0 })
	time.Sleep(160 * time.Millisecond)
	call("kvm_click", false, map[string]any{"frame_id": third.ID, "point": []int{12, 10}})
	fourth := observe("Open")
	time.Sleep(160 * time.Millisecond)
	finished := make(chan error, 1)
	go func() {
		res, e := client.CallTool(ctx, &sdk.CallToolParams{Name: "kvm_drag", Arguments: map[string]any{"frame_id": fourth.ID, "point": []int{10, 10}, "end": []int{40, 10}}})
		if e == nil && !res.IsError {
			e = fmt.Errorf("revoked drag succeeded")
		}
		finished <- e
	}()
	until(t, d.held)
	g.cancelInput(true)
	if e := <-finished; e != nil {
		t.Fatal(e)
	}
	until(t, func() bool { return !d.held() })
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.cmds) < 5 || !slices.Contains(d.cmds, "KEY A") || strings.Count(strings.Join(d.cmds, ","), "CLICK LEFT") != 1 || d.cmds[len(d.cmds)-1] != "RELEASE" {
		t.Fatal(d.cmds)
	}
	t.Log("observed Open → clicked → observed Name → typed → verified a; rejected replay and stale target; revoked active drag")
}

func TestDesktopKeysOptIn(t *testing.T) {
	d := &desktop{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	feed := &capture.Feed{Open: func(capture.Config) (capture.Source, error) { return d, nil }}
	go feed.Run(ctx, capture.Config{}, true, func() {})
	v := vision.New(feed, image.Rectangle{}, d)
	session := local.NewControl(feed, d)
	defer session.Close()
	until(t, func() bool { return session.State().Ready && v.Status().Online })
	g := New(v, Options{Input: session, DesktopKeys: true})
	c, s := sdk.NewInMemoryTransports()
	if _, e := g.server.Connect(ctx, s, nil); e != nil {
		t.Fatal(e)
	}
	client, e := sdk.NewClient(&sdk.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, c, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer client.Close()
	call := func(name string, args map[string]any, ok bool) {
		t.Helper()
		result, err := client.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError == ok {
			t.Fatal(name, result, err)
		}
	}
	call("kvm_read", map[string]any{"limit": 257}, false)
	call("kvm_read", map[string]any{"mode": "diff"}, true)
	o, _ := v.Latest()
	if !g.status().DesktopKeys || o.Mode != "diff" {
		t.Fatal(o)
	}
	call("kvm_key_combo", map[string]any{"frame_id": o.ID, "keys": "CTRL ALT DELETE"}, false)
	call("kvm_key_combo", map[string]any{"frame_id": o.ID, "keys": "CTRL B"}, false)
	call("kvm_key_combo", map[string]any{"frame_id": o.ID, "keys": "ENTER"}, true)
	d.mu.Lock()
	defer d.mu.Unlock()
	if !slices.Contains(d.cmds, "KEY ENTER") {
		t.Fatal(d.cmds)
	}
}

func TestCompact(t *testing.T) {
	o := vision.Observation{ID: "one", Cached: true, Elements: []vision.Element{{Text: "Open", Confidence: .92, Center: [2]int{12, 20}}, {Text: "Project"}}}
	a := compact(o, readRequest{Limit: 1, Centers: true})
	if !a.Truncated || a.Text != "12,20 92% Open" || a.Source != "cache" {
		t.Fatal(a)
	}
	b := compact(o, readRequest{Limit: 2})
	if b.Truncated || b.Text != "Open\nProject" {
		t.Fatal(b)
	}
}

// Verify the three text tools against a changing stream and keep the
// one-action token separate from the longer-lived semantic revision.
func TestScreenWaitAndDelta(t *testing.T) {
	d := &desktop{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	feed := &capture.Feed{Open: func(capture.Config) (capture.Source, error) { return d, nil }}
	go feed.Run(ctx, capture.Config{}, true, func() {})
	engine := vision.New(feed, image.Rectangle{}, d)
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
		res, e := client.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		if e != nil || res.IsError {
			t.Fatal(res, e)
		}
		if err := json.Unmarshal([]byte(res.Content[0].(*sdk.TextContent).Text), out); err != nil {
			t.Fatal(err)
		}
	}
	var initial screenResult
	call("kvm_screen", map[string]any{}, &initial)
	if !initial.Reset || len(initial.Elements) != 1 || initial.Elements[0].Text != "Open" {
		t.Fatal(initial)
	}
	go func() {
		time.Sleep(70 * time.Millisecond)
		d.mu.Lock()
		d.state = 80
		d.mu.Unlock()
	}()
	var m matchResult
	call("kvm_wait_for", map[string]any{"query": "name", "timeout_ms": 2000}, &m)
	if m.Match == nil || m.Match.Text != "Name" || m.Match.ID == initial.Elements[0].ID {
		t.Fatal(m)
	}
	var delta screenResult
	call("kvm_changes", map[string]any{"since": initial.Revision}, &delta)
	if delta.Reset || len(delta.Elements) != 1 || delta.Elements[0].ID != m.Match.ID || !slices.Equal(delta.Removed, []string{initial.Elements[0].ID}) || delta.FrameID == m.FrameID || delta.Revision != m.Revision {
		t.Fatal(delta)
	}
	if _, _, err := engine.Claim(m.FrameID); err == nil {
		t.Fatal("accepted superseded frame")
	}
}

// Reading a static header must not mask a redraw elsewhere in the editor.
func TestIDEKeyChecksOutsideOCRRegion(t *testing.T) {
	d := &desktop{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	feed := &capture.Feed{Open: func(capture.Config) (capture.Source, error) { return d, nil }}
	go feed.Run(ctx, capture.Config{}, true, func() {})
	v := vision.New(feed, image.Rectangle{}, d)
	session := local.NewControl(feed, d)
	defer session.Close()
	until(t, func() bool { return session.State().Ready && v.Status().Online })
	g := New(v, Options{Input: session, IDEKeys: true})
	o, err := v.Observe(ctx, []int{0, 0, 64, 20})
	if err != nil {
		t.Fatal(err)
	}
	// One changed pixel at (63,31) is well under the global 2% threshold.
	d.mu.Lock()
	d.caret = 255
	d.mu.Unlock()
	until(t, func() bool {
		s, err := v.Snapshot()
		return err == nil && s.Gray.GrayAt(63, 31).Y == 255
	})
	_, err = g.act(ctx, target{FrameID: o.ID}, backend.Action{Kind: "key", Keys: "CTRL B"})
	if err == nil || !strings.Contains(err.Error(), "target or screen changed") {
		t.Fatal("expected rejection after redraw", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if slices.Contains(d.cmds, "KEY CTRL B") {
		t.Fatal("unexpected key after redraw")
	}
}

func TestIDEKeyPermission(t *testing.T) {
	d := &desktop{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	feed := &capture.Feed{Open: func(capture.Config) (capture.Source, error) { return d, nil }}
	go feed.Run(ctx, capture.Config{}, true, func() {})
	v := vision.New(feed, image.Rectangle{}, d)
	session := local.NewControl(feed, d)
	defer session.Close()
	until(t, func() bool { return session.State().Ready && v.Status().Online })
	g := New(v, Options{Input: session, IDEKeys: true})
	if st := g.status(); !st.IDEKeys || st.DesktopKeys {
		t.Fatal(st)
	}
	c, s := sdk.NewInMemoryTransports()
	if _, err := g.server.Connect(ctx, s, nil); err != nil {
		t.Fatal(err)
	}
	client, err := sdk.NewClient(&sdk.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	key := func(id, keys string, ok bool) {
		t.Helper()
		res, err := client.CallTool(ctx, &sdk.CallToolParams{Name: "kvm_key_combo", Arguments: map[string]any{"frame_id": id, "keys": keys}})
		if err != nil || res.IsError == ok {
			t.Fatal(keys, res, err)
		}
	}
	diff, err := v.Read(ctx, nil, "diff")
	if err != nil {
		t.Fatal(err)
	}
	key(diff.ID, "CTRL B", false)
	time.Sleep(160 * time.Millisecond)
	for _, keys := range []string{"CTRL B", "CTRL ALT B"} {
		o, err := v.Observe(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		key(o.ID, "ENTER", false)
		key(o.ID, "ALT F2", false)
		key(o.ID, keys, true)
		key(o.ID, keys, false)
		time.Sleep(160 * time.Millisecond)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !slices.Contains(d.cmds, "KEY CTRL B") || !slices.Contains(d.cmds, "KEY CTRL ALT B") || slices.Contains(d.cmds, "KEY ENTER") {
		t.Fatal(d.cmds)
	}
}

// Exercise SDK schema validation and the local executor together. The fake
// display ignores wheel input, so an unchanged screen must not cause a retry.
func TestScrollAxes(t *testing.T) {
	d := &desktop{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	feed := &capture.Feed{Open: func(capture.Config) (capture.Source, error) { return d, nil }}
	go feed.Run(ctx, capture.Config{}, true, func() {})
	v := vision.New(feed, image.Rectangle{}, d)
	session := local.NewControl(feed, d)
	defer session.Close()
	until(t, func() bool { return session.State().Ready && v.Status().Online })
	g := New(v, Options{Input: session})
	c, s := sdk.NewInMemoryTransports()
	if _, err := g.server.Connect(ctx, s, nil); err != nil {
		t.Fatal(err)
	}
	client, err := sdk.NewClient(&sdk.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	call := func(id string, args map[string]any, ok bool) {
		t.Helper()
		args["frame_id"] = id
		args["point"] = []int{0, 0}
		result, err := client.CallTool(ctx, &sdk.CallToolParams{Name: "kvm_scroll", Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		if result.IsError == ok {
			t.Fatalf("scroll %v: %v", args, result.Content[0].(*sdk.TextContent).Text)
		}
	}
	for _, tc := range []struct {
		args map[string]any
		want []string
	}{
		{map[string]any{"horizontal": 8}, []string{"WHEEL 0 8"}},
		{map[string]any{"vertical": -2}, []string{"WHEEL -2 0"}},
		{map[string]any{"horizontal": -10, "vertical": 10}, []string{"WHEEL 10 -10"}},
		{map[string]any{"horizontal": 3, "shift_wheel": true, "allow_ime_switch": true}, []string{"KEYDOWN SHIFT", "WHEEL -3 0", "KEYUP SHIFT"}},
	} {
		obs, err := v.Observe(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Invalid axes must be rejected before consuming the observation.
		for _, bad := range []map[string]any{
			{}, {"vertical": 0, "horizontal": 0}, {"horizontal": 11}, {"vertical": -11},
			{"shift_wheel": true, "horizontal": 1}, {"shift_wheel": true, "allow_ime_switch": true, "vertical": 1}, {"shift_wheel": true, "allow_ime_switch": true, "horizontal": 1, "vertical": 1},
		} {
			call(obs.ID, bad, false)
		}
		call(obs.ID, tc.args, true)
		d.mu.Lock()
		got := slices.Clone(d.cmds)
		d.cmds = nil
		d.mu.Unlock()
		want := append([]string{"ABS 0 0"}, tc.want...)
		want = append(want, "RELEASE")
		if !slices.Equal(got, want) {
			t.Fatalf("scroll %v: got %v want %v", tc.args, got, want)
		}
	}
}
