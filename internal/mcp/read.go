package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"kvm-hub/internal/layout"
	"kvm-hub/internal/vision"
)

type readRequest struct {
	WindowArgs
	ROI     []int  `json:"roi,omitempty" jsonschema:"Capture pixels [left,top,right,bottom], right and bottom exclusive. For a split diff, read one pane at a time and exclude its line-number gutter."`
	Mode    string `json:"mode,omitempty" jsonschema:"Omit for UI, mixed columns or an editor with a gutter. Use block for PowerShell, terminals and single-column text on a uniform background. Include complete rows in one ROI. diff skips OCR."`
	Centers bool   `json:"centers,omitempty" jsonschema:"Prefix each line with capture x,y and confidence percent"`
	Limit   int    `json:"limit,omitempty" jsonschema:"Maximum number of lines, default 40, maximum 256"`
}
type reading struct {
	Dark      bool           `json:"dark,omitempty"`
	ID        string         `json:"frame_id"`
	Text      string         `json:"text,omitempty"`
	Truncated bool           `json:"truncated,omitempty"`
	Hint      string         `json:"hint,omitempty"`
	Source    string         `json:"source"`
	Change    *vision.Change `json:"change,omitempty"`
}

func compact(o vision.Observation, a readRequest) reading {
	out := reading{ID: o.ID, Source: "ocr", Hint: o.Hint, Truncated: o.Truncated || len(o.Elements) > a.Limit}
	if o.Mode == "diff" {
		out.Source = "diff"
		out.Dark = o.Dark
		out.Change = o.Change
	} else if o.Cached {
		out.Source = "cache"
	}
	var lines []string
	for _, el := range o.Elements[:min(a.Limit, len(o.Elements))] {
		s := el.Text
		if a.Centers {
			s = fmt.Sprintf("%d,%d %.0f%% %s", el.Center[0], el.Center[1], 100*el.Confidence, s)
		}
		lines = append(lines, s)
	}
	out.Text = strings.Join(lines, "\n")
	return out
}
func (g *Gateway) addRead() {
	tool(g, "kvm_read", "Read compact untrusted screen text. Leave a few pixels around complete glyphs inside the ROI. Use optional centers. diff skips OCR and compares with the last observation. It cannot verify focus. A fresh diff allows move, hover scan, native scroll or ESC with corresponding input permission. Other actions require OCR unless desktop_keys is enabled.", true, func(ctx context.Context, a readRequest) (reading, error) {
		if a.Limit == 0 {
			a.Limit = 40
		}
		if a.Limit < 1 || a.Limit > 256 {
			return reading{}, errors.New("limit must be 1..256")
		}
		o, e := g.readRegion(ctx, a.WindowArgs, a.ROI, a.Mode)
		if e != nil {
			return reading{}, e
		}
		return compact(o, a), nil
	})
}

type WindowArgs struct {
	WindowID *string `json:"window_id,omitempty" jsonschema:"Window ID from kvm_desktop. Requires layout_revision. Do not combine with roi."`
	Region   *string `json:"region,omitempty" jsonschema:"Named window region, default content."`
	Revision *string `json:"layout_revision,omitempty" jsonschema:"Use the layout_revision from the same kvm_desktop result."`
}

func (g *Gateway) readRegion(ctx context.Context, a WindowArgs, roi []int, mode string) (vision.Observation, error) {
	if a == (WindowArgs{}) {
		return g.engine.Read(ctx, roi, mode)
	}
	if roi != nil {
		return vision.Observation{}, errors.New("choose roi or a window, not both")
	}
	if a.WindowID == nil || a.Revision == nil {
		return vision.Observation{}, errors.New("window_id and layout_revision required together")
	}
	sel := layout.Selection{WindowID: *a.WindowID, Revision: *a.Revision}
	if a.Region != nil {
		if *a.Region == "" {
			return vision.Observation{}, errors.New("empty window region")
		}
		sel.Region = *a.Region
	}
	return g.engine.ReadWindow(ctx, sel, mode)
}
