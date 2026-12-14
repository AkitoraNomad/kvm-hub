package mcp

import (
	"context"
	"errors"
	"image"
	"strings"
	"sync"
	"time"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/vision"
)

type controller struct {
	mu     sync.Mutex
	closed bool
	last   time.Time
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
	Vertical   int  `json:"vertical,omitempty" jsonschema:"-10 to 10 steps, positive is up. Defaults to zero."`
	Horizontal int  `json:"horizontal,omitempty" jsonschema:"-10 to 10 steps, positive is right. Defaults to zero."`
	ShiftWheel bool `json:"shift_wheel,omitempty" jsonschema:"For horizontal-only requests, explicitly use Shift plus vertical wheel instead of native pan. Application dependent."`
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
			return g.act(ctx, t, backend.Action{Kind: kind})
		})
		if g.options.MoveOnly {
			return
		}
	}
	tool(g, "kvm_drag", "Drag the left mouse button to end in the observed region.", false, func(ctx context.Context, d drag) (response, error) {
		if len(d.End) != 2 {
			return response{}, errors.New("expected end [x,y]")
		}
		return g.act(ctx, d.target, backend.Action{Kind: "drag", End: image.Pt(d.End[0], d.End[1])})
	})
	tool(g, "kvm_scroll", "Scroll at an observed position. Supply at least one nonzero axis. Native pan by default. Re-observe to verify motion; never auto-retry.", false, func(ctx context.Context, s scroll) (response, error) {
		a := backend.Action{Kind: "scroll", Horizontal: s.Horizontal, Vertical: s.Vertical, ShiftWheel: s.ShiftWheel}
		if err := a.ValidateScroll(); err != nil {
			return response{}, err
		}
		return g.act(ctx, s.target, a)
	})
	tool(g, "kvm_type_text", "Type printable text via US physical keys at the current focus. Does not submit.", false, func(ctx context.Context, a textInput) (response, error) {
		if len(a.Text) < 1 || len(a.Text) > 96 || strings.ContainsAny(a.Text, "\r\n\t") {
			return response{}, errors.New("expected 1..96 printable US ASCII characters")
		}
		for i := 0; i < len(a.Text); i++ {
			if a.Text[i] < 32 || a.Text[i] > 126 {
				return response{}, errors.New("unsupported US keyboard input")
			}
		}
		return g.act(ctx, target{FrameID: a.FrameID}, backend.Action{Kind: "type", Text: a.Text})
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
		return g.act(ctx, target{FrameID: a.FrameID}, backend.Action{Kind: "key", Keys: keys})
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

func (g *Gateway) act(parent context.Context, t target, a backend.Action) (response, error) {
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
	r := o.Active.Rect()
	if a.Kind != "type" && a.Kind != "key" {
		a.Point, r, e = point(o, t)
		if e != nil {
			return res, e
		}
		if a.Kind == "drag" {
			q := a.End
			if !q.In(o.ROI.Rect()) {
				return res, errors.New("drag destination outside observation")
			}
			r = r.Union(image.Rect(q.X-16, q.Y-16, q.X+17, q.Y+17).Intersect(o.Active.Rect()))
		}
	}
	current, e := g.engine.Recheck(ctx, base)
	if e != nil {
		return res, e
	}
	if current.Gen != base.Gen || current.Gray.Bounds() != base.Gray.Bounds() || current.Active != base.Active || vision.Compare(base, current, r).Changed || vision.Compare(base, current, current.Active).Ratio > 0.02 {
		return res, errors.New("target or screen changed, observe again")
	}
	a.Stamp = current.Stamp()
	a.CheckedAt = current.At
	a.Size = current.Gray.Bounds().Size()
	a.Active = current.Active
	if err := s.Perform(ctx, a); err != nil {
		return res, err
	}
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
