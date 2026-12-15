package mcp

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strings"
	"sync"
	"time"
	"unicode"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/vision"
)

type controller struct {
	mu      sync.Mutex
	closed  bool
	last    time.Time
	session string
	seq     uint64
	cancel  context.CancelFunc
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
	SkipWait  bool   `json:"skip_wait,omitempty" jsonschema:"Return after device acknowledgement. No visual evidence. Verify with a subsequent observation or condition wait."`
	FrameID   string `json:"frame_id" jsonschema:"Latest observation frame_id, consumed once. Revisions cannot authorize input."`
	ElementID string `json:"element_id,omitempty" jsonschema:"OCR element. Supply this OR point."`
	Point     []int  `json:"point,omitempty" jsonschema:"[x,y] inside observed ROI in capture pixels"`
}
type drag struct {
	target
	End []int `json:"end" jsonschema:"Destination [x,y] within observed ROI"`
}
type scroll struct {
	IMERisk bool `json:"allow_ime_switch,omitempty" jsonschema:"Required for shift_wheel. Only set if a Shift tap changing the input language is acceptable."`
	target
	Vertical   int  `json:"vertical,omitempty" jsonschema:"-10 to 10 steps, positive is up. Defaults to zero."`
	Horizontal int  `json:"horizontal,omitempty" jsonschema:"-10 to 10 steps, positive is right. Defaults to zero."`
	ShiftWheel bool `json:"shift_wheel,omitempty" jsonschema:"For horizontal-only requests, Shift plus vertical wheel may switch the IME. Prefer HOME or END in editors. Requires allow_ime_switch."`
}
type textInput struct {
	JavaUnicode bool   `json:"java_unicode,omitempty" jsonschema:"Opt in only inside Java string literals: type printable non-ASCII BMP characters as literal backslash-u escapes. No direct Unicode injection."`
	SkipWait    bool   `json:"skip_wait,omitempty" jsonschema:"Skip visual evidence only when you will verify the result separately."`
	FrameID     string `json:"frame_id"`
	Text        string `json:"text" jsonschema:"1 to 192 printable US keyboard taps after optional Java escaping. Confirm English input first."`
}
type combo struct {
	SkipWait bool   `json:"skip_wait,omitempty" jsonschema:"Skip visual evidence for a separate observation or condition wait."`
	FrameID  string `json:"frame_id"`
	Keys     string `json:"keys" jsonschema:"An allowed chord from the tool description"`
}
type response struct {
	Acknowledged bool           `json:"acknowledged"`
	Evidence     *vision.Change `json:"evidence,omitempty"`
	Outcome      string         `json:"outcome"`
}

func (g *Gateway) addActions() {
	tool(g, "kvm_release_all", "Cancel this service's current input and request release. Never affects manual control.", false, func(context.Context, empty) (map[string]bool, error) {
		g.cancelInput(false)
		return map[string]bool{"release_requested": true}, nil
	})
	g.addHoverScan()
	for _, kind := range []backend.ActionKind{backend.ActionMove, backend.ActionClick, backend.ActionDoubleClick, backend.ActionRightClick} {
		name := string(kind)
		tool(g, "kvm_"+name, "Perform "+name+" at a freshly observed target. For known text or symbols prefer kvm_wait_for or kvm_wait_symbol. Always re-observe to confirm.", false, func(ctx context.Context, t target) (response, error) {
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
		return g.act(ctx, d.target, backend.Action{Kind: backend.ActionDrag, End: image.Pt(d.End[0], d.End[1])})
	})
	tool(g, "kvm_scroll", "Scroll over blank space in the intended pane to avoid hover popups. Supply a nonzero axis. Native scroll accepts a fresh diff. Verify motion and never auto-retry.", false, func(ctx context.Context, s scroll) (response, error) {
		if s.ShiftWheel && !s.IMERisk {
			return response{}, errors.New("shift_wheel can toggle the IME; use native scroll or HOME/END unless allow_ime_switch is explicitly set")
		}
		a := backend.Action{Kind: backend.ActionScroll, Horizontal: s.Horizontal, Vertical: s.Vertical, ShiftWheel: s.ShiftWheel}
		if err := a.ValidateScroll(); err != nil {
			return response{}, err
		}
		return g.act(ctx, s.target, a)
	})
	tool(g, "kvm_type_text", "Confirm English US input and editor focus before typing, especially after Shift. Do not type into an active IME. Does not submit. Verify the text afterwards.", false, func(ctx context.Context, a textInput) (response, error) {
		text, err := a.taps()
		if err != nil {
			return response{}, err
		}
		return g.act(ctx, target{FrameID: a.FrameID, SkipWait: a.SkipWait}, backend.Action{Kind: backend.ActionType, Text: text})
	})
	desc := "TAB, SHIFT TAB, ESC, CTRL A, arrows, HOME, END, PAGEUP, PAGEDOWN."
	if g.options.IDEKeys {
		desc += " Also CTRL B, CTRL ALT B. Verify editor focus and keymap first."
	}
	if g.options.EditKeys {
		desc += " Also BACKSPACE, DELETE, CTRL Z. Verify focus and selection."
	}
	if g.options.EnterKey && !g.options.DesktopKeys {
		desc += " Also ENTER. Can submit commands; verify focus."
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
		case "BACKSPACE", "DELETE", "CTRL Z":
			if !g.options.EditKeys {
				return response{}, errors.New("requires explicit edit key permission")
			}
		case "ENTER":
			if !g.options.EnterKey && !g.options.DesktopKeys {
				return response{}, errors.New("requires explicit desktop key permission or separate Enter permission")
			}
		case "ALT F2", "ALT F12", "CTRL SHIFT N", "CTRL SHIFT A", "CTRL F":
			if !g.options.DesktopKeys {
				return response{}, errors.New("requires explicit desktop key permission")
			}
		default:
			return response{}, errors.New("not an allowed navigation chord")
		}
		return g.act(ctx, target{FrameID: a.FrameID, SkipWait: a.SkipWait}, backend.Action{Kind: backend.ActionKey, Keys: keys})
	})
}

