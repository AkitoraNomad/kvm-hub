package mcp

import (
	"context"
	"errors"
	"time"

	"kvm-hub/internal/codeview"
	"kvm-hub/internal/vision"
)

type codeRequest struct {
	ROI     []int  `json:"roi,omitempty" jsonschema:"Editor text only, [left,top,right,bottom]. Exclude line numbers and side panels."`
	Section string `json:"section,omitempty" jsonschema:"all (default), types, methods or dependencies (imports and explicit fields)"`
	Limit   int    `json:"limit,omitempty" jsonschema:"Maximum total declarations. Default 40, maximum 256."`
}

type outline struct {
	FrameID   string   `json:"frame_id"`
	Types     []string `json:"types,omitempty"`
	Methods   []string `json:"methods,omitempty"`
	Imports   []string `json:"imports,omitempty"`
	Fields    []string `json:"fields,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
	Hint      string   `json:"hint,omitempty"`
}

func summarize(o vision.Observation, section string, limit int) outline {
	out := outline{FrameID: o.ID, Truncated: o.Truncated}
	remaining := limit
	for _, el := range o.Elements {
		if el.Confidence < .6 {
			continue
		}
		d := codeview.Java(el.Text)
		var dst *[]string
		group := "dependencies"
		switch d.Kind {
		case "type":
			dst, group = &out.Types, "types"
		case "method":
			dst, group = &out.Methods, "methods"
		case "import":
			dst = &out.Imports
		case "field":
			dst = &out.Fields
		default:
			continue
		}
		if section != "all" && section != group {
			continue
		}
		if remaining == 0 {
			out.Truncated = true
			break
		}
		*dst = append(*dst, d.Signature)
		remaining--
	}
	if remaining == limit {
		out.Hint = "No matching visible declarations. Check the ROI with kvm_read."
	}
	return out
}

type symbolRequest struct {
	Kind    string `json:"kind" jsonschema:"type, method or file. For file use an isolated filename label ROI."`
	Name    string `json:"name" jsonschema:"Exact case-sensitive Java identifier or filename including .java"`
	ROI     []int  `json:"roi,omitempty" jsonschema:"Editor text or one filename label, [left,top,right,bottom]"`
	After   string `json:"after_frame_id,omitempty" jsonschema:"Latest pre-action observation ID. Require a new declaration or label, not just presence."`
	Timeout int    `json:"timeout_ms,omitempty" jsonschema:"1..60000 milliseconds. Default 5000."`
}

type symbolResult struct {
	Status     string `json:"status"`
	FrameID    string `json:"frame_id,omitempty"`
	Evidence   string `json:"evidence,omitempty"`
	Confidence int    `json:"confidence_pct,omitempty"`
}

func (g *Gateway) addCode() {
	tool(g, "kvm_code", "Compact visible Java OCR outline. Single-line declarations only, no bodies or field initializers. Inferred text, not a complete project or dependency graph.", true, func(ctx context.Context, a codeRequest) (outline, error) {
		if a.Section == "" {
			a.Section = "all"
		}
		switch a.Section {
		case "all", "types", "methods", "dependencies":
		default:
			return outline{}, errors.New("expected all, types, methods or dependencies")
		}
		if a.Limit == 0 {
			a.Limit = 40
		}
		if a.Limit < 1 || a.Limit > 256 {
			return outline{}, errors.New("limit must be 1..256")
		}
		o, err := g.engine.Read(ctx, a.ROI, "block")
		if err != nil {
			return outline{}, err
		}
		return summarize(o, a.Section, a.Limit), nil
	})
	tool(g, "kvm_wait_symbol", "Wait for an exact visible Java declaration or isolated .java label. Pass after_frame_id before any further read to distinguish appeared from already_visible. OCR cannot verify focus or the active tab.", true, func(ctx context.Context, a symbolRequest) (symbolResult, error) {
		if !codeview.ValidTarget(a.Kind, a.Name) {
			return symbolResult{}, errors.New("expected type or method with a Java identifier, or file with a .java filename")
		}
		if a.Timeout == 0 {
			a.Timeout = 5000
		}
		if a.Timeout < 1 || a.Timeout > 60000 {
			return symbolResult{}, errors.New("timeout must be 1..60000 ms")
		}
		mode := "block"
		if a.Kind == "file" {
			if len(a.ROI) != 4 {
				return symbolResult{}, errors.New("file requires a single label ROI")
			}
			mode = ""
		}
		match, err := g.engine.WaitElement(ctx, vision.ElementCondition{
			ROI: a.ROI, Mode: mode, Timeout: time.Duration(a.Timeout) * time.Millisecond, AfterFrameID: a.After,
			Matches: func(line string) bool {
				d := codeview.Java(line)
				return d.Kind == a.Kind && d.Name == a.Name
			},
		})
		if err != nil {
			return symbolResult{}, err
		}
		if match.AlreadyVisible {
			return symbolResult{Status: "already_visible"}, nil
		}
		if match.TimedOut {
			return symbolResult{Status: "timed_out"}, nil
		}
		status := "visible"
		if a.After != "" {
			status = "appeared"
		}
		return symbolResult{Status: status, FrameID: match.FrameID, Evidence: codeview.Java(match.Element.Text).Signature, Confidence: int(match.Element.Confidence * 100)}, nil
	})
}
