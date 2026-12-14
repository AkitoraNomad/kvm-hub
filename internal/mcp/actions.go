package mcp

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strings"
	"sync"
	"time"

	"kvm-hub/internal/hid"
	"kvm-hub/internal/kvm"
	"kvm-hub/internal/vision"
)

type controller struct {
	mu     sync.Mutex
	closed bool
	last   time.Time
	lease  kvm.Lease
	cancel context.CancelFunc
}

func (g *Gateway) cancelInput(close bool) {
	c := &g.control
	c.mu.Lock()
	defer c.mu.Unlock()
	if close {
		c.closed = true
	}
	if c.cancel != nil {
		c.cancel()
	}
	if c.lease != 0 {
		g.options.Input.ReleaseLease(c.lease)
	}
}

type target struct {
	FrameID   string `json:"frame_id" jsonschema:"Latest observation frame_id, consumed once. Revisions cannot authorize input."`
	ElementID string `json:"element_id,omitempty" jsonschema:"OCR element. Supply this OR point."`
	Point     []int  `json:"point,omitempty" jsonschema:"[x,y] inside observed ROI in capture pixels"`
}
type drag struct {
	target
	End []int `json:"end" jsonschema:"Destination [x,y] within observed ROI"`
}
type scroll struct {
	target
	Vertical   int `json:"vertical" jsonschema:"-10 to 10 steps, positive is up"`
	Horizontal int `json:"horizontal,omitempty" jsonschema:"-10 to 10 steps, positive is right"`
}
type textInput struct {
	FrameID string `json:"frame_id"`
	Text    string `json:"text" jsonschema:"1 to 96 printable US ASCII characters without line breaks"`
}
type combo struct {
	FrameID string `json:"frame_id"`
	Keys    string `json:"keys" jsonschema:"An allowed chord from the tool description"`
}
type response struct {
	Acknowledged bool          `json:"acknowledged"`
	Evidence     vision.Change `json:"evidence"`
	Outcome      string        `json:"outcome"`
}

func (g *Gateway) addActions() {
	tool(g, "kvm_release_all", "Cancel this service's current input and request release. Never affects manual control.", false, func(context.Context, empty) (map[string]bool, error) {
		g.cancelInput(false)
		return map[string]bool{"release_requested": true}, nil
	})
	for _, kind := range []string{"move", "click", "double_click", "right_click"} {
		tool(g, "kvm_"+kind, "Perform "+kind+" at a freshly observed target. For delayed loads use kvm_wait_change with the original frame_id and stable_ms. Always re-observe to confirm.", false, func(ctx context.Context, t target) (response, error) {
			return g.act(ctx, kind, t, nil, nil)
		})
		if g.options.MoveOnly {
			return
		}
	}
	tool(g, "kvm_drag", "Drag the left mouse button to end in the observed region.", false, func(ctx context.Context, d drag) (response, error) {
		if len(d.End) != 2 {
			return response{}, errors.New("expected end [x,y]")
		}
		return g.act(ctx, "drag", d.target, d.End, nil)
	})
	tool(g, "kvm_scroll", "Scroll at an observed position.", false, func(ctx context.Context, s scroll) (response, error) {
		x, y := s.Horizontal, s.Vertical
		if x < -10 || x > 10 || y < -10 || y > 10 || x == 0 && y == 0 {
			return response{}, errors.New("expected 1..10 scroll steps on either axis")
		}
		return g.act(ctx, "scroll", s.target, nil, []string{fmt.Sprintf("WHEEL %d %d", y, x)})
	})
	tool(g, "kvm_type_text", "Type printable text via US physical keys at the current focus. Does not submit.", false, func(ctx context.Context, a textInput) (response, error) {
		if len(a.Text) < 1 || len(a.Text) > 96 || strings.ContainsAny(a.Text, "\r\n\t") {
			return response{}, errors.New("expected 1..96 printable US ASCII characters")
		}
		cmds, e := hid.ASCII(a.Text)
		if e != nil {
			return response{}, errors.New("unsupported US keyboard input")
		}
		return g.act(ctx, "type", target{FrameID: a.FrameID}, nil, cmds)
	})
	desc := "TAB, SHIFT TAB, ESC, CTRL A, arrows, HOME, END, PAGEUP, PAGEDOWN."
	if g.options.IDEKeys {
		desc += " Also CTRL B, CTRL ALT B. Verify editor focus and keymap first."
	}
	if g.options.DesktopKeys {
		desc += " Also ENTER, ALT F2, ALT F12, CTRL SHIFT N, CTRL SHIFT A, CTRL F. Verify focus before submitting."
	}
	tool(g, "kvm_key_combo", desc, false, func(ctx context.Context, a combo) (response, error) {
		keys := strings.ToUpper(strings.TrimSpace(a.Keys))
		switch keys {
		case "TAB", "SHIFT TAB", "ESC", "CTRL A", "UP", "DOWN", "LEFT", "RIGHT", "HOME", "END", "PAGEUP", "PAGEDOWN":
		case "CTRL B", "CTRL ALT B":
			if !g.options.IDEKeys {
				return response{}, errors.New("requires explicit IDE key permission")
			}
		case "ENTER", "ALT F2", "ALT F12", "CTRL SHIFT N", "CTRL SHIFT A", "CTRL F":
			if !g.options.DesktopKeys {
				return response{}, errors.New("requires explicit desktop key permission")
			}
		default:
			return response{}, errors.New("not an allowed navigation chord")
		}
		return g.act(ctx, "key", target{FrameID: a.FrameID}, nil, []string{"KEY " + keys})
	})
}
func point(o vision.Observation, t target) (image.Point, image.Rectangle, error) {
	if t.ElementID != "" && t.Point == nil {
		for _, el := range o.Elements {
			if el.ID == t.ElementID && el.Confidence >= 0.6 {
				return image.Pt(el.Center[0], el.Center[1]), el.Bounds.Rect(), nil
			}
		}
	} else if t.ElementID == "" && len(t.Point) == 2 {
		p := image.Pt(t.Point[0], t.Point[1])
		if p.In(o.ROI.Rect()) {
			return p, image.Rect(p.X-16, p.Y-16, p.X+17, p.Y+17).Intersect(o.Active.Rect()), nil
		}
	}
	return image.Point{}, image.Rectangle{}, errors.New("expected a confident element or a point within the latest observation")
}
func absolute(o vision.Observation, p image.Point) string {
	v := kvm.Viewport{W: float32(o.Width), H: float32(o.Height), Frame: image.Pt(o.Width, o.Height), Active: o.Active.Rect(), Mode: "fit"}
	x, y, ok := v.Abs(float32(p.X), float32(p.Y))
	if !ok {
		return ""
	}
	return kvm.Move(x, y)
}
func commands(o vision.Observation, kind string, t target, end []int, extra []string) ([]string, image.Rectangle, error) {
	if kind == "type" || kind == "key" {
		return extra, o.Active.Rect(), nil
	}
	p, r, e := point(o, t)
	if e != nil {
		return nil, r, e
	}
	cmds := []string{absolute(o, p)}
	switch kind {
	case "move":
	case "click":
		cmds = append(cmds, "CLICK LEFT")
	case "double_click":
		cmds = append(cmds, "CLICK LEFT", "CLICK LEFT")
	case "right_click":
		cmds = append(cmds, "CLICK RIGHT")
	case "scroll":
		cmds = append(cmds, extra...)
	case "drag":
		q := image.Pt(end[0], end[1])
		if !q.In(o.ROI.Rect()) {
			return nil, r, errors.New("drag destination outside observation")
		}
		r = r.Union(image.Rect(q.X-16, q.Y-16, q.X+17, q.Y+17).Intersect(o.Active.Rect()))
		cmds = append(cmds, "DOWN LEFT")
		for step := 1; step <= 12; step++ {
			cmds = append(cmds, absolute(o, p.Add(q.Sub(p).Mul(step).Div(12))))
		}
		cmds = append(cmds, "UP LEFT")
	default:
		return nil, r, errors.New("unknown action")
	}
	for _, cmd := range cmds {
		if cmd == "" {
			return nil, r, errors.New("invalid absolute coordinate")
		}
	}
	return cmds, r, nil
}

