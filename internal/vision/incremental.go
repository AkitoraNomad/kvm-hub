package vision

import (
	"context"
	"image"
	"slices"
)

// Horizontal strips keep complete words together. Expand dirty rows to
// include neighboring glyphs and whole prior lines. When a region is busy,
// one full OCR pass is cheaper and avoids stitching many partial results.
func dirtyBands(a, b *image.Gray, r image.Rectangle, old []Element) []image.Rectangle {
	const step = 32
	const pad = 24
	var bands []image.Rectangle
	for y := r.Min.Y; y < r.Max.Y; y += step {
		tile := image.Rect(r.Min.X, y, r.Max.X, min(y+step, r.Max.Y))
		if samePixels(a, b, tile) {
			continue
		}
		band := tile.Inset(-pad).Intersect(r)
		// An overlap can pull in another previously recognized line.
		for {
			before := band
			for _, el := range old {
				bounds := el.Bounds.Rect()
				if bounds.Overlaps(band) {
					band = band.Union(bounds.Inset(-2)).Intersect(r)
				}
			}
			if before == band {
				break
			}
		}
		for len(bands) > 0 && bands[len(bands)-1].Max.Y >= band.Min.Y {
			band = band.Union(bands[len(bands)-1])
			bands = bands[:len(bands)-1]
		}
		bands = append(bands, band)
	}
	height := 0
	for _, b := range bands {
		height += b.Dy()
	}
	if len(bands) > 2 || height*2 >= r.Dy() {
		return []image.Rectangle{r}
	}
	return bands
}

func (v *Engine) recognize(ctx context.Context, g *image.Gray, r image.Rectangle, mode string, base *entry) ([]Element, []Box, error) {
	if mode == "block" {
		if p, ok := v.provider.(BlockProvider); ok {
			items, err := p.RecognizeBlock(ctx, g, r)
			return items, nil, err
		}
	}
	if base == nil || base.latest().Truncated || mode == "block" || r.Dy() < 192 {
		items, err := v.provider.Recognize(ctx, g, r)
		return items, nil, err
	}
	old := base.latest().Elements
	bands := dirtyBands(base.sample.Gray, g, r, old)
	if len(bands) == 1 && bands[0] == r {
		items, err := v.provider.Recognize(ctx, g, r)
		return items, nil, err
	}
	var items []Element
	for _, el := range old {
		if !slices.ContainsFunc(bands, func(b image.Rectangle) bool { return b.Overlaps(el.Bounds.Rect()) }) {
			items = append(items, el)
		}
	}
	var regions []Box
	for _, band := range bands {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		fresh, err := v.provider.Recognize(ctx, g, band)
		if err != nil {
			return nil, nil, err
		}
		for _, el := range fresh {
			if el.Bounds.Rect().In(band) {
				items = append(items, el)
			}
		}
		regions = append(regions, box(band))
	}
	slices.SortStableFunc(items, func(a, b Element) int {
		if a.Bounds[1] != b.Bounds[1] {
			return a.Bounds[1] - b.Bounds[1]
		}
		return a.Bounds[0] - b.Bounds[0]
	})
	return items, regions, nil
}
