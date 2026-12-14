package gui

import (
	"context"
	"fmt"
	"image"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"kvm-hub/internal/kvm"
	"kvm-hub/internal/vision"
)

// All reader state belongs to the UI thread. Each job has its own buffered
// reply channel, so discarding a view cannot publish a late result into it.
type regionReader struct {
	engine        *vision.Engine
	bitmap        *ui.Bitmap
	viewport      kvm.Viewport
	anchor        image.Point
	drag          image.Rectangle
	dragging      bool
	roi           image.Rectangle
	block         bool
	cancel        context.CancelFunc
	pending       <-chan readResult
	result        vision.Observation
	text, problem string
	selected      string
	confidence    float64
}
type readResult struct {
	o   vision.Observation
	err error
}

func (a *app) closeReader() {
	if a.reader != nil {
		a.reader.clear()
		a.reader = nil
	}
}

func (a *app) regionProvider() vision.PerceptionProvider {
	if a.regionOCR != nil {
		return a.regionOCR
	}
	return a.ocr
}

func (a *app) freeze() {
	r := a.reader
	r.clear()
	*r = regionReader{block: r.block}
	active, err := a.cfg.Active()
	if err != nil {
		r.problem = err.Error()
		return
	}
	engine, img, err := vision.New(a.feed, active, a.regionProvider()).Freeze()
	if err != nil {
		r.problem = "无法获取画面，请检查视频采集设备。"
		return
	}
	r.engine = engine
	r.bitmap = ui.NewBitmap(img)
	if active.Empty() {
		active = img.Bounds()
	}
	r.viewport = kvm.Viewport{Frame: img.Bounds().Size(), Active: active, Mode: "fit"}
}

func (r *regionReader) clear() {
	if r.cancel != nil {
		r.cancel()
	}
	r.cancel = nil
	r.pending = nil
	r.dragging = false
	r.roi = image.Rectangle{}
	r.result = vision.Observation{}
	r.text, r.problem, r.selected = "", "", ""
}

