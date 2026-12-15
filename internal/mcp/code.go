package mcp

import (
	"context"
	"errors"
	"time"

	"kvm-hub/internal/codeview"
	"kvm-hub/internal/vision"
)

type codeRequest struct {
	WindowArgs
	ROI     []int  `json:"roi,omitempty" jsonschema:"Editor text only, [left,top,right,bottom]. Exclude line numbers and side panels."`
	Section string `json:"section,omitempty" jsonschema:"all (default), types, methods or dependencies (imports and explicit fields)"`
	Limit   int    `json:"limit,omitempty" jsonschema:"Maximum total declarations. Default 40, maximum 256."`
}

type outline struct {
	FrameID   string         `json:"frame_id"`
	Types     []string       `json:"types,omitempty"`
	Methods   []string       `json:"methods,omitempty"`
	Repairs   []methodRepair `json:"method_repairs,omitempty"`
	Imports   []string       `json:"imports,omitempty"`
	Fields    []string       `json:"fields,omitempty"`
	Truncated bool           `json:"truncated,omitempty"`
	Hint      string         `json:"hint,omitempty"`
}

type methodRepair struct {
	Index int    `json:"index"`
	Raw   string `json:"raw"`
}

func summarize(o vision.Observation, section string, limit int) outline {
	out := outline{FrameID: o.ID, Truncated: o.Truncated}
	remaining := limit
	for _, el := range o.Elements {
		if el.Confidence < .6 {
			continue
		}
		d, inferred := codeview.OutlineLine(el.Text)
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
		if inferred {
			out.Repairs = append(out.Repairs, methodRepair{Index: len(out.Methods), Raw: el.Text})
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
	Name    string `json:"name" jsonschema:"Java identifier or filename including .java"`
	Match   string `json:"match,omitempty" jsonschema:"exact (default) or ocr for tentative near matches of names at least 6 characters long"`
	ROI     []int  `json:"roi,omitempty" jsonschema:"Editor text or one filename label, [left,top,right,bottom]"`
	After   string `json:"after_frame_id,omitempty" jsonschema:"Latest pre-action observation ID. Require a new declaration or label, not just presence."`
	Timeout int    `json:"timeout_ms,omitempty" jsonschema:"1..60000 milliseconds. Default 5000."`
}

type symbolResult struct {
	Status     string             `json:"status"`
	FrameID    string             `json:"frame_id,omitempty"`
	Evidence   string             `json:"evidence,omitempty"`
	Confidence int                `json:"confidence_pct,omitempty"`
	Observed   string             `json:"observed_name,omitempty"`
	Distance   *codeview.Distance `json:"distance,omitempty"`
	InBaseline bool               `json:"in_baseline,omitempty"`
}

func (a symbolRequest) rank(line string) int {
	d := codeview.Java(line)
	if d.Kind != a.Kind {
		return -1
	}
	if d.Name == a.Name {
		return 0
	}
	if a.Match == "ocr" {
		if diff, ok := codeview.Candidate(a.Kind, a.Name, d.Name); ok {
			// The raw distance is capped at six. Prefer fewer edits after folding.
			return 1 + diff.Folded*7 + diff.Raw
		}
	}
	return -1
}

func (a symbolRequest) result(m vision.Match) symbolResult {
	if m.Ambiguous {
		return symbolResult{Status: "ambiguous", InBaseline: m.AlreadyVisible}
	}
	if m.TimedOut {
		return symbolResult{Status: "timed_out"}
	}
	d := codeview.Java(m.Element.Text)
	if d.Name != a.Name {
		diff, _ := codeview.Candidate(a.Kind, a.Name, d.Name)
		return symbolResult{Status: "candidate", Evidence: d.Signature, Confidence: int(m.Element.Confidence * 100), Observed: d.Name, Distance: &diff, InBaseline: m.AlreadyVisible}
	}
	if m.AlreadyVisible {
		return symbolResult{Status: "already_visible"}
	}
	status := "visible"
	if a.After != "" {
		status = "appeared"
	}
	return symbolResult{Status: status, FrameID: m.FrameID, Evidence: d.Signature, Confidence: int(m.Element.Confidence * 100)}
}

func (g *Gateway) addCode() {
	tool(g, "kvm_code", "Compact visible Java OCR outline. Single-line declarations only. Check method_repairs for inferred signatures and raw text (zero-based method index).", true, func(ctx context.Context, a codeRequest) (outline, error) {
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
		o, err := g.readRegion(ctx, a.WindowArgs, a.ROI, "block")
		if err != nil {
			return outline{}, err
		}
		return summarize(o, a.Section, a.Limit), nil
	})
	tool(g, "kvm_wait_symbol", "Wait for a Java declaration or .java label. Use after_frame_id before any further read. With match=ocr, candidate and ambiguous require re-observation and do not confirm navigation.", true, func(ctx context.Context, a symbolRequest) (symbolResult, error) {
		if a.Match != "" && a.Match != "exact" && a.Match != "ocr" {
			return symbolResult{}, errors.New("match must be exact or ocr")
		}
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
			Rank: a.rank,
		})
		if err != nil {
			return symbolResult{}, err
		}
		return a.result(match), nil
	})
}
