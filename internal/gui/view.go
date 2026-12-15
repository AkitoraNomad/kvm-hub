package gui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/wayland"
)

var (
	panel = ui.Hex("#151b25")
	muted = ui.Hex("#a5b1c2")
	mint  = ui.Hex("#57e5bf")
	red   = ui.Hex("#ff897f")
)

func label(c *ui.Context, text string) ui.Element {
	return ui.Text(c, text).FontSize(12).TextColor(muted).MaxLines(1)
}

func bar(c *ui.Context) ui.Element {
	return ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Padding(10, 16).Background(panel)
}

func (a *app) view(c *ui.Context) {
	c.SetTheme(a.theme)
	if a.home {
		a.overview(c)
		return
	}
	s, err := a.feed.Status()
	if err != nil && a.preview.bitmap != nil {
		a.preview.clear()
		a.views = 0
		a.preview.viewport.Active, _ = a.cfg.Active()
		a.preview.viewport.Mode = a.cfg.Fit
	}
	if c.WindowHidden() || err != nil {
		a.input.release()
	} else {
		a.image()
	}
	online := err == nil && !s.Last.IsZero() && time.Since(s.Last) < 500*time.Millisecond && a.preview.format.Width > 0
	a.preview.native = nil
	if online && !a.panel && !a.cfg.MyGoOnly && !c.WindowHidden() {
		a.preview.native = a.native
	} else {
		a.preview.detach()
	}
	if !online {
		a.input.release()
	}
	st := a.state()
	control := a.input.lease != 0
	ui.Column(c).Fill().Background(ui.Hex("#090c11")).Children(func() {
		bar(c).Children(func() {
			if !a.timed && ui.Button(c, "返回总览").Clicked() {
				a.navigate(false)
				return
			}
			if online {
				label(c, fmt.Sprintf("%dx%d   %s   /   %s   BT.%s", s.Width, s.Height, s.Pixel, a.preview.backend(), s.Matrix))
			} else {
				label(c, "等待视频")
			}
			ui.Spacer(c)
			if ui.Button(c, "设备与显示").Disabled(a.timed || a.opening != nil).Clicked() {
				if a.panel {
					a.cancelPairing()
					a.panel = false
				} else {
					a.edit()
				}
			}
			if online {
				p := &a.preview
				if ui.Button(c, "1:1").Selected(p.viewport.Mode == "1:1").KeepFocus().Tooltip("原像素预览，窗口较小时会裁切。再次点击恢复缩放").Clicked() {
					if p.viewport.Mode == "1:1" {
						p.viewport.Mode = a.cfg.Fit
						if p.viewport.Mode == "1:1" {
							p.viewport.Mode = "fit"
						}
					} else {
						p.viewport.Mode = "1:1"
					}
				}
				if p.mode == "packed" && ui.Button(c, "锐化").Selected(p.sharpen).KeepFocus().Tooltip("仅增强预览文字边缘，不影响截图和 OCR").Clicked() {
					p.sharpen = !p.sharpen
					if p.layer != nil {
						p.present()
					}
				}
			}
			if ui.Button(c, "校准").Selected(a.preview.grid).Disabled(!online).KeepFocus().Clicked() {
				a.preview.grid = !a.preview.grid
			}
			if ui.Button(c, "截图").Disabled(!online || a.saving != nil).KeepFocus().Clicked() {
				a.snapshot()
			}
			if control {
				if ui.Button(c, "释放控制   F10").Background(ui.Hex("#9e3635")).KeepFocus().Clicked() {
					a.input.release()
				}
			} else if !a.input.takeoverUntil.IsZero() {
				label(c, "等待键鼠释放…").TextColor(blue)
			} else if ui.PrimaryButton(c, "启用键鼠").Disabled(a.panel || !st.Ready || !online).Clicked() {
				if a.listener != nil && a.controlEnabled {
					a.input.confirmTakeover = true
				} else {
					a.acquireLocal()
				}
			}
		})
		if a.panel {
			a.settings(c)
		}
		if a.input.lease != 0 {
			bar(c).Children(func() {
				ui.Text(c, "正在控制").TextColor(mint).Bold()
				for _, k := range []struct{ label, cmd string }{{"Ctrl Alt Del", "CTRL ALT DELETE"}, {"Alt Tab", "ALT TAB"}, {"Super", "GUI"}, {"Alt F4", "ALT F4"}, {"PrtSc", "PRINTSCREEN"}, {"F10", "F10"}} {
					if ui.Button(c, k.label).KeepFocus().Clicked() {
						a.input.check(a.input.session.Chord(a.input.lease, k.cmd))
					}
				}
				ui.Spacer(c)
				switch a.input.lockState() {
				case wayland.Active:
					label(c, "快捷键已锁定 · F10 释放").TextColor(mint)
				case wayland.Pending:
					label(c, "等待桌面确认 · 快捷键尚未锁定")
				default:
					label(c, "快捷键未锁定 · 可用工具栏")
				}
			})
		}
		screen := ui.Box(c.Key("viewport")).FillWidth().Grow(1).Clip().Background(ui.Hex("#05070a"))
		if online {
			screen = screen.Focusable().InputMethod(false).FocusRing(false)
			if a.input.lease != 0 {
				screen = screen.Focus().Cursor(ui.CursorCrosshair)
			}
			screen.HandleInput(func(ev ui.InputEvent) bool {
				stats, e := a.feed.Status()
				if e != nil || time.Since(stats.Last) > 500*time.Millisecond {
					a.input.release()
					return false
				}
				return a.input.handle(ev, a.preview.viewport)
			}).Draw(a.preview.draw)
		} else {
			screen.Center().Children(func() {
				msg := "正在连接 " + a.videoNode
				if err != nil {
					msg = err.Error() + "  ·  正在重试"
				}
				ui.Text(c, msg).TextColor(muted)
			})
		}
		a.message(c)
		bar(c).Children(func() {
			color := muted
			name := "仅预览"
			switch {
			case a.opening != nil:
				name = "键鼠桥连接中"
			case st.Err != nil:
				name = st.Err.Error()
				color = red
			case st.Ready:
				color = mint
				name = fmt.Sprintf("USB %d   MOD %d   KEY %d   BTN %d", st.Status.USB, st.Status.Mods, st.Status.Keys, st.Status.Buttons)
			}
			ui.Box(c).Size(8, 8).Radius(4).Background(color)
			label(c, name).TextColor(color)
			if a.listener != nil {
				if a.controlEnabled {
					label(c, "MCP 可控制 · 本地仅预览").TextColor(blue)
				} else {
					label(c, "MCP 只读").TextColor(blue)
				}
			}
			ui.Spacer(c)
			label(c, a.metrics)
		})
	})
	if a.input.confirmTakeover {
		// Wayland's video subsurface otherwise sits above MyGo dialogs.
		a.preview.native = nil
		a.preview.detach()
		choice := ui.AlertDialogWith(c, &a.input.confirmTakeover, "停止 MCP 服务并接管键鼠？",
			"接管会取消进行中的操作并断开客户端。继续预览可保持 MCP 服务运行。",
			ui.AlertButton{Label: "继续预览"}, ui.AlertButton{Label: "停止并接管", Destructive: true})
		if choice == 1 && a.listener != nil && a.controlEnabled && online && st.Ready {
			a.takeOver()
		}
	}
}

