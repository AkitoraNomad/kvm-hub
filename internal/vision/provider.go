// Package vision turns captured pixels into frame-relative observations.
// It has no dependency on the window system, MCP transport, or input devices.
package vision

import (
	"context"
	"image"
)

type Element struct {
	ID         string     `json:"element_id"`
	Kind       string     `json:"kind"`
	Text       string     `json:"text"`
	Bounds     Box        `json:"bounds"`
	Center     [2]int     `json:"center"`
	Normalized [2]float64 `json:"normalized"`
	Confidence float64    `json:"confidence"`
}

type PerceptionProvider interface {
	Name() string
	Recognize(context.Context, *image.Gray, image.Rectangle) ([]Element, error)
}

// BlockProvider optionally specializes for a single dense text region.
type BlockProvider interface {
	RecognizeBlock(context.Context, *image.Gray, image.Rectangle) ([]Element, error)
}
