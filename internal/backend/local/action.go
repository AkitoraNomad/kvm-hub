package local

import (
	"context"
	"errors"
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
	if a.Kind == "type" {
		if len(a.Text) == 0 || len(a.Text) > backend.MaxText || strings.ContainsAny(a.Text, "\r\n\t") {
			return nil, errors.New("invalid typed text")
		}
		return hid.ASCII(a.Text)
	}
	if a.Kind == "key" {
		if a.Keys == "" {
			return nil, errors.New("missing chord")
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
	case "move":
	case "click":
		cmds = append(cmds, "CLICK LEFT")
	case "double_click":
		cmds = append(cmds, "CLICK LEFT", "CLICK LEFT")
	case "right_click":
		cmds = append(cmds, "CLICK RIGHT")
	case "scroll":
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
	case "drag":
		cmds = append(cmds, "DOWN LEFT")
		for step := 1; step <= 12; step++ {
			cmds = append(cmds, move(a.Point.Add(a.End.Sub(a.Point).Mul(step).Div(12))))
		}
		cmds = append(cmds, "UP LEFT")
	default:
		return nil, errors.New("unknown action")
	}
	for _, cmd := range cmds {
		if cmd == "" {
			return nil, errors.New("invalid absolute coordinate")
		}
	}
	return cmds, nil
}

func (c *Control) validVideo(a backend.Action) bool {
	if c.frames == nil {
		return false
	}
	st, err := c.frames.Status()
	return err == nil && st.Generation == a.Stamp.Generation && st.Version >= a.Stamp.Version &&
		st.Width == a.Size.X && st.Height == a.Size.Y && capture.Fresh(st.Last)
}

// Perform is synchronous. The caller already checked any visual preconditions.
// A disconnected or replaced feed must not execute the tail of an action.
func (c *Control) Perform(ctx context.Context, a backend.Action) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.Stamp.Generation == 0 || a.Stamp.Version == 0 || !capture.Fresh(a.CheckedAt) ||
		a.Active.Dx() < 2 || a.Active.Dy() < 2 || !a.Active.In(image.Rectangle{Max: a.Size}) || !c.validVideo(a) {
		return errors.New("video unavailable or stale, observe again")
	}
	cmds, err := commands(a)
	if err != nil {
		return err
	}
	id, err := c.Acquire("mcp")
	if err != nil {
		return err
	}
	defer c.ReleaseLease(id)
	for i, cmd := range cmds {
		if a.Kind == "double_click" && i == 2 || a.Kind == "drag" && i >= 2 {
			pause := 15 * time.Millisecond
			if a.Kind == "double_click" {
				pause = 65 * time.Millisecond
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(pause):
			}
		}
		if !c.validVideo(a) {
			return errors.New("video interrupted, delivery uncertain; do not retry")
		}
		if !c.Heartbeat(id) {
			return errors.New("control revoked, do not retry")
		}
		if err := c.Execute(ctx, id, cmd); err != nil {
			return errors.New("input interrupted, delivery uncertain; do not retry")
		}
	}
	return nil
}
