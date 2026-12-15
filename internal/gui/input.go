package gui

import (
	"log"
	"time"

	"github.com/egoist/mygo/ui"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/kvm"
	"kvm-hub/internal/wayland"
)

type input struct {
	confirmTakeover bool
	takeoverUntil   time.Time
	session         backend.Control
	shortcuts       wayland.ShortcutLock
	restoreTouchpad func()
	lease           kvm.Lease
	x, y            int
	positioned      bool
	dx, dy          float32
	buttons         [3]bool
}

// Closing MCP cancels in-flight work. The session will only grant a new
// lease once the bridge has acknowledged release of the previous one.
func (a *app) takeOver() {
	a.stopService()
	st := a.state()
	if st.Owner == "mcp" {
		a.input.session.ReleaseLease(st.Lease)
	}
	a.input.takeoverUntil = time.Now().Add(2 * time.Second)
	a.acquireLocal()
}

func (a *app) acquireLocal() {
	id, err := a.input.session.Acquire("local")
	if err != nil {
		if a.input.takeoverUntil.IsZero() {
			a.notice = err.Error()
		}
		return
	}
	a.input.takeoverUntil = time.Time{}
	var lock wayland.ShortcutLock
	if a.native != nil {
		lock = a.native
	}
	a.input.begin(id, lock)
	a.notice = ""
}

func (i *input) begin(id kvm.Lease, lock wayland.ShortcutLock) {
	i.lease = id
	if lock != nil && lock.Inhibit() != wayland.Unavailable {
		i.shortcuts = lock
	}
}

func (i *input) lockState() wayland.LockState {
	if i.shortcuts == nil {
		return wayland.Unavailable
	}
	return i.shortcuts.State()
}

func (a *app) toggleTouchpad() {
	if a.input.lease == 0 || a.allowTouchpad == nil {
		return
	}
	if restore := a.input.restoreTouchpad; restore != nil {
		a.input.restoreTouchpad = nil
		restore()
		return
	}
	restore, err := a.allowTouchpad()
	if err != nil {
		a.notice = "触控板 · " + err.Error()
		return
	}
	a.input.restoreTouchpad = func() {
		if err := restore(); err != nil {
			a.notice = "请在 KDE 系统设置中检查打字防误触，恢复失败 · " + err.Error()
			log.Print(a.notice)
		}
	}
}

func (i *input) release() {
	if i.shortcuts != nil {
		i.shortcuts.Restore()
	}
	if i.session != nil && i.lease != 0 {
		i.session.ReleaseLease(i.lease)
	}
	restore := i.restoreTouchpad
	*i = input{session: i.session}
	if restore != nil {
		restore()
	}
}

func (i *input) check(err error) {
	if err != nil {
		i.release()
	}
}

func (i *input) handle(ev ui.InputEvent, v kvm.Viewport) bool {
	if i.lease == 0 {
		return false
	}
	if ev.Canceled || i.lockState() == wayland.Inactive {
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
			side := kvm.Back
			if ev.Key == ui.KeyForward {
				side = kvm.Forward
			}
			i.check(i.session.Button(i.lease, side, down, i.x, i.y))
		} else if ev.Code >= 4 && ev.Code <= 231 {
			i.check(i.session.Key(i.lease, int(ev.Code), down))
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
				i.check(i.session.Pointer(i.lease, x, y))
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
				i.check(i.session.Wheel(i.lease, x, y, w, h))
			}
		default:
			if ev.Button < 0 || ev.Button >= 3 {
				return true
			}
			button := kvm.Button(ev.Button)
			if ev.Kind == ui.InputPointerDown && ok {
				i.buttons[ev.Button] = true
				i.check(i.session.Button(i.lease, button, true, x, y))
			} else if ev.Kind == ui.InputPointerUp && i.buttons[ev.Button] {
				i.buttons[ev.Button] = false
				if !ok {
					x = -1
				}
				i.check(i.session.Button(i.lease, button, false, x, y))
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
