package gui

import (
	"fmt"
	"github.com/egoist/mygo/ui"
	"time"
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
	s, err := a.feed.Status()
	if c.WindowHidden() || err != nil {
		a.input.release()
	} else {
		a.image()
	}
	online := err == nil && !s.Last.IsZero() && time.Since(s.Last) < 500*time.Millisecond && a.preview.format.Width > 0
	if !online {
		a.input.release()
	}
	st := a.state()
	control := a.input.lease != 0
	ui.Column(c).Fill().Background(ui.Hex("#090c11")).Children(func() {
		bar(c).Children(func() {
			ui.Text(c, "KVM HUB").Bold().FontSize(15).TextColor(mint)
			if online {
				label(c, fmt.Sprintf("%dx%d   %s   /   %s   BT.%s", s.Width, s.Height, s.Pixel, a.preview.mode, s.Matrix))
			} else {
				label(c, "等待视频")
			}
			ui.Spacer(c)
			if ui.Button(c, "设备与显示").Disabled(a.opening != nil).Clicked() {
				if a.panel {
					a.panel = false
				} else {
					a.edit()
				}
			}
			if ui.Button(c, "截图").Disabled(!online).KeepFocus().Clicked() {
				a.snapshot()
			}
			if control {
				if ui.Button(c, "释放控制   F10").Background(ui.Hex("#9e3635")).KeepFocus().Clicked() {
					a.input.release()
				}
			} else if ui.PrimaryButton(c, "启用键鼠").Disabled(a.panel || !st.Ready || !online).Clicked() {
				id, e := a.input.session.Acquire("local")
				if e != nil {
					a.notice = e.Error()
				} else {
					a.input.lease = id
					a.notice = ""
				}
			}
		})
		if a.panel {
			a.settings(c)
		}
		if a.input.lease != 0 {
			bar(c).Children(func() {
				ui.Text(c, "正在控制").TextColor(mint).Bold()
				for _, k := range []struct{ label, cmd string }{{"Ctrl Alt Del", "KEY CTRL ALT DELETE"}, {"Alt Tab", "KEY ALT TAB"}, {"Super", "KEY GUI"}, {"Alt F4", "KEY ALT F4"}, {"PrtSc", "KEY PRINTSCREEN"}, {"F10", "KEY F10"}} {
					if ui.Button(c, k.label).KeepFocus().Clicked() {
						a.input.send(k.cmd)
					}
				}
				ui.Spacer(c)
				label(c, "失焦自动释放")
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
				msg := "正在连接 " + a.cfg.Video.Device
				if err != nil {
					msg = err.Error() + "  ·  正在重试"
				}
				ui.Text(c, msg).TextColor(muted)
			})
		}
		if a.notice != "" {
			ui.Row(c).FillWidth().Padding(6, 16).Children(func() {
				label(c, a.notice).Grow(1)
				if ui.Button(c, "关闭提示").Clicked() {
					a.notice = ""
				}
			})
		}
		bar(c).Children(func() {
			color := muted
			name := "仅预览"
			switch {
			case a.opening != nil:
				name = "串口连接中"
			case st.Err != nil:
				name = st.Err.Error()
				color = red
			case st.Ready:
				color = mint
				name = fmt.Sprintf("USB %d   MOD %d   KEY %d   BTN %d", st.Status.USB, st.Status.Mods, st.Status.Keys, st.Status.Buttons)
			}
			ui.Box(c).Size(8, 8).Radius(4).Background(color)
			label(c, name).TextColor(color)
			ui.Spacer(c)
			label(c, a.metrics)
		})
	})
}
func (a *app) settings(c *ui.Context) {
	d := &a.draft
	bar(c).Wrap().Children(func() {
		label(c, "视频")
		ui.Select(c, &d.Video.Device, a.devices).Width(146)
		ui.Select(c, &a.size, []string{"1920x1080", "1600x1200", "1360x768", "1280x720", "640x480"}).Width(124)
		ui.Select(c, &a.rate, []string{"60", "50", "30", "20", "10"}).Width(78)
		ui.Select(c, &d.Video.Format, []string{"YUYV", "MJPG"}).Width(92)
		label(c, "串口")
		ui.Select(c, &d.Port, a.ports).Width(180)
	})
	bar(c).Wrap().Children(func() {
		label(c, "渲染")
		ui.Select(c, &d.Render, []string{"packed", "nv12", "rgba"}).Width(100)
		ui.Select(c, &d.Fit, []string{"fit", "fill", "1:1"}).Width(82)
		label(c, "矩阵")
		ui.Select(c, &d.Video.Matrix, []string{"auto", "601", "709"}).Width(86)
		label(c, "范围")
		ui.Select(c, &d.Video.Range, []string{"auto", "limited", "full"}).Width(95)
		ui.Checkbox(c, &d.Continuous, "连续更新")
	})
	bar(c).Wrap().Children(func() {
		label(c, "有效区域")
		ui.TextInput(c, &d.Area).Placeholder("x,y,宽,高  ·  留空使用全帧").Width(250)
		if ui.Button(c, "重置").Clicked() {
			d.Area = ""
		}
		ui.Spacer(c)
		if ui.Button(c, "刷新设备").Clicked() {
			a.edit()
		}
		if ui.Button(c, "取消").Clicked() {
			a.panel = false
		}
		if ui.PrimaryButton(c, "应用并重连").Clicked() {
			a.apply()
		}
	})
}