func (a textInput) taps() (string, error) {
	if a.Text == "" || len(a.Text) > backend.MaxText {
		return "", errors.New("expected 1..192 US keyboard taps")
	}
	var b strings.Builder
	for _, r := range a.Text {
		switch {
		case r >= 32 && r <= 126:
			b.WriteByte(byte(r))
		case a.JavaUnicode && r > 127 && r <= 0xffff && r != unicode.ReplacementChar && unicode.IsPrint(r):
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			return "", errors.New("use printable US ASCII or opt into java_unicode for printable BMP text inside a Java string")
		}
		if b.Len() > backend.MaxText {
			return "", errors.New("escaped text exceeds 192 keyboard taps")
		}
	}
	return b.String(), nil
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

const inputInterval = 150 * time.Millisecond

// Reserve the single input slot before waiting. Keep the mutex free for
// release/disconnect, and claim and recheck the observation after the wait.
func (g *Gateway) begin(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc, error) {
	c := &g.control
	c.mu.Lock()
	if c.closed || c.cancel != nil {
		c.mu.Unlock()
		return nil, nil, errors.New("control unavailable or busy")
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	c.cancel = cancel
	delay := inputInterval - time.Since(c.last)
	c.mu.Unlock()

	finish := func() {
		cancel()
		c.mu.Lock()
		c.cancel = nil
		c.mu.Unlock()
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
		}
	}
	if err := ctx.Err(); err != nil {
		finish()
		return nil, nil, err
	}
	return ctx, finish, nil
}

func diffNavigation(a backend.Action) bool {
	return a.Kind == backend.ActionMove || a.Kind == backend.ActionScroll && !a.ShiftWheel || a.Kind == backend.ActionKey && a.Keys == "ESC"
}

// Capture can widen a caret and leave gaps along its edges. Require a
// vertical shape and at least one changed pixel per row on average.
func caretBlink(change vision.Change, a backend.Action, area image.Rectangle) bool {
	if a.Kind != backend.ActionKey {
		return false
	}
	switch a.Keys {
	case "ESC", "HOME", "END", "UP", "DOWN", "LEFT", "RIGHT", "PAGEUP", "PAGEDOWN", "CTRL B", "CTRL ALT B":
	default:
		return false
	}
	r := change.Bounds.Rect()
	changed := int(change.Ratio*float64(area.Dx()*area.Dy()) + 0.5)
	return change.Ratio < 0.0003 && r.Dx() >= 1 && r.Dx() <= 8 &&
		r.Dy() >= 8 && r.Dy() <= 40 && r.Dy() >= 2*r.Dx() && changed >= r.Dy()
}

func (g *Gateway) act(parent context.Context, t target, a backend.Action) (response, error) {
	var res response
	ctx, finish, err := g.begin(parent, 3*time.Second)
	if err != nil {
		return res, err
	}
	defer finish()
	base, o, e := g.engine.Claim(t.FrameID)
	if e != nil {
		return res, e
	}
	if o.Mode == "diff" && !diffNavigation(a) && (!g.options.DesktopKeys || g.options.MoveOnly) {
		return res, errors.New("diff allows only move, native scroll and ESC without desktop key permission")
	}
	r := o.Active.Rect()
	if a.Kind != backend.ActionType && a.Kind != backend.ActionKey {
		a.Point, r, e = point(o, t)
		if e != nil {
			return res, e
		}
		if a.Kind == backend.ActionDrag {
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
	if !sameStream(base, current) {
		return res, errors.New("target or screen changed, observe again")
	}
	delta := vision.Compare(base, current, r)
	if delta.Changed && !caretBlink(delta, a, r) {
		return res, errors.New("target or screen changed, observe again")
	}
	if r != current.Active && vision.Compare(base, current, current.Active).Ratio > 0.02 {
		return res, errors.New("target or screen changed, observe again")
	}
	if err := g.perform(ctx, current, a); err != nil {
		return res, err
	}
	res.Acknowledged = true
	if t.SkipWait {
		res.Outcome = "not_checked"
		return res, nil
	}
	evidence, e := g.engine.Wait(ctx, current, nil, 450*time.Millisecond)
	res.Evidence = &evidence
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

func sameStream(a, b vision.Sample) bool {
	return a.Gen == b.Gen && a.Gray.Bounds() == b.Gray.Bounds() && a.Active == b.Active
}

func (g *Gateway) perform(ctx context.Context, current vision.Sample, a backend.Action) error {
	a.Stamp = current.Stamp()
	a.Size = current.Gray.Bounds().Size()
	a.Active = current.Active
	if a.Principal == "" {
		a.Principal = "mcp"
	}
	if a.Session == "" {
		a.Session = g.control.session
	}

	// Count each dispatch, including scan moves and uncertain deliveries.
	// Preflight failures never reach the backend or start a new interval.
	c := &g.control
	c.mu.Lock()
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return err
	}
	c.last = time.Now()
	c.seq++
	a.Seq = c.seq
	c.mu.Unlock()
	return g.options.Input.Perform(ctx, a)
}
