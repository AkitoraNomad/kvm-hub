package local

import (
	"context"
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
	a := backend.Action{Kind: "drag", Stamp: f.stats.Stamp, CheckedAt: f.stats.Last, Size: image.Pt(64, 32), Active: image.Rect(2, 2, 62, 30), Point: image.Pt(2, 2), End: image.Pt(61, 29)}
	return f, c, a
}

func TestRejectInvalidActionBeforeLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, c, a := setup(t)
		defer c.Close()
		for _, change := range []func(*backend.Action){
			func(a *backend.Action) { a.Stamp.Generation++ },
			func(a *backend.Action) { a.Stamp.Version++ },
			func(a *backend.Action) { a.Size.X++ },
			func(a *backend.Action) { a.CheckedAt = a.CheckedAt.Add(-time.Second) },
			func(a *backend.Action) { a.CheckedAt = a.CheckedAt.Add(time.Second) },
			func(a *backend.Action) { a.End.X = 62 },
			func(a *backend.Action) { a.Kind = "type"; a.Text = "a\n" },
			func(a *backend.Action) { a.Kind = "scroll"; a.Horizontal = 11 },
			func(a *backend.Action) { a.Kind = "scroll"; a.Vertical = 1; a.Horizontal = 1; a.ShiftWheel = true },
		} {
			b := a
			change(&b)
			if err := c.Perform(t.Context(), b); err == nil {
				t.Fatalf("accepted %+v", b)
			}
		}
		synctest.Wait()
		if len(f.lines) != 0 {
			t.Fatal(f.lines)
		}
		id, err := c.Acquire("local")
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Perform(t.Context(), a); err == nil || c.State().Lease != id {
			t.Fatal("manual lease disturbed")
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
		a.Kind, a.Text = "type", "aB"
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
		a.Kind, a.ShiftWheel, a.Horizontal = "scroll", true, -4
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