func (a *app) settings(c *ui.Context) {
	d := &a.draft
	bar(c).Wrap().Children(func() {
		label(c, "视频")
		changed := ui.Select(c, &d.Video.Device, a.devices).Width(146).Changed()
		formats := a.formats[d.Video.Device]
		if len(formats) == 0 {
			formats = []string{"YUYV", "MJPG"}
		}
		if !slices.Contains(formats, d.Video.Format) {
			d.Video.Format = formats[0]
			changed = true
		}
		if ui.Select(c, &d.Video.Format, formats).Width(92).Changed() || changed {
			a.modes = a.driver.Modes(a.videoPath(d.Video.Device), d.Video.Format)
		}
		var sizes, rates []string
		for _, m := range a.modes {
			sizes = append(sizes, m.Size)
		}
		if len(sizes) == 0 {
			sizes = []string{a.size}
		} else if !slices.Contains(sizes, a.size) {
			a.size = sizes[0]
		}
		ui.Select(c, &a.size, sizes).Width(132)
		for _, m := range a.modes {
			if m.Size == a.size {
				rates = m.Rates
				break
			}
		}
		if len(rates) == 0 {
			rates = []string{"60", "50", "30", "20", "10"}
		}
		if !slices.Contains(rates, a.rate) {
			a.rate = rates[0]
		}
		label(c, "采集 fps")
		ui.Select(c, &a.rate, rates).Width(78).Tooltip("本机 MS2131 在 1080p30 下文字更清晰，50/60 fps 动作更流畅")
	})
	bar(c).Wrap().Children(func() {
		label(c, "键鼠连接")
		ui.Select(c, &d.Port, a.ports).Width(240).Disabled(a.pairing != nil)
		pairer, ok := a.input.session.(backend.BLEPairer)
		switch {
		case a.pairing != nil:
			label(c, "蓝牙配对中 · 请保持串口连接").TextColor(blue)
			if ui.Button(c, "取消配对").Clicked() {
				a.cancelPairing()
			}
		case strings.HasPrefix(d.Port, "ble://"):
			label(c, "蓝牙 LE · 目标侧 USB HID").TextColor(mint)
		default:
			canPair := ok && d.Port == a.cfg.Port && d.Port != "" && d.Port != "off" && !(a.listener != nil && a.controlEnabled)
			if ui.Button(c, "通过串口配对蓝牙").Disabled(!canPair).Clicked() {
				a.pairBLE(pairer)
			}
			if !canPair {
				label(c, "请先连接串口并停止 MCP 键鼠控制")
			}
		}
	})
	bar(c).Wrap().Children(func() {
		label(c, "渲染")
		ui.Select(c, &d.Render, []string{"packed", "nv12", "rgba"}).Width(100)
		ui.Select(c, &d.Fit, []string{"fit", "fill", "1:1"}).Width(82)
		label(c, "矩阵")
		ui.Select(c, &d.Video.Matrix, []string{"auto", "601", "709"}).Width(86)
		label(c, "范围")
		ui.Select(c, &d.Video.Range, []string{"auto", "limited", "full"}).Width(95)
		label(c, "预览上限 (0 不限)")
		ui.Select(c, &a.limit, []string{"0", "60", "50", "30", "24", "15"}).Width(74)
		ui.Checkbox(c, &d.Continuous, "连续更新")
		ui.Checkbox(c, &d.MyGoOnly, "仅 MyGo 渲染")
	})
	bar(c).Wrap().Children(func() {
		label(c, "有效区域")
		ui.TextInput(c, &d.Area).Placeholder("x,y,宽,高  ·  留空使用全帧").Width(250)
		if ui.Button(c, "重置").Clicked() {
			d.Area = ""
		}
		ui.Spacer(c)
		if ui.Button(c, "刷新设备").Disabled(a.pairing != nil).Clicked() {
			a.edit()
		}
		if ui.Button(c, "取消").Clicked() {
			a.cancelPairing()
			a.panel = false
		}
		if a.listener != nil && a.controlEnabled {
			label(c, "重连将停止 MCP 控制").TextColor(red)
		}
		if ui.PrimaryButton(c, "应用并重连").Disabled(a.pairing != nil).Clicked() {
			a.apply()
		}
	})
}
