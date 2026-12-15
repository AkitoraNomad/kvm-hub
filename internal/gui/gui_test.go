package gui

import (
	"context"
	"image"
	"image/png"
	"net"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/render"
	"github.com/egoist/mygo/ui"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"kvm-hub/internal/backend/local"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/hid"
	"kvm-hub/internal/kvm"
	"kvm-hub/internal/mcp"
	"kvm-hub/internal/ocr"
	"kvm-hub/internal/settings"
	"kvm-hub/internal/wayland"
)

func TestVideoChoiceAfterRenumber(t *testing.T) {
	card := capture.Device{Path: "/dev/video0", ByID: "/dev/v4l/by-id/card", Formats: []string{"YUYV"}}
	ir := capture.Device{Path: "/dev/video4", ByID: "/dev/v4l/by-id/ir", Formats: []string{"GREY"}}
	var a app
	for _, path := range []string{card.ByID, card.Path} {
		a.cfg.Video.Device = path
		a.draft = a.cfg
		a.videoChoices([]capture.Device{ir, card})
		if !slices.Equal(a.devices, []string{card.Path}) || a.draft.Video.Device != card.Path || a.videoPath(a.draft.Video.Device) != card.ByID {
			t.Fatal(a.devices, a.draft)
		}
	}
	a.cfg.Video.Device = card.ByID
	a.draft = a.cfg
	a.videoChoices([]capture.Device{ir})
	if a.videoPath(a.draft.Video.Device) != card.ByID {
		t.Fatal("lost disconnected device")
	}
}

type bridge struct {
	mu  sync.Mutex
	log []string
}

func (b *bridge) Command(cmd string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if cmd == "STATUS" {
		return "OK " + (hid.Status{USB: 1}).String(), nil
	}
	b.log = append(b.log, cmd)
	return "OK", nil
}

