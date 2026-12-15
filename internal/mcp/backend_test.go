package mcp

import (
	"context"
	"image"
	"testing"
	"time"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/kvm"
	"kvm-hub/internal/vision"
)

// This endpoint has no preview stream, V4L2 buffers, serial interface or
// lease API. A client only needs a status cache, samples and whole actions.
type endpoint struct {
	stamp    capture.Stamp
	reads    int
	requests []backend.Action
}

func (e *endpoint) Status() (capture.Stats, error) {
	return capture.Stats{Stamp: e.stamp, Last: time.Now(), Format: capture.Format{Width: 64, Height: 32}, Source: "fixture"}, nil
}
func (e *endpoint) Sample(ctx context.Context, after capture.Stamp, rgb bool) (capture.Sample, error) {
	s := capture.Sample{Stamp: e.stamp, At: time.Now()}
	if after != e.stamp {
		e.reads++
		s.Gray = image.NewGray(image.Rect(0, 0, 64, 32))
		s.Gray.Pix[0] = byte(e.stamp.Version * 40)
	}
	return s, ctx.Err()
}
func (*endpoint) State() kvm.State { return kvm.State{Ready: true} }
func (e *endpoint) Perform(ctx context.Context, a backend.Action) error {
	e.requests = append(e.requests, a)
	e.stamp.Version++
	return ctx.Err()
}

func TestSampleOnlyBackend(t *testing.T) {
	ctx := t.Context()
	e := &endpoint{stamp: capture.Stamp{Generation: 5, Version: 1}}
	v := vision.New(e, image.Rectangle{}, &desktop{})
	g := New(v, Options{Input: e})
	obs, err := v.Observe(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	origin := e.stamp
	const text = "a complete action"
	res, err := g.act(ctx, target{FrameID: obs.ID}, backend.Action{Kind: backend.ActionType, Text: text})
	if err != nil || !res.Acknowledged || !res.Evidence.Changed || len(e.requests) != 1 || e.reads != 2 {
		t.Fatal(res, err, e)
	}
	a := e.requests[0]
	if a.Stamp != origin || a.Size != image.Pt(64, 32) || a.Active != obs.Active.Rect() || a.Text != text || a.Kind != backend.ActionType || a.Principal != "mcp" || a.Seq != 1 {
		t.Fatal(a)
	}
}

func TestReconnectInvalidatesAction(t *testing.T) {
	ctx := t.Context()
	e := &endpoint{stamp: capture.Stamp{Generation: 5, Version: 1}}
	v := vision.New(e, image.Rectangle{}, &desktop{})
	g := New(v, Options{Input: e})
	obs, err := v.Observe(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Identical pixels and version, different stream.
	e.stamp.Generation++
	_, err = g.act(ctx, target{FrameID: obs.ID, Point: []int{12, 10}}, backend.Action{Kind: "click"})
	if err == nil || len(e.requests) != 0 || e.reads != 2 {
		t.Fatal(err, e)
	}
}
