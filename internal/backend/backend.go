// Package backend defines the boundary between a KVM device owner and its
// clients. Implementations may share memory; none of these types is a wire ABI.
package backend

import (
	"context"
	"errors"
	"image"
	"time"

	"kvm-hub/internal/capture"
	"kvm-hub/internal/kvm"
)

// Frames is sufficient for headless observations. Status must be a cached,
// non-blocking read. Sample returns detached pixels or an unchanged stamp.
type Frames interface {
	Status() (capture.Stats, error)
	Sample(ctx context.Context, after capture.Stamp, rgb bool) (capture.Sample, error)
}

// Video adds the preview fast path. Latest transfers one frame reference,
// without copying pixels. Run belongs to a single stream and ends on cancel.
type Video interface {
	Frames
	Latest(after uint64) (*capture.Frame, uint64)
	Run(ctx context.Context, cfg capture.Config, dedup bool, notify func())
}

// Manual is the interactive path. Calls enqueue input and do not wait for
// serial acknowledgements or network round trips on the UI thread.
type Manual interface {
	State() kvm.State
	Acquire(owner string) (kvm.Lease, error)
	Heartbeat(kvm.Lease) bool
	ReleaseLease(kvm.Lease)
	Pointer(id kvm.Lease, x, y int) error
	Button(id kvm.Lease, b kvm.Button, down bool, x, y int) error
	Wheel(id kvm.Lease, x, y, vertical, horizontal int) error
	Key(id kvm.Lease, code int, down bool) error
	Chord(id kvm.Lease, keys string) error
}

// MaxText is the number of US keyboard taps in one action. Each tap is
// a separate command and remains subject to the firmware line limit.
const MaxText = 192

// Action is one operation against the frame checked immediately before input.
// Points are in capture pixels. Neither a serial command nor a pixel buffer
// crosses the boundary. CheckedAt is the local receipt time, not a wire clock.
type Action struct {
	Kind                 string
	Stamp                capture.Stamp
	CheckedAt            time.Time
	Size                 image.Point
	Active               image.Rectangle
	Point, End           image.Point
	Horizontal, Vertical int
	ShiftWheel           bool // horizontal motion via Shift and a vertical wheel event
	Text, Keys           string
}

// ValidateScroll is shared by the gateway (before consuming a frame ID)
// and the device owner (before taking an input lease).
func (a Action) ValidateScroll() error {
	x, y := a.Horizontal, a.Vertical
	if x < -10 || x > 10 || y < -10 || y > 10 || x == 0 && y == 0 {
		return errors.New("expected 1..10 scroll steps on either axis")
	}
	if a.ShiftWheel && y != 0 {
		return errors.New("shift_wheel requires horizontal only")
	}
	return nil
}

// Actions runs an entire gesture under one device-side lease. Cancellation
// revokes that lease only. Delivery errors must never be retried automatically.
type Actions interface {
	State() kvm.State
	Perform(context.Context, Action) error
}

type Control interface {
	Manual
	Actions
	Close()
}

// BLEPairer is optional. Pairing uses the open wired control channel and
// returns the port URI and whether an existing pairing was reused.
// The active transport is unchanged.
type BLEPairer interface {
	PairBLE(context.Context) (port string, existing bool, err error)
}

// Provider is injected by the executable. GUI settings enumerate the same
// device owner that opens the streams.
type Provider interface {
	Devices() []capture.Device
	Modes(path, format string) []capture.Mode
	Ports() []string
	DisplayNode(path string) string
	NewVideo() Video
	OpenControl(frames Frames, port string, requireIdle bool) (Control, error)
}
