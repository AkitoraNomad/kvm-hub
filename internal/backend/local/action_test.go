package local

import (
	"context"
	"errors"
	"image"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/hid"
)

// The executor must only need cached metadata, never pixel reads.
type fixture struct {
	stats  capture.Stats
	lines  []string
	onDown func()
	closed bool
}

func (f *fixture) Status() (capture.Stats, error) { return f.stats, nil }
func (*fixture) Sample(context.Context, capture.Stamp, bool) (capture.Sample, error) {
	panic("unnecessary pixel read")
}
func (f *fixture) Command(cmd string) (string, error) {
	if cmd == "STATUS" {
		return "OK " + (hid.Status{USB: 1}).String(), nil
	}
	f.lines = append(f.lines, cmd)
	if (cmd == "DOWN LEFT" || cmd == "KEYDOWN SHIFT") && f.onDown != nil {
		f.onDown()
	}
	return "OK", nil
}
func (f *fixture) Close() { f.closed = true }

func setup(t *testing.T) (*fixture, *Control, backend.Action) {
	t.Helper()
	f := &fixture{stats: capture.Stats{Format: capture.Format{Width: 64, Height: 32}, Stamp: capture.Stamp{Generation: 1, Version: 9}, Last: time.Now()}}
	c := NewControl(f, f)
	synctest.Wait()
	if !c.State().Ready {
		t.Fatal(c.State())
	}
	a := backend.Action{
		Kind:      backend.ActionDrag,
		Principal: "desktop-mcp",
		Stamp:     f.stats.Stamp,
		Size:      image.Pt(64, 32),
		Active:    image.Rect(2, 2, 62, 30),
		Point:     image.Pt(2, 2),
		End:       image.Pt(61, 29),
	}
	return f, c, a
}

func TestRejectInvalidActionBeforeLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, c, a := setup(t)
		defer c.Close()
		cases := []struct {
			mutate func(*backend.Action)
			code   backend.ErrorCode
		}{
			{func(a *backend.Action) { a.Stamp.Generation++ }, backend.ErrStaleFrame},
			{func(a *backend.Action) { a.Stamp.Version++ }, backend.ErrStaleFrame},
			{func(a *backend.Action) { a.Size.X++ }, backend.ErrStaleFrame},
			{func(a *backend.Action) { a.MaxAge = -time.Millisecond }, backend.ErrInvalidInput},
			{func(a *backend.Action) { a.End.X = 62 }, backend.ErrInvalidInput},
			{func(a *backend.Action) { a.Kind = "bogus" }, backend.ErrInvalidInput},
			{func(a *backend.Action) { a.Kind = backend.ActionType; a.Text = "a\n" }, backend.ErrInvalidInput},
			{func(a *backend.Action) { a.Kind = backend.ActionScroll; a.Horizontal = 11 }, backend.ErrInvalidInput},
			{func(a *backend.Action) { a.Kind = backend.ActionScroll; a.Vertical = 1; a.Horizontal = 1; a.ShiftWheel = true }, backend.ErrInvalidInput},
		}
		for _, tc := range cases {
			b := a
			tc.mutate(&b)
			err := c.Perform(t.Context(), b)
			if err == nil || !backend.IsCode(err, tc.code) || !backend.SafeToRetry(err) {
				t.Fatalf("expected code %s for %+v, got %v", tc.code, b, err)
			}
		}
		// Node-clock freshness limit: frame aged beyond MaxAge must fail as StaleFrame.
		f.stats.Last = time.Now().Add(-300 * time.Millisecond)
		b := a
		b.MaxAge = 200 * time.Millisecond
		if err := c.Perform(t.Context(), b); !backend.IsCode(err, backend.ErrStaleFrame) {
			t.Fatalf("expected StaleFrame for exceeded MaxAge, got %v", err)
		}
		f.stats.Last = time.Now()

		synctest.Wait()
		if len(f.lines) != 0 {
			t.Fatal(f.lines)
		}
		id, err := c.Acquire("local")
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Perform(t.Context(), a); !backend.IsCode(err, backend.ErrControlBusy) || !backend.SafeToRetry(err) || c.State().Lease != id {
			t.Fatalf("manual lease disturbed or wrong error: %v", err)
		}
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		if err := c.Perform(canceled, a); !backend.IsCode(err, backend.ErrCanceled) || !backend.SafeToRetry(err) || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected retryable ErrCanceled wrapping context.Canceled, got %v", err)
		}
	})
}

