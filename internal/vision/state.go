package vision

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// A scope owns one pixel baseline and a short text-only revision history.
// IDs never carry over across streams, layouts or different coordinate spaces.
type scope struct {
	generation    uint64
	width, height int
	active, roi   Box
	mode          string
}

func (o Observation) scope() scope {
	return scope{o.Generation, o.Width, o.Height, o.Active, o.ROI, o.Mode}
}

const maxScopes = 4
const maxRevisions = 8

type entry struct {
	key      scope
	sample   Sample
	versions []Observation // newest first; immutable after publication
}

func (e *entry) latest() Observation { return e.versions[0] }

func (v *Engine) lookup(key scope) *entry {
	v.mu.RLock()
	defer v.mu.RUnlock()
	for _, e := range v.cache {
		if e.key == key {
			return e
		}
	}
	return nil
}

// Match nearby lines one-to-one. New text at the same position must get a
// new ID. Never use these IDs to bypass the single-use input observation.
func (v *Engine) identify(items, prior []Element) {
	used := make([]bool, len(prior))
	for i, item := range items {
		best, dist := -1, int(^uint(0)>>1)
		for j, old := range prior {
			if used[j] || item.Kind != old.Kind || item.Text != old.Text {
				continue
			}
			dx, dy := item.Center[0]-old.Center[0], item.Center[1]-old.Center[1]
			d := dx*dx + dy*dy
			radius := min(48, max(12, item.Bounds.Rect().Dy()*2))
			if d <= radius*radius && d < dist {
				best, dist = j, d
			}
		}
		if best >= 0 {
			used[best] = true
			items[i].ID = prior[best].ID
		} else {
			v.elementSerial++
			items[i].ID = fmt.Sprintf("e%x", v.elementSerial)
		}
	}
}

func equalElement(a, b Element) bool {
	// Tiny score fluctuations should not create a new revision. Preserve
	// the exact confidence on both sides of the input eligibility threshold.
	return a.ID == b.ID && a.Bounds == b.Bounds && a.Text == b.Text && a.Kind == b.Kind &&
		int(a.Confidence*100) == int(b.Confidence*100) && (a.Confidence >= .6) == (b.Confidence >= .6)
}

func (v *Engine) publish(s Sample, o Observation, base *entry, epoch uint64) (Observation, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if epoch != v.epoch {
		return Observation{}, errors.New("observation session ended")
	}
	v.serial++
	o.ID = fmt.Sprintf("%s.%d", s.ID, v.serial)
	v.cache = slices.DeleteFunc(v.cache, func(e *entry) bool { return e.key.generation != s.Gen || e.key == o.scope() })
	if o.Mode != "diff" {
		var prior Observation
		var history []Observation
		if base != nil {
			prior = base.latest()
			history = base.versions
		}
		if !o.Cached {
			v.identify(o.Elements, prior.Elements)
		}
		if base != nil && prior.Truncated == o.Truncated && (o.Cached || slices.EqualFunc(o.Elements, prior.Elements, equalElement)) {
			o.Revision = prior.Revision
			history = history[1:]
		} else {
			o.Revision = fmt.Sprintf("%s-r%x", v.prefix, v.serial)
		}
		versions := append([]Observation{o}, history[:min(len(history), maxRevisions-1)]...)
		if len(v.cache) >= maxScopes {
			v.cache = slices.Delete(v.cache, 0, 1)
		}
		v.cache = append(v.cache, &entry{o.scope(), s, versions})
	}
	v.claimed = false
	v.last = &record{s, o, time.Now()}
	return o, nil
}

// Delta contains the changes to apply to a client's view. Reset requires
// replacing the view, including after a lost baseline or a device restart.
type Delta struct {
	Current Observation
	Updated []Element
	Removed []string
	Reset   bool
}

func (v *Engine) Changes(ctx context.Context, roi []int, mode, since string) (Delta, error) {
	if mode == "diff" {
		return Delta{}, errors.New("text revisions require sparse or block OCR")
	}
	o, err := v.Read(ctx, roi, mode)
	if err != nil {
		return Delta{}, err
	}
	d := Delta{Current: o}
	e := v.lookup(o.scope())
	if e != nil && since != "" {
		for _, old := range e.versions {
			if old.Revision != since {
				continue
			}
			before := make(map[string]Element, len(old.Elements))
			for _, el := range old.Elements {
				before[el.ID] = el
			}
			for _, el := range o.Elements {
				if !equalElement(el, before[el.ID]) {
					d.Updated = append(d.Updated, el)
				}
				delete(before, el.ID)
			}
			for _, el := range old.Elements {
				if _, ok := before[el.ID]; ok {
					d.Removed = append(d.Removed, el.ID)
				}
			}
			return d, nil
		}
	}
	d.Reset = true
	d.Updated = o.Elements
	return d, nil
}

type Match struct {
	FrameID  string
	Revision string
	Element  Element
	TimedOut bool
}

type TextCondition struct {
	ROI          []int
	Query        string
	IgnoreSpaces bool
	Timeout      time.Duration
}

func (c TextCondition) normalize(text string) string {
	text = strings.ToLower(strings.TrimSpace(text))
	if c.IgnoreSpaces {
		return strings.Join(strings.Fields(text), "")
	}
	return text
}

// WaitFor keeps polling local. A static capture version needs neither a
// new pixel buffer nor another OCR call.
func (v *Engine) WaitFor(parent context.Context, c TextCondition) (Match, error) {
	q := c.normalize(c.Query)
	timeout := c.Timeout
	if q == "" || len(c.Query) > 512 || timeout <= 0 || timeout > 60*time.Second {
		return Match{}, errors.New("expected query of 1..512 bytes and timeout of 1..60000 ms")
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	var previous uint64
	var gen uint64
	for {
		if parent.Err() != nil {
			return Match{}, parent.Err()
		}
		if ctx.Err() != nil {
			return Match{TimedOut: true}, nil
		}
		changed := gen == 0
		if !changed && v.feed != nil {
			st := v.Status()
			if !st.Online || st.Generation != gen {
				return Match{}, errors.New("stream changed while waiting")
			}
			f, version := v.feed.Latest(previous)
			if f != nil {
				f.Release()
			}
			changed = previous != version
		}
		if changed {
			o, err := v.Observe(ctx, c.ROI)
			if parent.Err() != nil {
				return Match{}, parent.Err()
			}
			if ctx.Err() != nil {
				return Match{TimedOut: true}, nil
			}
			if err != nil {
				return Match{}, err
			}
			if gen != 0 && gen != o.Generation {
				return Match{}, errors.New("stream restarted while waiting")
			}
			gen = o.Generation
			previous = o.sourceVersion
			for _, el := range o.Elements {
				if el.Confidence >= .6 && strings.Contains(c.normalize(el.Text), q) {
					return Match{FrameID: o.ID, Revision: o.Revision, Element: el}, nil
				}
			}
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}
