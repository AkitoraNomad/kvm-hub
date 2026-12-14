package gui

import (
	"context"
	"flag"
	"image"
	"image/png"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"kvm-hub/internal/capture"
	"kvm-hub/internal/mcp"
	"kvm-hub/internal/ocr"
	"kvm-hub/internal/settings"
	"kvm-hub/internal/vision"
)

type sampleOCR struct{}

func (sampleOCR) Name() string { return "Test OCR" }
func (sampleOCR) Recognize(_ context.Context, _ *image.Gray, r image.Rectangle) ([]vision.Element, error) {
	var result []vision.Element
	for _, el := range []vision.Element{
		{Bounds: vision.Box{42, 48, 118, 65}, Text: "Open Project", Confidence: .95},
		{Bounds: vision.Box{42, 80, 160, 97}, Text: "设备管理", Confidence: .5},
	} {
		if el.Bounds.Rect().In(r) {
			result = append(result, el)
		}
	}
	return result, nil
}

func renderTest(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	if os.Getenv("KVM_TEST_UI") == "" {
		return
	}
	f, err := os.CreateTemp("", name+"-*.png")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	t.Log(f.Name())
	if err := png.Encode(f, tt.Image()); err != nil {
		t.Fatal(err)
	}
}

func TestCallView(t *testing.T) {
	a := app{theme: ui.DarkTheme(), feed: &capture.Feed{}, cfg: settings.Base()}
	a.home = true
	a.ocr = sampleOCR{}
	a.past = mcp.Metrics{Calls: 1, Recent: []mcp.Event{{
		Time: time.Now(), Tool: "kvm_observe", OK: true, Millis: 72,
		Arguments: `{
  "roi": [240, 128, 800, 640]
}`,
		Result: `{
  "frame_id": "demo-frame.1",
  "elements": [
    {
      "text": "设备管理",
      "confidence": 0.94
    }
  ]
}`,
	}}}
	tt := ui.NewTester(a.view, 1100, 760)
	renderTest(t, tt, "activity")
	if err := tt.Click("详情"); err != nil || a.detail == nil {
		t.Fatal(err, tt.Texts())
	}
	renderTest(t, tt, "detail")
	if !slices.Contains(tt.Texts(), "复制返回值") {
		t.Fatal(tt.Texts())
	}
	if err := tt.Click("返回总览"); err != nil || a.detail != nil {
		t.Fatal(err, tt.Texts())
	}
	if err := tt.Click("清空记录"); err != nil || len(a.past.Recent) != 0 {
		t.Fatal(err, tt.Texts())
	}
}

func TestRegionView(t *testing.T) {
	a := app{theme: ui.DarkTheme(), feed: &capture.Feed{Open: func(capture.Config) (capture.Source, error) { return synthetic{}, nil }}, cfg: settings.Base()}
	a.home = true
	a.ocr = sampleOCR{}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ready := make(chan struct{}, 1)
	go a.feed.Run(ctx, a.cfg.Video, true, func() {
		select {
		case ready <- struct{}{}:
		default:
		}
	})
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-ready:
	}
	tt := ui.NewTester(a.view, 880, 480)
	if err := tt.Click("区域 OCR"); err != nil || a.reader == nil || a.reader.bitmap == nil {
		t.Fatal(err, tt.Texts())
	}
	r := a.reader
	if r.viewport.W < 100 || r.viewport.H < 100 {
		t.Fatal(r.viewport)
	}
	renderTest(t, tt, "reader")
	// Drive the real widget, including reverse drag and local coordinate mapping.
	tt.Press(411, 240)
	tt.Move(60, 115)
	tt.Release(60, 115)
	if r.roi.Empty() {
		t.Fatal("missing selection", r.viewport, tt.Texts())
	}
	for r.pending != nil && ctx.Err() == nil {
		time.Sleep(time.Millisecond)
		tt.Frame()
	}
	if r.text != "Open Project\n设备管理" {
		t.Fatal(r.roi, r.text, r.problem, tt.Texts())
	}
	renderTest(t, tt, "ocr-result")
	tt.ClickAt(135, 180)
	if r.text != "Open Project" {
		t.Fatal("single element", r.text, r.roi)
	}
	if err := tt.Click("全部结果"); err != nil || r.selected != "" {
		t.Fatal(err, r.selected)
	}
	if err := tt.Click("更新画面"); err != nil || !r.roi.Empty() || r.text != "" {
		t.Fatal(err, r.roi, r.text)
	}
	if err := tt.Click("识别全图"); err != nil || r.roi != r.viewport.Active {
		t.Fatal(err, r.roi)
	}
	if err := tt.Click("返回总览"); err != nil || a.reader != nil {
		t.Fatal(err, tt.Texts())
	}
}

