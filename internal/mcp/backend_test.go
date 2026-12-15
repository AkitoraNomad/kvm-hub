package mcp

import (
	"context"
	"image"
	"testing"
	"testing/synctest"
	"time"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/backend/local"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/hid"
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
	if a.Stamp != origin || a.Size != image.Pt(64, 32) || a.Active != obs.Active.Rect() || a.Text != text || a.Kind != backend.ActionType || a.Principal != "mcp" || a.Session == "" || a.Seq != 1 {
		t.Fatal(a)
	}
}

type noopHID struct{}

func (noopHID) Command(cmd string) (string, error) {
	if cmd == "STATUS" {
		return "OK " + (hid.Status{USB: 1}).String(), nil
	}
	return "OK", nil
}

// Mirrors GUI stopService + startService: replacing Gateway while keeping the
// same long-lived local.Control must not reject the new Gateway's early actions.
func TestGatewayRestartContinuesInputOnSharedControl(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		e := &endpoint{stamp: capture.Stamp{Generation: 3, Version: 1}}
		ctrl := local.NewControl(e, noopHID{})
		defer ctrl.Close()
		synctest.Wait()

		runTwo := func() {
			v := vision.New(e, image.Rectangle{}, &desktop{})
			g := New(v, Options{Input: ctrl})
			defer g.cancelInput(true)
			for i := 0; i < 2; i++ {
				obs, err := v.Observe(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				res, err := g.act(ctx, target{FrameID: obs.ID, SkipWait: true, Point: []int{12, 10}}, backend.Action{Kind: backend.ActionClick})
				if err != nil || !res.Acknowledged {
					t.Fatalf("action %d failed: res=%+v err=%v", i+1, res, err)
				}
				synctest.Wait()
			}
		}

		runTwo() // Gateway #1 sends Seq 1, 2
		runTwo() // Gateway #2 restarts at Seq 1, 2 on the same local.Control
	})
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
