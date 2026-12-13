package gui

import (
	"fmt"
	"github.com/egoist/mygo/ui"
	"kvm-hub/internal/kvm"
)

type input struct {
	session    *kvm.Session
	lease      kvm.Lease
	x, y       int
	positioned bool
	dx, dy     float32
	buttons    [3]bool
}

func (i *input) release() {
	if i.session != nil && i.lease != 0 {
		i.session.Release()
	}
	*i = input{session: i.session}
}
func (i *input) send(commands ...string) {
	if i.lease != 0 {
		if err := i.session.Send(i.lease, commands...); err != nil {
			i.release()
		}
	}
}
func (i *input) handle(ev ui.InputEvent, v kvm.Viewport) bool {
	if i.lease == 0 {
		return false
	}
	if ev.Canceled {
		i.release()
		return true
	}
	switch ev.Kind {
	case ui.InputKeyDown, ui.InputKeyUp:
		if ev.Code == ui.CodeF10 || ev.Key == ui.KeyF10 {
			i.release()
			return true
		}
		if ev.Repeat {
			return true
		}
		down := ev.Kind == ui.InputKeyDown
		if ev.Key == ui.KeyBack || ev.Key == ui.KeyForward {
			if !i.positioned {
				return true
			}
			side := "BACK"
			if ev.Key == ui.KeyForward {
				side = "FORWARD"
			}
			if down {
				i.send("DOWN " + side)
			} else {
				i.send("UP " + side)
			}
		} else if ev.Code >= 4 && ev.Code <= 231 {
			op := "KEYUP"
			if down {
				op = "KEYDOWN"
			}
			i.send(fmt.Sprintf("%s #%d", op, ev.Code))
		}
		return true
	case ui.InputPointerMove, ui.InputPointerDown, ui.InputPointerUp, ui.InputScroll:
		x, y, ok := v.Abs(ev.X, ev.Y)
		if ok {
			i.x, i.y, i.positioned = x, y, true
		}
		switch ev.Kind {
		case ui.InputPointerMove:
			if ok {
				i.send(kvm.Move(x, y))
			}
		case ui.InputScroll:
			if !ok {
				return true
			}
			i.dx += ev.DX
			i.dy -= ev.DY
			const step = 40
			h, w := min(127, max(-127, int(i.dx/step))), min(127, max(-127, int(i.dy/step)))
			if !ev.Precise {
				if w == 0 && ev.DY != 0 {
					w = sign(-ev.DY)
				}
				if h == 0 && ev.DX != 0 {
					h = sign(ev.DX)
				}
				i.dx, i.dy = 0, 0
			} else {
				i.dx -= float32(h * step)
				i.dy -= float32(w * step)
			}
			if h != 0 || w != 0 {
				i.send(kvm.Move(x, y), fmt.Sprintf("WHEEL %d %d", w, h))
			}
		default:
			if ev.Button < 0 || ev.Button >= 3 {
				return true
			}
			name := [3]string{"LEFT", "RIGHT", "MIDDLE"}[ev.Button]
			if ev.Kind == ui.InputPointerDown && ok {
				i.buttons[ev.Button] = true
				i.send(kvm.Move(x, y), "DOWN "+name)
			} else if ev.Kind == ui.InputPointerUp && i.buttons[ev.Button] {
				i.buttons[ev.Button] = false
				if ok {
					i.send(kvm.Move(x, y), "UP "+name)
				} else {
					i.send("UP " + name)
				}
			}
		}
		return true
	}
	return false
}
func sign(x float32) int {
	if x < 0 {
		return -1
	}
	return 1
}
