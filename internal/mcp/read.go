package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"kvm-hub/internal/vision"
)

type readRequest struct {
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
		o, e := g.engine.Read(ctx, a.ROI, a.Mode)
		if e != nil {
			return reading{}, e
		}
		return compact(o, a), nil
	})
}