func (r *regionReader) recognize(area image.Rectangle) {
	if r.engine == nil || area.Empty() || !area.In(r.viewport.Active) {
		return
	}
	r.clear()
	r.roi = area
	mode := ""
	if r.block {
		mode = "block"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	ch := make(chan readResult, 1)
	r.pending, r.cancel = ch, cancel
	go func(engine *vision.Engine) {
		defer cancel()
		o, err := engine.Read(ctx, []int{area.Min.X, area.Min.Y, area.Max.X, area.Max.Y}, mode)
		ch <- readResult{o, err}
	}(r.engine)
}

func (r *regionReader) poll() {
	select {
	case res := <-r.pending:
		r.pending = nil
		r.cancel = nil
		if res.err != nil {
			r.problem = res.err.Error()
			return
		}
		r.result = res.o
		r.showText("")
	default:
	}
}
func (r *regionReader) showText(id string) {
	r.selected = id
	var lines []string
	for _, el := range r.result.Elements {
		if id == "" || el.ID == id {
			lines = append(lines, el.Text)
			r.confidence = el.Confidence
		}
	}
	r.text = strings.Join(lines, "\n")
}

// Pointer coordinates and the fitted canvas are both in local DIPs.
// Clamp the end of an outside drag, but never start a selection in padding.
func (r *regionReader) point(x, y float32) (image.Point, bool) {
	v := r.viewport
	l, t, w, h := v.Rect()
	if w <= 0 || h <= 0 {
		return image.Point{}, false
	}
	fx, fy := (x-l)*float32(v.Frame.X)/w, (y-t)*float32(v.Frame.Y)/h
	a := v.Active
	inside := fx >= float32(a.Min.X) && fx < float32(a.Max.X) && fy >= float32(a.Min.Y) && fy < float32(a.Max.Y)
	return image.Pt(min(max(int(fx), a.Min.X), a.Max.X-1), min(max(int(fy), a.Min.Y), a.Max.Y-1)), inside
}

func (r *regionReader) handle(ev ui.InputEvent) bool {
	if ev.Canceled {
		r.dragging = false
		return true
	}
	if r.pending != nil || r.bitmap == nil {
		return false
	}
	p, inside := r.point(ev.X, ev.Y)
	switch ev.Kind {
	case ui.InputPointerDown:
		if ev.Button != 0 || !inside {
			return false
		}
		r.anchor = p
		r.dragging = true
		r.drag = image.Rectangle{}
	case ui.InputPointerMove, ui.InputPointerUp:
		if !r.dragging {
			return false
		}
		area := image.Rect(r.anchor.X, r.anchor.Y, p.X, p.Y)
		area.Max = area.Max.Add(image.Pt(1, 1))
		r.drag = area
		if ev.Kind == ui.InputPointerUp {
			r.dragging = false
			if area.Dx() >= 4 && area.Dy() >= 4 {
				r.recognize(area)
			} else if inside {
				for _, el := range r.result.Elements {
					if p.In(el.Bounds.Rect()) {
						r.showText(el.ID)
						break
					}
				}
			}
		}
	default:
		return false
	}
	return true
}

func (r *regionReader) draw(p *ui.Painter, canvas ui.Rect) {
	v := &r.viewport
	v.W, v.H = canvas.W, canvas.H
	l, t, w, h := v.Rect()
	frame := ui.Rect{X: canvas.X + l, Y: canvas.Y + t, W: w, H: h}
	p.Image(r.bitmap, frame, ui.Contain)
	project := func(b image.Rectangle) ui.Rect {
		sx, sy := w/float32(v.Frame.X), h/float32(v.Frame.Y)
		return ui.Rect{X: frame.X + float32(b.Min.X)*sx, Y: frame.Y + float32(b.Min.Y)*sy, W: float32(b.Dx()) * sx, H: float32(b.Dy()) * sy}
	}
	area := r.roi
	if r.dragging {
		area = r.drag
	}
	if area.Empty() {
		area = v.Active
	}
	a := project(area)
	shade := ui.RGBA(4, 9, 16, .61)
	p.Fill(ui.Rect{X: frame.X, Y: frame.Y, W: w, H: a.Y - frame.Y}, shade, 0)
	p.Fill(ui.Rect{X: frame.X, Y: a.Y + a.H, W: w, H: max(0, frame.Y+h-a.Y-a.H)}, shade, 0)
	p.Fill(ui.Rect{X: frame.X, Y: a.Y, W: a.X - frame.X, H: a.H}, shade, 0)
	p.Fill(ui.Rect{X: a.X + a.W, Y: a.Y, W: max(0, frame.X+w-a.X-a.W), H: a.H}, shade, 0)
	if r.dragging || !r.roi.Empty() {
		p.Stroke(a, mint, 1, 2)
	}
	if !r.dragging {
		for _, el := range r.result.Elements {
			b := project(el.Bounds.Rect())
			color := blue
			if el.Confidence < .6 {
				color = ui.Hex("#f5c16d")
			}
			if r.selected == el.ID {
				color = mint
				p.Fill(b, color.Alpha(.22), 1)
			}
			p.Stroke(b, color, 1, 1)
		}
	}
}

func (a *app) readerView(c *ui.Context) {
	r := a.reader
	r.poll()
	busy := r.pending != nil
	ready := r.bitmap != nil
	ui.Column(c).Fill().Background(base).Children(func() {
		bar(c).Children(func() {
			if ui.Button(c, "返回总览").Clicked() {
				a.closeReader()
				return
			}
			heading(c, "区域 OCR")
			if ready {
				badge(c, "画面已定格", true)
				label(c, fmt.Sprintf("%d × %d", r.viewport.Frame.X, r.viewport.Frame.Y))
			}
			ui.Spacer(c)
			if ui.Button(c, "更新画面").Clicked() {
				a.freeze()
				return
			}
			if ui.PrimaryButton(c, "识别全图").Disabled(!ready || busy).Clicked() {
				r.recognize(r.viewport.Active)
			}
		})
		ui.Row(c).FillWidth().Grow(1).Padding(16).Gap(14).AlignItems(ui.Stretch).Children(func() {
			ui.Column(c).Grow(1).Gap(12).Children(func() {
				screen := ui.Box(c.Key("region-canvas")).Grow(1).FillWidth().Background(ui.Hex("#05090f")).Clip().Radius(10)
				if ready && r.bitmap != nil {
					if !busy {
						screen = screen.Cursor(ui.CursorCrosshair)
					}
					screen.HandleInput(r.handle).Draw(r.draw)
				} else {
					screen.Center().Children(func() { label(c, "暂无视频画面，连接设备后点击「更新画面」") })
				}
				label(c, "拖选后自动识别，点击文字框可单独提取。黄色框表示置信度较低。")
				row(c).Children(func() {
					area := r.roi
					if r.dragging {
						area = r.drag
					}
					if !area.Empty() {
						label(c, fmt.Sprintf("选区  (%d, %d)    %d × %d", area.Min.X, area.Min.Y, area.Dx(), area.Dy())).TextColor(mint)
					}
					ui.Spacer(c)
					if ui.Button(c, "清除选区").Disabled(r.roi.Empty()).Clicked() {
						r.clear()
					}
				})
			})
			ui.Column(c).Width(308).Background(card).Border(1, border).Radius(12).Gap(12).Padding(16).Children(func() {
				row(c).Children(func() {
					heading(c, "识别结果")
					ui.Spacer(c)
					if ui.Button(c, "复制文本").Disabled(r.text == "").Clicked() {
						mygo.Clipboard.WriteText(r.text)
					}
				})
				row(c).Children(func() {
					ui.Checkbox(c, &r.block, "密集文本").Disabled(busy)
					ui.Spacer(c)
					if ui.Button(c, "重新识别").Disabled(busy || r.roi.Empty()).Clicked() {
						r.engine.Forget()
						r.recognize(r.roi)
					}
				})
				if r.problem != "" {
					ui.Text(c, r.problem).FillWidth().TextColor(red).FontSize(13)
				}
				msg := "拖选画面或识别全图"
				switch {
				case r.pending != nil:
					msg = "正在识别…"
				case r.selected != "":
					msg = fmt.Sprintf("置信度  %.0f%%", 100*r.confidence)
				case len(r.result.Elements) > 0:
					msg = fmt.Sprintf("%d 个文字框  ·  %d ms", len(r.result.Elements), r.result.OCRMillis)
					if r.result.Cached {
						msg = fmt.Sprintf("%d 个文字框  ·  缓存", len(r.result.Elements))
					}
				case r.result.ID != "":
					msg = "未识别到文字，请调整选区"
				}
				row(c).Children(func() {
					label(c, msg).TextColor(blue)
					ui.Spacer(c)
					if r.selected != "" && ui.Button(c, "全部结果").Clicked() {
						r.showText("")
					}
				})
				if r.result.Truncated {
					label(c, "结果已截断，请缩小选区。").TextColor(red)
				}
				readOnlyText(c, &r.text)
				label(c, a.regionProvider().Name()).TextColor(faint)
			})
		})
	})
}
