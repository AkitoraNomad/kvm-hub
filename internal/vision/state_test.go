package vision

import (
	"context"
	"fmt"
	"image"
	"testing"
	"time"
)

type scene struct {
	lines []Element
	calls []image.Rectangle
}

func (p *scene) Name() string { return "scene" }
func (p *scene) Recognize(_ context.Context, _ *image.Gray, r image.Rectangle) ([]Element, error) {
	p.calls = append(p.calls, r)
	var out []Element
	for _, el := range p.lines {
		if el.Bounds.Rect().In(r) {
			out = append(out, el)
		}
	}
	return out, nil
}

func TestIncrementalRevisions(t *testing.T) {
	p := &scene{lines: []Element{{Text: "Open", Bounds: Box{5, 8, 90, 30}, Confidence: .95}, {Text: "Alpha", Bounds: Box{40, 505, 118, 538}, Confidence: .9}}}
	g := image.NewGray(image.Rect(0, 0, 800, 1080))
	v := New(nil, image.Rectangle{}, p)
	v.still = g
	changes := func(rev string) Delta {
		t.Helper()
		d, e := v.Changes(t.Context(), nil, "", rev)
		if e != nil {
			t.Fatal(e)
		}
		return d
	}
	first := changes("")
	if !first.Reset || len(first.Updated) != 2 {
		t.Fatal(first)
	}
	a, b := first.Updated[0].ID, first.Updated[1].ID
	if _, e := v.Observe(t.Context(), []int{0, 0, 100, 40}); e != nil {
		t.Fatal(e)
	}
	same := changes(first.Current.Revision)
	if !same.Current.Cached || same.Current.ID == first.Current.ID || same.Reset || len(same.Updated) > 0 || len(p.calls) != 2 {
		t.Fatal(same)
	}
	p.lines[1].Bounds = Box{45, 505, 123, 538}
	g.Pix[g.PixOffset(50, 509)] = 100
	moved := changes(first.Current.Revision)
	if len(moved.Updated) != 1 || moved.Updated[0].ID != b || len(moved.Removed) != 0 || moved.Current.Revision == first.Current.Revision {
		t.Fatal(moved)
	}
	if len(p.calls) != 3 || p.calls[2].Dy() > 128 || !p.lines[1].Bounds.Rect().In(p.calls[2]) || len(moved.Current.Refreshed) != 1 {
		t.Fatal(p.calls)
	}
	p.lines[1].Text = "Beta"
	g.Pix[g.PixOffset(90, 530)] = 255
	replaced := changes(first.Current.Revision)
	if replaced.Reset || len(replaced.Updated) != 1 || replaced.Updated[0].ID == b || len(replaced.Removed) != 1 || replaced.Removed[0] != b || replaced.Current.Elements[0].ID != a {
		t.Fatal(replaced)
	}
	p.lines = p.lines[:1]
	g.Pix[g.PixOffset(91, 530)] = 255
	gone := changes(replaced.Current.Revision)
	if len(gone.Updated) > 0 || len(gone.Removed) != 1 || gone.Removed[0] != replaced.Updated[0].ID {
		t.Fatal(gone)
	}
	if _, _, err := v.Claim(gone.Current.Revision); err == nil {
		t.Fatal("revision authorized input")
	}
	if _, _, err := v.Claim(gone.Current.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := v.Claim(gone.Current.ID); err == nil {
		t.Fatal("replay")
	}
	for i := 0; i < maxRevisions; i++ {
		g.Pix[i]++
		p.lines[0].Text = fmt.Sprint(i)
		changes("")
	}
	if d := changes(gone.Current.Revision); !d.Reset || len(d.Updated) != 1 {
		t.Fatal(d)
	}
	v.Forget()
	if len(v.cache) != 0 {
		t.Fatal("forgotten cache retained")
	}
	if d := changes(first.Current.Revision); !d.Reset || d.Updated[0].ID == a {
		t.Fatal(d)
	}
}

func TestScopeEviction(t *testing.T) {
	v := New(nil, image.Rectangle{}, &fake{})
	v.still = image.NewGray(image.Rect(0, 0, 120, 80))
	first, e := v.Observe(t.Context(), nil)
	if e != nil {
		t.Fatal(e)
	}
	for i := 1; i <= maxScopes; i++ {
		if _, e := v.Observe(t.Context(), []int{i, 0, 100, 80}); e != nil {
			t.Fatal(e)
		}
	}
	if len(v.cache) != maxScopes || v.lookup(first.scope()) != nil {
		t.Fatal("LRU eviction failed")
	}
}

func TestWaitFor(t *testing.T) {
	p := &scene{lines: []Element{{Text: "Hello", Bounds: Box{0, 0, 10, 10}, Confidence: .5}, {Text: "Hello World", Bounds: Box{0, 20, 20, 35}, Confidence: .95}}}
	v := New(nil, image.Rectangle{}, p)
	v.still = image.NewGray(image.Rect(0, 0, 40, 40))
	m, e := v.WaitFor(t.Context(), TextCondition{Query: "HELLO", Timeout: time.Second})
	if e != nil || m.Element.Text != "Hello World" || m.TimedOut || m.FrameID == "" {
		t.Fatal(m, e)
	}
	m, e = v.WaitFor(t.Context(), TextCondition{ROI: []int{0, 0, 15, 15}, Query: "Hello", Timeout: 250 * time.Millisecond})
	if e != nil || !m.TimedOut || m.FrameID != "" || len(p.calls) != 2 {
		t.Fatal(m, e, p.calls)
	}
	m, e = v.WaitFor(t.Context(), TextCondition{Query: "hel lo world", IgnoreSpaces: true, Timeout: time.Second})
	if e != nil || m.Element.Text != "Hello World" {
		t.Fatal(m, e)
	}
	m, e = v.WaitFor(t.Context(), TextCondition{Query: "Hello World", Mode: "block", Timeout: time.Second})
	if e != nil || m.TimedOut || v.current().obs.Mode != "block" {
		t.Fatal(m, e)
	}
	if _, e = v.WaitFor(t.Context(), TextCondition{Query: "Hello", Mode: "diff", Timeout: time.Second}); e == nil {
		t.Fatal("diff cannot satisfy a text wait")
	}
	m, e = v.WaitFor(t.Context(), TextCondition{Query: "hel lo world", Timeout: 10 * time.Millisecond})
	if e != nil || !m.TimedOut {
		t.Fatal(m, e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := v.WaitFor(ctx, TextCondition{Query: "Hello", Timeout: time.Second}); e != context.Canceled {
		t.Fatal(e)
	}
}

func TestBandFallback(t *testing.T) {
	a := image.NewGray(image.Rect(0, 0, 128, 1024))
	b := image.NewGray(a.Rect)
	for _, y := range []int{60, 360, 820} {
		b.Pix[y*b.Stride] = 1
	}
	bands := dirtyBands(a, b, a.Rect, nil)
	if len(bands) != 1 || bands[0] != a.Rect {
		t.Fatal(bands)
	}
}

type pausedProvider struct {
	started, resume chan struct{}
}

func (p pausedProvider) Name() string { return "paused" }
func (p pausedProvider) Recognize(ctx context.Context, _ *image.Gray, _ image.Rectangle) ([]Element, error) {
	close(p.started)
	select {
	case <-p.resume:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestDisconnectDuringRecognition(t *testing.T) {
	p := pausedProvider{make(chan struct{}), make(chan struct{})}
	v := New(nil, image.Rectangle{}, p)
	v.still = image.NewGray(image.Rect(0, 0, 40, 40))
	done := make(chan error, 1)
	go func() { _, err := v.Observe(t.Context(), nil); done <- err }()
	<-p.started
	v.Forget()
	close(p.resume)
	if err := <-done; err == nil {
		t.Fatal("accepted observation after disconnect")
	}
	if _, ok := v.Latest(); ok || len(v.cache) > 0 {
		t.Fatal("reintroduced private state after disconnect")
	}
}

func TestElementRanking(t *testing.T) {
	c := ElementCondition{Rank: func(s string) int { return map[string]int{"other": -1, "match": 0, "near": 1, "further": 3}[s] }}
	lines := []Element{{Text: "other", Confidence: .95}, {Text: "further", Confidence: .9}, {Text: "near", Confidence: .9}, {Text: "near", Confidence: .8}, {Text: "match", Confidence: .51}}
	if got, ok := c.pick(lines[:3], false, nil); !ok || got.Element.Text != "near" || got.Ambiguous {
		t.Fatal(got)
	}
	if got, ok := c.pick(lines, false, nil); !ok || !got.Ambiguous {
		t.Fatal(got)
	}
	if got, ok := c.pick(lines, false, func(el Element) bool { return el.Confidence > .85 }); !ok || got.Element.Text != "near" || got.Ambiguous {
		t.Fatal(got)
	}
	lines[4].Confidence = .95
	if got, ok := c.pick(lines, false, nil); !ok || got.Element.Text != "match" || got.Ambiguous {
		t.Fatal(got)
	}
}