func TestActionSequenceDeduplication(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, c, a := setup(t)
		defer c.Close()
		a.Kind = backend.ActionMove
		a.Session = "sess-1"

		// ControlBusy before HID dispatch must NOT advance the sequence high-water mark.
		lease, err := c.Acquire("local")
		if err != nil {
			t.Fatal(err)
		}
		a.Seq = 1
		if err := c.Perform(t.Context(), a); !backend.IsCode(err, backend.ErrControlBusy) || !backend.SafeToRetry(err) {
			t.Fatalf("expected retryable ControlBusy, got %v", err)
		}
		c.ReleaseLease(lease)
		synctest.Wait()

		// Retrying the exact same Seq after the manual lease is released must succeed.
		if err := c.Perform(t.Context(), a); err != nil {
			t.Fatalf("retry with same seq after ControlBusy failed: %v", err)
		}
		synctest.Wait()

		// Duplicate and older sequences in the same session return non-retryable ErrDuplicateSeq.
		if err := c.Perform(t.Context(), a); !backend.IsCode(err, backend.ErrDuplicateSeq) || backend.SafeToRetry(err) {
			t.Fatalf("expected non-retryable DuplicateSeq for duplicate seq, got %v", err)
		}
		synctest.Wait()
		a.Seq = 10
		if err := c.Perform(t.Context(), a); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		a.Seq = 9
		if err := c.Perform(t.Context(), a); !backend.IsCode(err, backend.ErrDuplicateSeq) || backend.SafeToRetry(err) {
			t.Fatalf("expected non-retryable DuplicateSeq for older seq, got %v", err)
		}
		synctest.Wait()

		// A new session for the same principal starts a fresh sequence namespace (e.g. GUI service restart).
		a.Session = "sess-2"
		a.Seq = 1
		if err := c.Perform(t.Context(), a); err != nil {
			t.Fatalf("fresh session should accept seq=1, got %v", err)
		}
	})
}

func TestDragInterrupted(t *testing.T) {
	for _, name := range []string{"cancel", "reconnect", "stale"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, c, a := setup(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				f.onDown = func() {
					switch name {
					case "cancel":
						cancel()
					case "reconnect":
						f.stats.Generation++
					case "stale":
						f.stats.Last = time.Now().Add(-time.Second)
					}
				}
				err := c.Perform(ctx, a)
				synctest.Wait()
				if err == nil || c.State().Lease != 0 || !slices.Equal(f.lines, []string{"ABS 0 0", "DOWN LEFT", "RELEASE"}) {
					t.Fatal(err, c.State(), f.lines)
				}
				if !backend.IsCode(err, backend.ErrDeliveryUncertain) || backend.SafeToRetry(err) {
					t.Fatalf("expected non-retryable DeliveryUncertain, got %v", err)
				}
				if name == "cancel" && !errors.Is(err, context.Canceled) {
					t.Fatalf("expected mid-action cancel to wrap context.Canceled, got %v", err)
				}
				c.Close()
				if !f.closed {
					t.Fatal("device not closed")
				}
			})
		})
	}
}

func TestCompleteGesture(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, c, a := setup(t)
		defer c.Close()
		if err := c.Perform(t.Context(), a); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(f.lines) != 16 || !slices.Equal(f.lines[13:], []string{"ABS 32767 32767", "UP LEFT", "RELEASE"}) {
			t.Fatal(f.lines)
		}
		a.Kind, a.Text = backend.ActionType, "aB"
		if err := c.Perform(t.Context(), a); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if !slices.Equal(f.lines[16:], []string{"KEY A", "KEY SHIFT B", "RELEASE"}) {
			t.Fatal(f.lines)
		}
	})
}

func TestShiftWheelInterrupted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, c, a := setup(t)
		defer c.Close()
		a.Kind, a.ShiftWheel, a.Horizontal = backend.ActionScroll, true, -4
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f.onDown = cancel
		err := c.Perform(ctx, a)
		synctest.Wait()
		if err == nil || c.State().Lease != 0 || !slices.Equal(f.lines, []string{"ABS 0 0", "KEYDOWN SHIFT", "RELEASE"}) {
			t.Fatal(err, c.State(), f.lines)
		}
	})
}