func (g *Gateway) act(parent context.Context, kind string, t target, end []int, extra []string) (response, error) {
	var res response
	s := g.options.Input
	c := &g.control
	c.mu.Lock()
	if parent.Err() != nil || c.closed || c.cancel != nil || time.Since(c.last) < 150*time.Millisecond {
		c.mu.Unlock()
		return res, errors.New("control unavailable or rate limited")
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	c.cancel = cancel
	c.last = time.Now()
	c.mu.Unlock()
	defer func() {
		cancel()
		c.mu.Lock()
		if c.lease != 0 {
			s.ReleaseLease(c.lease)
		}
		c.lease = 0
		c.cancel = nil
		c.mu.Unlock()
	}()
	base, o, e := g.engine.Claim(t.FrameID)
	if e != nil {
		return res, e
	}
	if o.Mode == "diff" && (!g.options.DesktopKeys || g.options.MoveOnly) {
		return res, errors.New("diff alone cannot authorize input without desktop key permission")
	}
	cmds, r, e := commands(o, kind, t, end, extra)
	if e != nil {
		return res, e
	}
	current, e := g.engine.Snapshot()
	if e != nil {
		return res, e
	}
	if current.Gen != base.Gen || current.Active != base.Active || vision.Compare(base, current, r).Changed || vision.Compare(base, current, current.Active).Ratio > 0.02 {
		return res, errors.New("target or screen changed, observe again")
	}
	c.mu.Lock()
	if ctx.Err() != nil || c.closed {
		c.mu.Unlock()
		return res, errors.New("control cancelled")
	}
	id, e := s.Acquire("mcp")
	c.lease = id
	c.mu.Unlock()
	if e != nil {
		return res, e
	}
	for i, cmd := range cmds {
		if kind == "double_click" && i == 2 || kind == "drag" && i >= 2 {
			pause := 15 * time.Millisecond
			if kind == "double_click" {
				pause = 65 * time.Millisecond
			}
			select {
			case <-ctx.Done():
				return res, ctx.Err()
			case <-time.After(pause):
			}
		}
		if st := g.engine.Status(); !st.Online || st.Generation != base.Gen {
			return res, errors.New("video interrupted, delivery uncertain; do not retry")
		}
		if !s.Heartbeat(id) {
			return res, errors.New("control revoked, do not retry")
		}
		if err := s.Execute(ctx, id, cmd); err != nil {
			return res, errors.New("input interrupted, delivery uncertain; do not retry")
		}
	}
	s.ReleaseLease(id)
	res.Acknowledged = true
	res.Evidence, e = g.engine.Wait(ctx, current, nil, 450*time.Millisecond)
	switch {
	case e != nil:
		res.Outcome = "unknown"
	case res.Evidence.Changed:
		res.Outcome = "screen_changed"
	default:
		res.Outcome = "no_visible_change"
	}
	return res, nil
}
