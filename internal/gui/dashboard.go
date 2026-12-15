package gui

import (
	"encoding/json"
	"fmt"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"os"
	"path/filepath"
	"time"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/layout"
	"kvm-hub/internal/mcp"
	"kvm-hub/internal/vision"
)

// Launch options are session-scoped. Granting access never changes persisted settings.
type Launch struct {
	Backend              backend.Provider
	Desktop, MCP, Images bool
	Provider             vision.PerceptionProvider
	Layout               layout.Provider
}
type dashboard struct {
	detail             *mcp.Event
	reader             *regionReader
	controlEnabled     bool
	ideKeys            bool
	editKeys, enterKey bool
	past               mcp.Metrics
	home, images       bool
	ocr                vision.PerceptionProvider
	layout             layout.Provider
	gateway            *mcp.Gateway
	listener           *mcp.Listener
	previous           uint64
	history            []float32
}

func (a *app) startService() {
	if a.listener != nil {
		return
	}
	active, _ := a.cfg.Active()
	engine := vision.NewWithLayout(a.feed, active, a.ocr, a.layout)
	opts := mcp.Options{Images: a.images, CallDetails: true}
	if a.controlEnabled {
		if a.input.session == nil || !a.state().Ready || !engine.Status().Online {
			a.notice = "授权控制需要已连接的视频和 USB 键鼠桥"
			return
		}
		opts.Input = a.input.session
		opts.IDEKeys = a.ideKeys
		opts.EditKeys, opts.EnterKey = a.editKeys, a.enterKey
	}
	g := mcp.New(engine, opts)
	l, e := g.Listen(mcp.SocketPath())
	if e != nil {
		a.notice = "MCP 启动失败 · " + e.Error()
		return
	}
	a.listener = l
	a.past = mcp.Metrics{}
	a.gateway = g
	a.notice = ""
}
func (a *app) stopService() {
	if a.listener != nil {
		a.input.confirmTakeover = false
		a.listener.Close()
		a.past = a.gateway.Metrics()
		a.past.Clients = 0
		a.listener = nil
		a.gateway = nil
		a.controlEnabled = false
		a.ideKeys, a.editKeys, a.enterKey = false, false, false
	}
}
func (a *app) navigate(desktop bool) {
	a.cancelPairing()
	a.input.release()
	a.preview.clear()
	a.preview.viewport.Mode = a.cfg.Fit
	a.preview.viewport.Active, _ = a.cfg.Active()
	a.panel = false
	a.home = !desktop
	a.views = 0
	a.refresh.Store(true)
	a.display.Store(desktop)
	if a.win != nil {
		a.win.Invalidate()
	}
}
func (a *app) sampleRate(n uint64, elapsed time.Duration) {
	if n < a.previous {
		a.history = nil
	}
	if n >= a.previous {
		if len(a.history) == 48 {
			copy(a.history, a.history[1:])
			a.history = a.history[:47]
		}
		a.history = append(a.history, float32(float64(n-a.previous)/elapsed.Seconds()))
	}
	a.previous = n
}

var (
	ink    = ui.Hex("#ecf2fb")
	border = ui.Hex("#283445")
	card   = ui.Hex("#141e2c")
	base   = ui.Hex("#0b111b")
	blue   = ui.Hex("#83baff")
	faint  = ui.Hex("#8498b1")
)