func TestInput(t *testing.T) {
	b := &bridge{}
	s := local.NewControl(nil, b)
	defer s.Close()
	end := time.Now().Add(time.Second)
	for !s.State().Ready && time.Now().Before(end) {
		time.Sleep(time.Millisecond)
	}
	id, err := s.Acquire("test")
	if err != nil {
		t.Fatal(err)
	}
	i := input{session: s, lease: id}
	v := kvm.Viewport{W: 1920, H: 1080, Frame: image.Pt(1920, 1080)}
	for _, ev := range []ui.InputEvent{
		{Kind: ui.InputPointerDown, X: 960, Y: 540},
		{Kind: ui.InputPointerUp, X: -1},
		{Kind: ui.InputKeyDown, Code: ui.CodeShiftRight},
		{Kind: ui.InputKeyDown, Code: ui.CodeKeyA},
		{Kind: ui.InputKeyDown, Code: ui.CodeKeyA, Repeat: true},
		{Kind: ui.InputPointerDown, X: 0, Y: 0},
		{Kind: ui.InputPointerMove, X: 1919, Y: 1079},
		{Kind: ui.InputPointerUp, X: -1},
		{Kind: ui.InputScroll, Precise: true, DY: 20},
		{Kind: ui.InputScroll, Precise: true, DY: 20},
		{Kind: ui.InputKeyUp, Code: ui.CodeKeyA},
		{Kind: ui.InputKeyUp, Code: ui.CodeShiftRight},
		{Kind: ui.InputScroll, DY: -40},
	} {
		if !i.handle(ev, v) {
			t.Fatal(ev)
		}
	}
	want := []string{"ABS 16392 16399", "DOWN LEFT", "UP LEFT", "KEYDOWN #229", "KEYDOWN #4",
		"ABS 0 0", "DOWN LEFT", "ABS 32767 32767", "UP LEFT", "ABS 0 0", "WHEEL -1 0",
		"KEYUP #4", "KEYUP #229", "ABS 0 0", "WHEEL 1 0"}
	for time.Now().Before(end) {
		b.mu.Lock()
		n := len(b.log)
		b.mu.Unlock()
		if n == len(want) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	i.handle(ui.InputEvent{Kind: ui.InputKeyDown, Code: ui.CodeF10}, v)
	s.Close()
	if i.lease != 0 || !slices.Equal(b.log, append(want, "RELEASE")) {
		t.Fatal(b.log)
	}
}

func TestPreview(t *testing.T) {
	for _, mode := range []string{"packed", "nv12", "rgba"} {
		var p preview
		done := 0
		f := capture.NewFrame(capture.Format{Width: 4, Height: 2, Stride: 8, Matrix: "601", Pixel: "YUYV"}, []byte{16, 128, 235, 128, 81, 90, 81, 240, 16, 128, 235, 128, 81, 90, 81, 240}, func() { done++ })
		if e := p.update(f, mode); e != nil {
			t.Fatal(e)
		}
		if mode == "packed" && done != 0 {
			t.Fatal("released mmap too soon")
		}
		img := ui.NewTester(func(c *ui.Context) { ui.Box(c).Fill().Draw(p.draw) }, 4, 2).Image()
		if img.Pix[0] > 2 || img.Pix[4] < 250 || img.Pix[12] < 240 {
			t.Errorf("%s %v", mode, img.Pix)
		}
		p.clear()
		if done != 1 {
			t.Fatal("mapping leak")
		}
	}
}

type offlineDevices struct{ local.Provider }

func (offlineDevices) Devices() []capture.Device           { return nil }
func (offlineDevices) Ports() []string                     { return nil }
func (offlineDevices) Modes(string, string) []capture.Mode { return nil }

type closingBridge struct {
	bridge
	closed bool
}

func (b *closingBridge) Close() { b.closed = true }

func TestDiscardSupersededConnection(t *testing.T) {
	a := app{driver: offlineDevices{}, feed: &capture.Feed{}, opening: make(chan connection, 1), lastTick: time.Now()}
	b := &closingBridge{}
	a.opening <- connection{control: local.NewControl(a.feed, b)}
	// The user switched sources and disabled input during the handshake.
	a.feed = &capture.Feed{}
	a.cfg.Port = "off"
	a.connect()
	a.poll()
	if !b.closed || a.input.session != nil || a.opening != nil || a.reopen {
		t.Fatal("obsolete input attached to new stream")
	}
}

func TestWindow(t *testing.T) {
	a := app{driver: offlineDevices{}, theme: ui.DarkTheme(), feed: &capture.Feed{}, cfg: settings.Base()}
	a.edit()
	img := ui.NewTester(a.view, 1120, 600).Image()
	if os.Getenv("KVM_TEST_UI") != "" {
		file, e := os.CreateTemp("", "kvm-test-*.png")
		if e != nil {
			t.Fatal(e)
		}
		defer file.Close()
		t.Log(file.Name())
		png.Encode(file, img)
	}
}

func TestPreviewSharpen(t *testing.T) {
	var p preview
	data := []byte{80, 128, 80, 128, 160, 128, 160, 128}
	data = append(data, data...)
	f := capture.NewFrame(capture.Format{Width: 4, Height: 2, Stride: 8, Pixel: "YUYV", Matrix: "601", Full: true}, data, nil)
	if err := p.update(f, "packed"); err != nil {
		t.Fatal(err)
	}
	defer p.clear()
	frame := func(sharpen bool) []byte {
		p.sharpen = sharpen
		return ui.NewTester(func(c *ui.Context) { ui.Box(c).Fill().Draw(p.draw) }, 4, 2).Image().Pix
	}
	before := frame(false)
	after := frame(true)
	if after[4] >= before[4] || after[8] <= before[8] || after[0] != before[0] || after[12] != before[12] {
		t.Fatal("expected only the edge to gain contrast", before, after)
	}
	if !slices.Equal(before, frame(false)) || data[2] != 80 || data[4] != 160 {
		t.Fatal("sharpening changed the source or the normal preview")
	}
}

func TestShaderGL(t *testing.T) {
	if os.Getenv("KVM_TEST_GL") == "" {
		t.Skip("requires EGL")
	}
	for _, matrix := range []string{"601", "709"} {
		for _, full := range []bool{true, false} {
			var p preview
			data := make([]byte, 256*16*2)
			for i := range data {
				data[i] = byte(i*7 + i/4)
			}
			f := capture.NewFrame(capture.Format{Width: 256, Height: 16, Stride: 512, Pixel: "YUYV", Matrix: matrix, Full: full}, data, nil)
			want, _ := f.RGBA(nil)
			if e := p.update(f, "packed"); e != nil {
				t.Fatal(e)
			}
			img, e := render.Still(render.Composition{Width: 256, Height: 16, Frames: 1, View: func(c *ui.Context, _ render.Frame) { ui.Box(c).Fill().Draw(p.draw) }}, 0, render.Options{Renderer: render.GPU, Workers: 1})
			if e != nil {
				t.Fatal(e)
			}
			for i, x := range img.Pix {
				d := int(x) - int(want.Pix[i])
				if d > 2 || d < -2 {
					t.Fatalf("%s full=%v sample=%d delta=%d", matrix, full, i, d)
				}
			}
			p.clear()
		}
	}
}

// exercise the actual view and event routing, using neither a camera nor HID.
type synthetic struct{}

func (synthetic) Next(ctx context.Context) (*capture.Frame, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(15 * time.Millisecond):
	}
	return capture.NewFrame(capture.Format{Width: 320, Height: 180, Pixel: "YUYV", Stride: 640, Matrix: "601"}, make([]byte, 320*180*2), nil), nil
}

