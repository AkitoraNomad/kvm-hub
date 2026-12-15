package mcp

import (
	"context"
	"errors"
	"image"
	"strings"
	"time"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/vision"
)

type hoverRequest struct {
	FrameID string  `json:"frame_id" jsonschema:"Latest observation covering all pointer positions. A fresh diff is sufficient."`
	Points  [][]int `json:"points" jsonschema:"1..16 [x,y] icon centers in scan order. No clicks."`
	ROI     []int   `json:"roi" jsonschema:"Popup area [left,top,right,bottom] excluding pointer positions. Cover entire thumbnails, including previews. Maximum 524288 pixels."`
	Query   string  `json:"query" jsonschema:"Case-insensitive substring of a newly changed OCR line to stop on."`
	Dwell   int     `json:"dwell_ms,omitempty" jsonschema:"150..1200 per icon before reading the tooltip. Default 550."`
}
type hoverResult struct {
	Checked    int     `json:"checked"`
	Point      *[2]int `json:"point,omitempty"`
	Text       string  `json:"text,omitempty"`
	Confidence int     `json:"confidence_pct,omitempty"`
}

func (g *Gateway) addHoverScan() {
	tool(g, "kvm_hover_scan", "Move only. Search tooltip titles in one bounded scan. Stops at a candidate, never clicks. A late popup may belong to the preceding icon. Re-observe before acting.", false, g.hoverScan)
}

// Compare with the initial screen, including changes that happened during
// the dwell. Mask only the expected popup after the first move.
func scanChanged(base, current vision.Sample, tip image.Rectangle) bool {
	if !sameStream(base, current) {
		return true
	}
	all := vision.Compare(base, current, base.Active)
	if all.Ratio <= 0.02 {
		return false
	}
	popup := vision.Compare(base, current, tip)
	area := float64(base.Active.Dx() * base.Active.Dy())
	return all.Ratio*area-popup.Ratio*float64(tip.Dx()*tip.Dy()) > 0.02*area
}

// Only the previous hover can obscure the edge of a nearby icon. Keep
// the new target's center strict even when the two footprints overlap.
func iconChanged(base, current vision.Sample, p image.Point, r, previous image.Rectangle) bool {
	d := vision.Compare(base, current, r)
	if !d.Changed {
		return false
	}
	if !d.Bounds.Rect().In(previous) {
		return true
	}
	center := image.Rect(p.X-3, p.Y-3, p.X+4, p.Y+4).Intersect(r)
	return vision.Compare(base, current, center).Changed
}

func (g *Gateway) hoverScan(parent context.Context, req hoverRequest) (hoverResult, error) {
	var out hoverResult
	query := strings.ToLower(strings.TrimSpace(req.Query))
	if req.Dwell == 0 {
		req.Dwell = 550
	}
	if req.Dwell < 150 || req.Dwell > 1200 || len(req.Points) < 1 || len(req.Points) > 16 || len(req.ROI) != 4 || query == "" || len(query) > 256 {
		return out, errors.New("expected 1..16 points, tooltip roi, query and dwell_ms 150..1200")
	}
	ctx, finish, err := g.begin(parent, 15*time.Second)
	if err != nil {
		return out, err
	}
	defer finish()
	base, o, err := g.engine.Claim(req.FrameID)
	if err != nil {
		return out, err
	}
	tip := vision.Box(req.ROI).Rect()
	if tip.Empty() || !tip.In(base.Active) || tip.Dx()*tip.Dy() > 512*1024 {
		return out, errors.New("expected a tooltip roi inside the active area of at most 524288 pixels")
	}
	// Validate the whole plan before sending even the first movement.
	for _, p := range req.Points {
		if len(p) != 2 || !image.Pt(p[0], p[1]).In(o.ROI.Rect()) || image.Pt(p[0], p[1]).In(tip) {
			return out, errors.New("scan points must be inside the observation and outside the tooltip roi")
		}
	}
	prior := base
	var mask, previous image.Rectangle
	for _, xy := range req.Points {
		p, r, _ := point(o, target{Point: xy})
		before, err := g.engine.Recheck(ctx, prior)
		if err != nil {
			return out, err
		}
		// Recheck the original icon and any intervening screen changes. The
		// previous hover itself is expected to change the tooltip region.
		if scanChanged(base, before, mask) || iconChanged(base, before, p, r, previous) {
			return out, errors.New("target or screen changed, observe again")
		}
		if err := g.perform(ctx, before, backend.Action{Kind: backend.ActionMove, Point: p}); err != nil {
			return out, err
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-time.After(time.Duration(req.Dwell) * time.Millisecond):
		}
		after, err := g.engine.Recheck(ctx, before)
		if err != nil {
			return out, err
		}
		mask = tip
		previous = image.Rect(p.X-24, p.Y-24, p.X+25, p.Y+25)
		if scanChanged(base, after, mask) {
			return out, errors.New("target or screen changed, observe again")
		}
		prior = after
		out.Checked++
		if !vision.Compare(before, after, tip).Changed {
			continue
		}
		items, err := g.engine.Probe(ctx, after, tip)
		if err != nil {
			return out, err
		}
		for _, el := range items {
			if el.Confidence >= 0.6 && strings.Contains(strings.ToLower(el.Text), query) && vision.Compare(before, after, el.Bounds.Rect()).Changed {
				out.Point = &[2]int{p.X, p.Y}
				out.Text = el.Text
				out.Confidence = int(el.Confidence * 100)
				return out, nil
			}
		}
	}
	return out, nil
}