func row(c *ui.Context) ui.Element { return ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10) }
func tile(c *ui.Context) ui.Element {
	return ui.Column(c).Grow(1).Padding(22).Gap(16).Radius(16).Border(1, border).Background(card)
}
func heading(c *ui.Context, s string) ui.Element {
	return ui.Text(c, s).TextColor(ink).FontWeight(650).FontSize(17).MaxLines(1)
}
func dot(c *ui.Context, color ui.Color) { ui.Box(c).Size(7, 7).Radius(4).Background(color) }
func badge(c *ui.Context, text string, on bool) {
	fg, bg := muted, ui.Hex("#233040")
	if on {
		fg = mint
		bg = ui.Hex("#123b37")
	}
	ui.Row(c).AlignItems(ui.Center).Gap(7).Background(bg).Radius(16).Padding(5, 10).Children(func() { dot(c, fg); label(c, text).TextColor(fg) })
}
func rule(c *ui.Context) { ui.Box(c).FillWidth().Height(1).Background(border) }
func stat(c *ui.Context, number int, title string, fg ui.Color) {
	ui.Column(c).Grow(1).Gap(4).Children(func() {
		ui.Text(c, fmt.Sprint(number)).FontSize(26).Bold().TextColor(fg)
		label(c, title)
	})
}
func (a *app) message(c *ui.Context) {
	if a.notice != "" {
		row(c).Padding(6, 18).Background(panel).Children(func() {
			label(c, a.notice).Grow(1).TextColor(ink)
			if ui.Button(c, "关闭提示").Clicked() {
				a.notice = ""
			}
		})
	}
}
func (a *app) overview(c *ui.Context) {
	if a.detail != nil {
		a.callView(c)
		return
	}
	if a.reader != nil {
		a.readerView(c)
		return
	}
	live := a.listener != nil
	m := a.past
	if a.gateway != nil {
		m = a.gateway.Metrics()
	}
	ui.Column(c).Fill().Background(base).Children(func() {
		row(c).Padding(15, 26).Gap(13).Background(ui.Hex("#101925")).Children(func() {
			ui.Box(c).Size(33, 33).Radius(9).Background(mint).Draw(func(p *ui.Painter, r ui.Rect) {
				p.Stroke(ui.Rect{X: r.X + 6, Y: r.Y + 7, W: 21, H: 14}, base, 3, 2)
				p.Line(r.X+11, r.Y+26, r.X+22, r.Y+26, 2, base)
				p.Line(r.X+16.5, r.Y+21, r.X+16.5, r.Y+26, 2, base)
			})
			heading(c, "KVM HUB").FontSize(18)
			label(c, "/").TextColor(faint)
			ui.Text(c, "控制台").FontSize(15).TextColor(ink)
			ui.Spacer(c)
			if ui.Button(c, "区域 OCR").Disabled(a.pairing != nil).Clicked() {
				a.reader = &regionReader{}
				a.freeze()
			}
			if ui.Button(c, "设备与显示").Disabled(a.opening != nil).Clicked() {
				if a.panel {
					a.cancelPairing()
					a.panel = false
				} else {
					a.edit()
				}
			}
			if ui.PrimaryButton(c, "近程桌面").Background(mint).TextColor(base).Clicked() {
				a.navigate(true)
			}
		})
		if a.panel {
			a.settings(c)
		}
		a.message(c)
		ui.Scroll(c).FillWidth().Grow(1).Children(func() {
			ui.Column(c).FillWidth().Padding(24, 28).Gap(18).Children(func() {
				row(c).Children(func() {
					heading(c, "服务总览").FontSize(23)
					ui.Spacer(c)
					label(c, "本机节点   /   Linux").TextColor(faint)
				})
				ui.Row(c).FillWidth().Gap(18).AlignItems(ui.Stretch).Children(func() {
					tile(c).Grow(1.16).Children(func() {
						row(c).Children(func() {
							heading(c, "MCP 服务")
							if live {
								if a.controlEnabled {
									badge(c, "允许控制", true)
								} else {
									badge(c, "运行中", true)
								}
							} else {
								badge(c, "已停止", false)
							}
							ui.Spacer(c)
							if live {
								if ui.Button(c, "停止服务").Clicked() {
									a.stopService()
								}
							} else if ui.PrimaryButton(c, "启动服务").Disabled(a.pairing != nil).Clicked() {
								a.startService()
							}
						})
						row(c).Children(func() {
							stat(c, m.Clients, "已连接客户端", mint)
							stat(c, m.Calls, "工具调用", ink)
							col := ink
							if m.Failures > 0 {
								col = red
							}
							stat(c, m.Failures, "失败", col)
						})
						rule(c)
						row(c).Children(func() {
							label(c, "本机接入").TextColor(faint)
							label(c, "stdio   /   Unix socket").TextColor(blue)
							ui.Spacer(c)
							label(c, a.ocr.Name())
						})
						row(c).Children(func() {
							label(c, "结构化观察").TextColor(ink)
							ui.Checkbox(c, &a.images, "允许截图").Disabled(live)
							ui.Checkbox(c, &a.controlEnabled, "允许键鼠").Disabled(live)
							if !a.controlEnabled {
								a.ideKeys, a.editKeys, a.enterKey = false, false, false
							}
						})
						if a.controlEnabled {
							row(c).Children(func() {
								ui.Checkbox(c, &a.ideKeys, "IDE 跳转键").Disabled(live)
								ui.Checkbox(c, &a.editKeys, "编辑键").Disabled(live)
								ui.Checkbox(c, &a.enterKey, "允许 Enter").Disabled(live)
							})
							row(c).Children(func() {
								if a.enterKey {
									label(c, "Enter 可提交命令，请确认焦点").TextColor(red)
								} else if a.editKeys {
									label(c, "编辑键包括退格、删除和 Ctrl+Z").TextColor(faint)
								} else {
									label(c, "跳转键为 Ctrl+B / Ctrl+Alt+B").TextColor(faint)
								}
								if live {
									label(c, "接管前需确认").TextColor(red)
								}
							})
						}
						row(c).Padding(9, 12).Radius(9).Background(base).Children(func() {
							ui.Text(c, "kvm-mcp -connect").TextColor(ink).FontSize(13)
							ui.Spacer(c)
							if ui.Button(c, "复制配置").Clicked() {
								path, _ := os.Executable()
								cfg := map[string]any{"mcpServers": map[string]any{"kvm-hub": map[string]any{"command": filepath.Join(filepath.Dir(path), "kvm-mcp"), "args": []string{"-connect"}}}}
								data, _ := json.MarshalIndent(cfg, "", "  ")
								mygo.Clipboard.WriteText(string(data))
								a.notice = "已复制 MCP 客户端 JSON 配置"
							}
						})
					})
					tile(c).Children(func() { a.devicesCard(c) })
				})
				a.activity(c, m)
			})
		})
	})
}
func (a *app) devicesCard(c *ui.Context) {
	s, err := a.feed.Status()
	fresh := err == nil && !s.Last.IsZero() && time.Since(s.Last) < 750*time.Millisecond
	state := a.state()
	row(c).Children(func() { heading(c, "远程 KVM"); ui.Spacer(c); badge(c, "网络服务未部署", false) })
	label(c, "当前仅支持本机采集与控制，未开放网络端口。")
	rule(c)
	row(c).Children(func() {
		label(c, "视频采集").TextColor(ink)
		label(c, a.videoNode)
		ui.Spacer(c)
		if fresh {
			badge(c, "在线", true)
		} else {
			badge(c, "等待信号", false)
		}
	})
	row(c).Children(func() {
		if fresh {
			fps, _ := s.Rates()
			ui.Text(c, fmt.Sprintf("%.1f", fps)).FontSize(25).Bold().TextColor(ink)
			label(c, "fps")
			label(c, fmt.Sprintf(" %d × %d   %s", s.Width, s.Height, s.Pixel))
			ui.Box(c).Grow(1).Height(35).Draw(a.plot)
		} else if err != nil {
			label(c, err.Error()).TextColor(red)
		} else {
			label(c, "等待第一帧")
		}
	})
	rule(c)
	row(c).Children(func() {
		label(c, "键鼠桥").TextColor(ink)
		label(c, a.cfg.Port)
		ui.Spacer(c)
		switch {
		case state.Ready:
			badge(c, "USB 就绪", true)
		case a.opening != nil:
			badge(c, "连接中", false)
		case a.cfg.Port == "off" || a.cfg.Port == "":
			badge(c, "未启用", false)
		default:
			badge(c, "未就绪", false)
		}
	})
}
func (a *app) plot(p *ui.Painter, r ui.Rect) {
	if r.W < 5 {
		return
	}
	for i := range 3 {
		y := r.Y + float32(i)*r.H/2
		p.Line(r.X, y, r.X+r.W, y, 1, border)
	}
	maxRate := float32(max(a.cfg.Video.FPS, 1)) * 1.15
	step := r.W / 47
	for k := 1; k < len(a.history); k++ {
		x := r.X + r.W - float32(len(a.history)-k)*step
		py := func(v float32) float32 { return r.Y + r.H*(1-min(1, v/maxRate)) }
		p.Line(x, py(a.history[k-1]), x+step, py(a.history[k]), 2, mint)
	}
}
func (a *app) activity(c *ui.Context, m mcp.Metrics) {
	ui.Column(c).FillWidth().Background(card).Border(1, border).Radius(16).Padding(20, 22).Gap(14).Children(func() {
		row(c).Children(func() {
			heading(c, "最近调用")
			ui.Spacer(c)
			label(c, "仅在内存保留最近 6 条")
			if len(m.Recent) > 0 && ui.Button(c, "清空记录").Clicked() {
				if a.gateway != nil {
					a.gateway.ClearRecent()
				}
				a.past.Recent = nil
			}
		})
		rule(c)
		if len(m.Recent) == 0 {
			ui.Column(c).FillWidth().AlignItems(ui.Center).Padding(24).Gap(7).Children(func() {
				ui.Text(c, "暂无工具调用").TextColor(ink).FontSize(15)
				label(c, "启动服务并连接 MCP 客户端后，可在这里查看调用结果与耗时。")
			})
			return
		}
		for _, e := range m.Recent {
			row(c).Children(func() {
				label(c, e.Time.Format("15:04:05")).Width(88)
				ui.Text(c, e.Tool).TextColor(blue).Grow(1).FontSize(14)
				label(c, fmt.Sprintf("%d ms", e.Millis)).Width(84)
				if e.OK {
					badge(c, "成功", true)
				} else {
					badge(c, "失败", false)
				}
				if ui.Button(c.Key(e.Time), "详情").Clicked() {
					a.detail = &e
				}
			})
		}
	})
}

