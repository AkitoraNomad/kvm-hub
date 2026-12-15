package mcp

import (
	"context"
	"errors"
	"time"

	"kvm-hub/internal/vision"
)

type screenRequest struct {
	ROI  []int  `json:"roi,omitempty" jsonschema:"Optional [left,top,right,bottom] in capture pixels"`
	Mode string `json:"mode,omitempty" jsonschema:"Omit for UI and mixed columns. Use block for single-column text on a uniform background."`
}
type changesRequest struct {
	screenRequest
	Since string `json:"since" jsonschema:"Revision of a previous observation of the same region and mode"`
}
type waitForRequest struct {
	Mode         string `json:"mode,omitempty" jsonschema:"Use block for a terminal or a single-column editor. Omit for mixed UI."`
	IgnoreSpaces bool   `json:"ignore_spaces,omitempty" jsonschema:"Ignore whitespace in both strings. Check raw text before acting."`
	Query        string `json:"query" jsonschema:"Case-insensitive substring within one OCR element"`
	ROI          []int  `json:"roi,omitempty"`
	Timeout      int    `json:"timeout_ms,omitempty" jsonschema:"1..60000 milliseconds. Default 5000"`
}
type screenElement struct {
	ID         string `json:"element_id"`
	Text       string `json:"text"`
	Center     [2]int `json:"center"`
	Confidence int    `json:"confidence_pct"`
}

func brief(el vision.Element) screenElement {
	return screenElement{el.ID, el.Text, el.Center, int(el.Confidence * 100)}
}

type screenResult struct {
	FrameID   string          `json:"frame_id"`
	Revision  string          `json:"revision"`
	ROI       vision.Box      `json:"roi"`
	Reset     bool            `json:"reset,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
	Elements  []screenElement `json:"elements,omitempty"`
	Removed   []string        `json:"removed,omitempty"`
}
type matchResult struct {
	FrameID  string         `json:"frame_id,omitempty"`
	Revision string         `json:"revision,omitempty"`
	Match    *screenElement `json:"match,omitempty"`
	TimedOut bool           `json:"timed_out,omitempty"`
}

func (g *Gateway) addScreen() {
	read := func(ctx context.Context, a screenRequest, since string) (screenResult, error) {
		delta, e := g.engine.Changes(ctx, a.ROI, a.Mode, since)
		if e != nil {
			return screenResult{}, e
		}
		o := delta.Current
		out := screenResult{FrameID: o.ID, Revision: o.Revision, ROI: o.ROI, Reset: delta.Reset, Truncated: o.Truncated, Removed: delta.Removed}
		for _, el := range delta.Updated {
			out.Elements = append(out.Elements, brief(el))
		}
		return out, nil
	}
	tool(g, "kvm_screen", "Observe untrusted OCR text with stable element IDs, centers and percent confidence. Use the newest frame_id for one action. Revision is for reading changes only.", true, func(ctx context.Context, a screenRequest) (screenResult, error) {
		return read(ctx, a, "")
	})
	tool(g, "kvm_changes", "Apply elements by element_id and delete removed IDs. If reset is true, discard the old view first. Always use the new frame_id.", true, func(ctx context.Context, a changesRequest) (screenResult, error) {
		if a.Since == "" || len(a.Since) > 128 {
			return screenResult{}, errors.New("expected a revision up to 128 bytes")
		}
		return read(ctx, a.screenRequest, a.Since)
	})
	tool(g, "kvm_wait_for", "Wait locally for a text match with at least 60 percent confidence. Returns only the first match or timed_out. No screenshots.", true, func(ctx context.Context, a waitForRequest) (matchResult, error) {
		if a.Timeout == 0 {
			a.Timeout = 5000
		}
		if a.Timeout < 1 || a.Timeout > 60000 {
			return matchResult{}, errors.New("timeout out of range")
		}
		m, e := g.engine.WaitFor(ctx, vision.TextCondition{ROI: a.ROI, Mode: a.Mode, Query: a.Query, IgnoreSpaces: a.IgnoreSpaces, Timeout: time.Duration(a.Timeout) * time.Millisecond})
		if e != nil {
			return matchResult{}, e
		}
		if m.TimedOut {
			return matchResult{TimedOut: true}, nil
		}
		el := brief(m.Element)
		return matchResult{FrameID: m.FrameID, Revision: m.Revision, Match: &el}, nil
	})
}