func TestReaderPoint(t *testing.T) {
	r := regionReader{}
	r.viewport.Frame = image.Pt(1920, 1080)
	r.viewport.Active = image.Rect(120, 20, 1800, 1040)
	r.viewport.W, r.viewport.H, r.viewport.Scale = 960, 640, 2
	if p, ok := r.point(480, 320); !ok || p != image.Pt(960, 540) {
		t.Fatal(p, ok)
	}
	if p, ok := r.point(20, 0); ok || p != r.viewport.Active.Min {
		t.Fatal(p, ok)
	}
	if p, ok := r.point(1000, 650); ok || p != image.Pt(1799, 1039) {
		t.Fatal(p, ok)
	}
}

// Optional end-to-end check using the synthetic fixture from bench_vision.
func TestRegionModel(t *testing.T) {
	path := os.Getenv("KVM_TEST_OCR_IMAGE")
	if path == "" {
		t.Skip("requires synthetic bench_vision image and OCR models")
	}
	flags := flag.NewFlagSet("region-test", flag.ContinueOnError)
	cfg := ocr.Flags(flags)
	if os.Getenv("KVM_OCR_MODELS") == "" {
		t.Setenv("KVM_OCR_MODELS", "../../.cache/ocr")
	}
	base, closeBase := cfg.Open()
	defer closeBase()
	provider, closeProvider := cfg.OpenGUI(base)
	defer closeProvider()
	a := app{theme: ui.DarkTheme(), cfg: settings.Base()}
	a.home = true
	a.ocr = provider
	source, err := vision.OpenImage(path, a.ocr)
	if err != nil {
		t.Fatal(err)
	}
	prior, err := source.Read(t.Context(), nil, "diff")
	if err != nil {
		t.Fatal(err)
	}
	engine, img, err := source.Freeze()
	if err != nil {
		t.Fatal(err)
	}
	r := &regionReader{engine: engine, bitmap: ui.NewBitmap(img)}
	r.viewport.Frame = img.Bounds().Size()
	r.viewport.Active = img.Bounds()
	a.reader = r
	defer a.closeReader()
	tt := ui.NewTester(a.view, 1280, 800)
	if err := tt.Click("识别全图"); err != nil {
		t.Fatal(err)
	}
	end := time.Now().Add(20 * time.Second)
	for r.pending != nil && time.Now().Before(end) {
		time.Sleep(time.Millisecond * 20)
		tt.Frame()
	}
	if provider.Name() != "PP-OCRv5" {
		t.Fatal("unexpected interactive backend", provider.Name())
	}
	if !strings.Contains(r.text, "设备设置") || !strings.Contains(r.text, "README.md") {
		t.Fatal("unexpected recognition", r.problem, r.text)
	}
	renderTest(t, tt, "reader-model")
	tt.Press(20, 132)
	tt.Move(280, 257)
	tt.Release(280, 257)
	for r.pending != nil && time.Now().Before(end) {
		time.Sleep(20 * time.Millisecond)
		tt.Frame()
	}
	if len(r.result.Elements) != 4 || !strings.Contains(r.text, "项目管理") || strings.Contains(r.text, "Terminal") {
		t.Fatal("unexpected region", r.roi, r.problem, r.text)
	}
	t.Logf("selected %v, %d lines, %d ms", r.roi, len(r.result.Elements), r.result.OCRMillis)
	renderTest(t, tt, "reader-crop")
	if _, _, err := source.Claim(prior.ID); err != nil {
		t.Fatal("local GUI superseded source observation", err)
	}
	if _, _, err := source.Claim(r.result.ID); err == nil {
		t.Fatal("GUI authorized source input")
	}
}

func TestIDEConsent(t *testing.T) {
	a := app{theme: ui.DarkTheme(), feed: &capture.Feed{}, cfg: settings.Base()}
	a.home = true
	a.ocr = sampleOCR{}
	tt := ui.NewTester(a.view, 1120, 640)
	if err := tt.Click("允许键鼠"); err != nil || !a.controlEnabled || a.ideKeys {
		t.Fatal(err, tt.Texts())
	}
	tt.Frame()
	if err := tt.Click("IDE 跳转键"); err != nil || !a.ideKeys {
		t.Fatal(err, tt.Texts())
	}
	if err := tt.Click("允许键鼠"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.controlEnabled || a.ideKeys {
		t.Fatal("IDE shortcuts remained enabled")
	}
}