func readOnlyText(c *ui.Context, s *string) ui.Element {
	return ui.TextArea(c, s).ReadOnly(true).Grow(1).FillWidth().FontSize(14).TextColor(ink).Background(base).Radius(9).Padding(12)
}

func (a *app) callView(c *ui.Context) {
	e := a.detail
	ui.Column(c).Fill().Background(base).Children(func() {
		bar(c).Children(func() {
			if ui.Button(c, "返回总览").Clicked() {
				a.detail = nil
			}
			heading(c, "调用详情")
			label(c, e.Tool).TextColor(blue).FontSize(15)
			ui.Spacer(c)
			label(c, e.Time.Format("15:04:05.000"))
			label(c, fmt.Sprintf("%d ms", e.Millis))
			if e.OK {
				badge(c, "成功", true)
			} else {
				badge(c, "失败", false)
			}
		})
		ui.Row(c).FillWidth().Grow(1).AlignItems(ui.Stretch).Padding(20).Gap(16).Children(func() {
			section := func(title, copyLabel string, value *string, weight float32) {
				tile(c).Grow(weight).Padding(16).Gap(12).Children(func() {
					row(c).Children(func() {
						heading(c, title)
						ui.Spacer(c)
						if ui.Button(c, copyLabel).Clicked() {
							mygo.Clipboard.WriteText(*value)
						}
					})
					readOnlyText(c, value)
				})
			}
			section("调用参数", "复制参数", &e.Arguments, 1)
			if e.OK {
				section("返回值", "复制返回值", &e.Result, 1.55)
			} else {
				section("错误信息", "复制错误", &e.Result, 1.55)
			}
		})
		label(c, "输入正文已隐藏，截图仅显示元数据。识别结果可能包含敏感内容。").Padding(0, 20, 16)
	})
}