func (synthetic) InvalidFrames() uint64 { return 0 }
func (synthetic) Close()                {}

func syntheticWindow(t *testing.T) (*app, *bridge) {
	t.Helper()
	a := &app{driver: offlineDevices{}, theme: ui.DarkTheme(), cfg: settings.Base(), feed: &capture.Feed{Open: func(capture.Config) (capture.Source, error) { return synthetic{}, nil }}}
	// Keep race-enabled UI tests independent of software shader throughput.
	a.cfg.Render = "rgba"
	b := new(bridge)
	a.input.session = local.NewControl(a.feed, b)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	ready := make(chan struct{}, 1)
	end := make(chan struct{})
	go func() {
		defer close(end)
		a.feed.Run(ctx, a.cfg.Video, true, func() {
			select {
			case ready <- struct{}{}:
			default:
			}
		})
	}()
	t.Cleanup(func() { a.stopService(); a.disconnect(); cancel(); <-end; a.preview.clear() })
	select {
	case <-ctx.Done():
		t.Fatal("no test frame")
	case <-ready:
	}
	for !a.state().Ready && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
	}
	if !a.state().Ready {
		t.Fatal("test bridge not ready")
	}
	return a, b
}

func TestControlWindow(t *testing.T) {
	a, b := syntheticWindow(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tt := ui.NewTester(a.view, 1100, 640)
	if err := tt.Click("启用键鼠"); err != nil {
		t.Fatal(err, tt.Texts())
	}
	if a.input.lease == 0 {
		t.Fatal("not active", tt.Texts())
	}
	lock := &mockLock{state: wayland.Active}
	a.input.shortcuts = lock
	tt.CodeDown(ui.Super, ui.CodeSuperLeft)
	tt.CodeUp(0, ui.CodeSuperLeft)
	tt.CodeDown(ui.Super, ui.CodeSuperRight)
	tt.CodeUp(0, ui.CodeSuperRight)
	tt.Press(552, 320)
	tt.Move(580, 310)
	tt.Release(580, 310)
	for ctx.Err() == nil {
		b.mu.Lock()
		ok := slices.Contains(b.log, "UP LEFT")
		b.mu.Unlock()
		if ok {
			break
		}
		time.Sleep(time.Millisecond)
	}
	tt.Key(0, ui.KeyF10)
	a.input.session.Close()
	if lock.restores != 1 || len(b.log) < 4 || !slices.Equal(b.log[:4], []string{"KEYDOWN #227", "KEYUP #227", "KEYDOWN #231", "KEYUP #231"}) {
		t.Fatal("Super/F10", lock, b.log)
	}
	if !slices.Contains(b.log, "DOWN LEFT") || !slices.Contains(b.log, "UP LEFT") || !slices.Contains(b.log, "RELEASE") || a.input.lease != 0 {
		t.Fatal(b.log, tt.Texts())
	}
}

type mockLock struct {
	state              wayland.LockState
	requests, restores int
}

func (l *mockLock) Inhibit() wayland.LockState { l.requests++; return l.state }
func (l *mockLock) State() wayland.LockState   { return l.state }
func (l *mockLock) Restore()                   { l.restores++; l.state = wayland.Unavailable }

func TestShortcutLock(t *testing.T) {
	b := &bridge{}
	s := local.NewControl(nil, b)
	defer s.Close()
	end := time.Now().Add(time.Second)
	for !s.State().Ready && time.Now().Before(end) {
		time.Sleep(time.Millisecond)
	}
	id, e := s.Acquire("local")
	if e != nil {
		t.Fatal(e)
	}
	l := &mockLock{state: wayland.Pending}
	i := input{session: s}
	i.begin(id, l)
	if i.lockState() != wayland.Pending || l.requests != 1 {
		t.Fatal(l)
	}
	l.state = wayland.Active
	for _, kind := range []ui.InputKind{ui.InputKeyDown, ui.InputKeyUp} {
		i.handle(ui.InputEvent{Kind: kind, Code: ui.CodeSuperLeft}, kvm.Viewport{})
	}
	for time.Now().Before(end) {
		b.mu.Lock()
		ok := slices.Contains(b.log, "KEYUP #227")
		b.mu.Unlock()
		if ok {
			break
		}
		time.Sleep(time.Millisecond)
	}
	l.state = wayland.Inactive
	i.handle(ui.InputEvent{Kind: ui.InputKeyDown, Code: ui.CodeKeyA}, kvm.Viewport{})
	i.release()
	s.Close()
	if i.lease != 0 || l.restores != 1 || !slices.Equal(b.log, []string{"KEYDOWN #227", "KEYUP #227", "RELEASE"}) {
		t.Fatal(l, b.log)
	}
}

func TestDashboard(t *testing.T) {
	a := app{driver: offlineDevices{}, theme: ui.DarkTheme(), feed: &capture.Feed{}, cfg: settings.Base()}
	a.home = true
	a.ocr = ocr.Tesseract{Language: "chi_sim"}
	tt := ui.NewTester(a.view, 1100, 720)
	if os.Getenv("KVM_TEST_UI") != "" {
		f, e := os.CreateTemp("", "kvm-overview-*.png")
		if e != nil {
			t.Fatal(e)
		}
		defer f.Close()
		t.Log(f.Name())
		png.Encode(f, tt.Image())
	}
	if e := tt.Click("近程桌面"); e != nil || a.home || !a.display.Load() {
		t.Fatal(e, tt.Texts())
	}
	if e := tt.Click("返回总览"); e != nil || !a.home || a.display.Load() {
		t.Fatal(e, tt.Texts())
	}
}

func TestDashboardKeyPermissions(t *testing.T) {
	a := app{driver: offlineDevices{}, theme: ui.DarkTheme(), feed: &capture.Feed{}, cfg: settings.Base()}
	a.home = true
	a.ocr = ocr.Tesseract{Language: "chi_sim"}
	tt := ui.NewTester(a.view, 880, 648)
	click := func(text string) {
		t.Helper()
		if err := tt.Click(text); err != nil {
			t.Fatal(err, tt.Texts())
		}
	}
	click("允许键鼠")
	click("编辑键")
	if !a.editKeys || a.ideKeys || a.enterKey {
		t.Fatal("unexpected edit permission")
	}
	click("允许 Enter")
	if !a.enterKey || !a.editKeys || a.ideKeys {
		t.Fatal("unexpected Enter permission")
	}
	click("允许键鼠")
	if a.enterKey || a.editKeys || a.ideKeys || a.controlEnabled {
		t.Fatal("permissions still enabled")
	}
}

func TestMCPPreview(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	a, _ := syntheticWindow(t)
	a.home, a.controlEnabled, a.ideKeys, a.ocr = true, true, true, sampleOCR{}
	a.startService()
	service := a.listener
	if service == nil {
		t.Fatal(a.notice)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	conn, err := net.Dial("unix", mcp.SocketPath())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client, err := sdk.NewClient(&sdk.Implementation{Name: "gui-test", Version: "1"}, nil).Connect(ctx, &sdk.IOTransport{Reader: conn, Writer: conn}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	tt := ui.NewTester(a.view, 880, 520)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(label, err, tt.Texts())
		}
		tt.Frame()
	}
	check := func() {
		t.Helper()
		if a.listener != service || !a.controlEnabled || !a.ideKeys || a.input.lease != 0 {
			t.Fatal("MCP interrupted", tt.Texts())
		}
		res, err := client.CallTool(ctx, &sdk.CallToolParams{Name: "kvm_read", Arguments: map[string]any{"mode": "diff"}})
		if err != nil || res.IsError {
			t.Fatal("original MCP connection lost", res, err)
		}
	}
	check()
	click("近程桌面")
	if a.home || a.input.confirmTakeover || a.preview.bitmap == nil {
		t.Fatal("expected uninterrupted preview", tt.Texts())
	}
	tt.Press(440, 260)
	tt.Release(440, 260)
	check()
	click("设备与显示")
	click("取消")
	click("返回总览")
	check()
	click("近程桌面")
	click("启用键鼠")
	if !a.input.confirmTakeover {
		t.Fatal("missing confirmation", tt.Texts())
	}
	renderTest(t, tt, "takeover")
	check()
	click("继续预览")
	if a.input.confirmTakeover {
		t.Fatal("dialog still open")
	}
	check()
	click("启用键鼠")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if a.input.confirmTakeover {
		t.Fatal("escape did not cancel")
	}
	check()

	// Simulate confirmation while MCP has an outstanding gesture.
	old, err := a.input.session.Acquire("mcp")
	if err != nil {
		t.Fatal(err)
	}
	click("启用键鼠")
	if a.state().Lease != old {
		t.Fatal("prompt interrupted action")
	}
	click("停止并接管")
	if a.listener != nil || a.controlEnabled || a.ideKeys || a.input.confirmTakeover {
		t.Fatal("service not stopped")
	}
	for a.input.lease == 0 && ctx.Err() == nil {
		a.poll()
		time.Sleep(time.Millisecond)
	}
	if a.input.lease == 0 || a.state().Owner != "local" || a.input.session.Heartbeat(old) {
		t.Fatal("failed to transfer control", a.state(), tt.Texts())
	}
	select {
	case <-service.Done():
	case <-ctx.Done():
		t.Fatal("client not disconnected")
	}
}

func TestReadOnlyMCPPreview(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	a, _ := syntheticWindow(t)
	a.ocr = sampleOCR{}
	a.startService()
	service := a.listener
	if service == nil {
		t.Fatal(a.notice)
	}
	tt := ui.NewTester(a.view, 1100, 640)
	if err := tt.Click("启用键鼠"); err != nil || a.listener != service || a.input.confirmTakeover || a.input.lease == 0 {
		t.Fatal("read-only service conflicted with local control", err, tt.Texts())
	}
}

type pairableBridge struct {
	*local.Control
	result chan pairResult
}

func (b *pairableBridge) PairBLE(ctx context.Context) (string, bool, error) {
	select {
	case result := <-b.result:
		return result.port, result.existing, result.err
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

func TestBLESettings(t *testing.T) {
	a, _ := syntheticWindow(t)
	a.cfg.Port = "/dev/test"
	a.home, a.ocr = true, sampleOCR{}
	b := &pairableBridge{a.input.session.(*local.Control), make(chan pairResult, 1)}
	a.input.session = b
	tt := ui.NewTester(a.view, 1120, 720)
	click := func(s string) {
		t.Helper()
		if err := tt.Click(s); err != nil {
			t.Fatal(err, tt.Texts())
		}
		tt.Frame()
	}
	wait := func() {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for a.pairing != nil && time.Now().Before(deadline) {
			a.poll()
			time.Sleep(time.Millisecond)
		}
		if a.pairing != nil {
			t.Fatal("pairing did not finish")
		}
		tt.Frame()
	}
	click("设备与显示")
	click("通过串口配对蓝牙")
	click("取消配对")
	wait()
	if a.cfg.Port != a.draft.Port {
		t.Fatal("cancel switched port")
	}
	click("通过串口配对蓝牙")
	const port = "ble://AA:BB:CC:DD:EE:FF"
	b.result <- pairResult{port: port}
	wait()
	if !slices.Contains(tt.Texts(), "蓝牙配对成功，点击「应用并重连」切换到蓝牙") {
		t.Fatal(tt.Texts())
	}
	a.draft.Port = a.cfg.Port
	n := len(a.ports)
	tt.Frame()
	click("通过串口配对蓝牙")
	b.result <- pairResult{port: port, existing: true}
	wait()
	if len(a.ports) != n || !slices.Contains(tt.Texts(), "此设备已配对，无需重复配对。点击「应用并重连」切换到蓝牙") {
		t.Fatal(a.ports, tt.Texts())
	}
	if a.draft.Port != port || !slices.Contains(a.ports, port) || a.cfg.Port != "/dev/test" || a.input.session != b {
		t.Fatal("expected BLE draft and unchanged wired session", a.draft.Port, a.cfg.Port, a.ports)
	}
	renderTest(t, tt, "ble-settings")
	click("取消")
	if a.cfg.Port != "/dev/test" || a.input.session != b {
		t.Fatal("settings cancellation disconnected bridge")
	}
}
