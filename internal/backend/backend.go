// Package backend defines the boundary between a KVM device owner and its
// clients. Implementations may share memory; none of these types is a wire ABI.
package backend

import (
	"context"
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
	Text, Keys           string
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
