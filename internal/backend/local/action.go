package local

import (
	"context"
	"fmt"
	"image"
	"strings"
	"time"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/hid"
	"kvm-hub/internal/kvm"
)

// Expand at the hardware owner. One text/drag request can contain many
// serial transactions, but never requires a round trip per key or step.
func commands(a backend.Action) ([]string, error) {
	if !a.Kind.Valid() {
		return nil, &backend.Error{Code: backend.ErrInvalidInput, Message: "unknown action"}
	}
	if a.Kind == backend.ActionType {
		if len(a.Text) == 0 || len(a.Text) > backend.MaxText || strings.ContainsAny(a.Text, "\r\n\t") {
			return nil, &backend.Error{Code: backend.ErrInvalidInput, Message: "invalid typed text"}
		}
		cmds, err := hid.ASCII(a.Text)
		if err != nil {
			return nil, &backend.Error{Code: backend.ErrInvalidInput, Message: err.Error(), Err: err}
		}
		return cmds, nil
	}
	if a.Kind == backend.ActionKey {
		if a.Keys == "" {
			return nil, &backend.Error{Code: backend.ErrInvalidInput, Message: "missing chord"}
		}
		return []string{"KEY " + a.Keys}, nil
	}
	v := kvm.Viewport{W: float32(a.Size.X), H: float32(a.Size.Y), Frame: a.Size, Active: a.Active, Mode: "fit"}
	move := func(p image.Point) string {
		x, y, ok := v.Abs(float32(p.X), float32(p.Y))
		if !ok {
			return ""
		}
		return kvm.Move(x, y)
	}
	cmds := []string{move(a.Point)}
	switch a.Kind {
	case backend.ActionMove:
	case backend.ActionClick:
		cmds = append(cmds, "CLICK LEFT")
	case backend.ActionDoubleClick:
		cmds = append(cmds, "CLICK LEFT", "CLICK LEFT")
	case backend.ActionRightClick:
		cmds = append(cmds, "CLICK RIGHT")
	case backend.ActionScroll:
		if err := a.ValidateScroll(); err != nil {
			return nil, err
		}
		if a.ShiftWheel {
			// Positive pan (right) maps to wheel down. Keep all reports in
			// the same lease so interruption releases Shift as well.
			cmds = append(cmds, "KEYDOWN SHIFT", fmt.Sprintf("WHEEL %d 0", -a.Horizontal), "KEYUP SHIFT")
		} else {
			cmds = append(cmds, fmt.Sprintf("WHEEL %d %d", a.Vertical, a.Horizontal))
		}
	case backend.ActionDrag:
		cmds = append(cmds, "DOWN LEFT")
		for step := 1; step <= 12; step++ {
			cmds = append(cmds, move(a.Point.Add(a.End.Sub(a.Point).Mul(step).Div(12))))
		}
		cmds = append(cmds, "UP LEFT")
	default:
		return nil, &backend.Error{Code: backend.ErrInvalidInput, Message: "unknown action"}
	}
	for _, cmd := range cmds {
		if cmd == "" {
			return nil, &backend.Error{Code: backend.ErrInvalidInput, Message: "invalid absolute coordinate"}
		}
	}
	return cmds, nil
}

func (c *Control) validVideo(a backend.Action) bool {
	if c.frames == nil {
		return false
	}
	st, err := c.frames.Status()
	if err != nil || st.Generation != a.Stamp.Generation || st.Version < a.Stamp.Version ||
		st.Width != a.Size.X || st.Height != a.Size.Y || !capture.Fresh(st.Last) {
		return false
	}
	if a.MaxAge > 0 {
		age := time.Since(st.Last)
		if age < 0 || age > a.MaxAge {
			return false
		}
	}
	return true
}

// Perform is synchronous. The caller already checked any visual preconditions.
// Freshness is validated strictly against the node's own clock, and a
// disconnected or replaced feed never executes the tail of an action.
func (c *Control) Perform(ctx context.Context, a backend.Action) error {
	if err := ctx.Err(); err != nil {
		return &backend.Error{Code: backend.ErrCanceled, Message: "action canceled before HID dispatch", Err: err}
	}
	if a.MaxAge < 0 || a.Active.Dx() < 2 || a.Active.Dy() < 2 || !a.Active.In(image.Rectangle{Max: a.Size}) {
		return &backend.Error{Code: backend.ErrInvalidInput, Message: "invalid action bounds or freshness limit"}
	}
	if a.Stamp.Generation == 0 || a.Stamp.Version == 0 || !c.validVideo(a) {
		return &backend.Error{Code: backend.ErrStaleFrame, Message: "video unavailable or stale, observe again"}
	}
	cmds, err := commands(a)
	if err != nil {
		return err
	}
	principal := a.Principal
	if principal == "" {
		principal = "mcp"
	}
	id, err := c.Acquire(principal)
	if err != nil {
		return &backend.Error{Code: backend.ErrControlBusy, Message: err.Error(), Err: err}
	}
	defer c.ReleaseLease(id)
	if err := c.checkAndAdvanceSeq(principal, a.Session, a.Seq); err != nil {
		return err
	}
	for i, cmd := range cmds {
		if a.Kind == backend.ActionDoubleClick && i == 2 || a.Kind == backend.ActionDrag && i >= 2 {
			pause := 15 * time.Millisecond
			if a.Kind == backend.ActionDoubleClick {
				pause = 65 * time.Millisecond
			}
			select {
			case <-ctx.Done():
				return &backend.Error{Code: backend.ErrDeliveryUncertain, Message: "input canceled mid-action, delivery uncertain; do not retry", Err: ctx.Err()}
			case <-time.After(pause):
			}
		}
		if !c.validVideo(a) {
			return &backend.Error{Code: backend.ErrDeliveryUncertain, Message: "video interrupted, delivery uncertain; do not retry"}
		}
		if !c.Heartbeat(id) {
			return &backend.Error{Code: backend.ErrLeaseRevoked, Message: "control revoked, do not retry"}
		}
		if err := c.Execute(ctx, id, cmd); err != nil {
			return &backend.Error{Code: backend.ErrDeliveryUncertain, Message: "input interrupted, delivery uncertain; do not retry", Err: err}
		}
	}
	return nil
}
