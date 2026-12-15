// Package backend defines the capability boundary between a KVM device owner
// (local host or future headless kvm-node) and its clients (rich desktop AI/MCP
// workstation or thin web remote-control client).
//
// In-process implementations share zero-copy frame references; all action kinds,
// error classes, freshness windows, and principal/sequence fields are structured
// so a remote transport can serialize them without cross-host clock assumptions.
package backend

import (
	"context"
	"errors"
	"image"
	"time"

	"kvm-hub/internal/capture"
	"kvm-hub/internal/kvm"
)

// ActionKind identifies one atomic HID gesture accepted by Actions.Perform.
type ActionKind string

const (
	ActionMove        ActionKind = "move"
	ActionClick       ActionKind = "click"
	ActionDoubleClick ActionKind = "double_click"
	ActionRightClick  ActionKind = "right_click"
	ActionScroll      ActionKind = "scroll"
	ActionDrag        ActionKind = "drag"
	ActionType        ActionKind = "type"
	ActionKey         ActionKind = "key"
)

func (k ActionKind) Valid() bool {
	switch k {
	case ActionMove, ActionClick, ActionDoubleClick, ActionRightClick, ActionScroll, ActionDrag, ActionType, ActionKey:
		return true
	default:
		return false
	}
}

// ErrorCode classifies backend failures for deterministic client handling over
// local or networked transports.
type ErrorCode string

const (
	ErrInvalidInput      ErrorCode = "invalid_input"
	ErrStaleFrame        ErrorCode = "stale_frame"
	ErrControlBusy       ErrorCode = "control_busy"
	ErrCanceled          ErrorCode = "canceled"
	ErrDuplicateSeq      ErrorCode = "duplicate_seq"
	ErrLeaseRevoked      ErrorCode = "lease_revoked"
	ErrDeliveryUncertain ErrorCode = "delivery_uncertain"
	ErrUnauthorized      ErrorCode = "unauthorized" // reserved for remote node authorization
)

// Error pairs a machine-readable ErrorCode with a human-readable message.
type Error struct {
	Code    ErrorCode
	Message string
	Err     error
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return string(e.Code)
}

func (e *Error) Unwrap() error { return e.Err }

// CodeOf extracts the structured ErrorCode from err, or "" if unclassified.
func CodeOf(err error) ErrorCode {
	var be *Error
	if errors.As(err, &be) {
		return be.Code
	}
	return ""
}

// IsCode reports whether err carries the given backend ErrorCode.
func IsCode(err error, code ErrorCode) bool {
	return CodeOf(err) == code
}

// SafeToRetry reports whether an error failed strictly before touching HID and
// can be retried after resolving the precondition. DuplicateSeq, DeliveryUncertain
// and LeaseRevoked are never safe to retry automatically.
func SafeToRetry(err error) bool {
	switch CodeOf(err) {
	case ErrInvalidInput, ErrStaleFrame, ErrControlBusy, ErrUnauthorized, ErrCanceled:
		return true
	default:
		return false
	}
}

// SampleSpec requests detached pixels for either the full active frame (ROI empty)
// or a cropped subregion. Remote nodes use ROI to deliver sharp lossless crops for
// desktop OCR or thin web-client inspection without streaming raw full-frame video.
type SampleSpec struct {
	After capture.Stamp
	ROI   image.Rectangle
	Color bool
}

// Frames is sufficient for headless observations. Status must be a cached,
// non-blocking read. Sample returns detached pixels or an unchanged stamp.
type Frames interface {
	Status() (capture.Stats, error)
	Sample(ctx context.Context, after capture.Stamp, rgb bool) (capture.Sample, error)
}

// RegionFrames is an optional capability for backends that can crop or encode
// a requested ROI at the source (such as a remote kvm-node).
type RegionFrames interface {
	Frames
	SampleRegion(ctx context.Context, spec SampleSpec) (capture.Sample, error)
}

// Video adds the preview fast path. Latest transfers one frame reference,
// without copying pixels. Run belongs to a single stream and ends on cancel.
type Video interface {
	Frames
	Latest(after uint64) (*capture.Frame, uint64)
	Run(ctx context.Context, cfg capture.Config, dedup bool, notify func())
}

// Manual is the interactive path used by desktop and thin web remote-control
// clients. Calls enqueue input without waiting on the UI thread.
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
// Points are in capture pixels. Freshness is enforced strictly against the
// device owner's monotonic clock via Stamp and relative MaxAge (never a client
// wall clock). Principal identifies the caller for arbitration/audit, Session
// scopes monotonic Seq to a non-reusable client session, and Seq (>0) enables
// duplicate/out-of-order rejection once the input lease is acquired.
type Action struct {
	Kind                 ActionKind
	Principal            string        // caller identity (e.g. "mcp", "web/user"); defaults to "mcp"
	Session              string        // optional non-reusable client session ID scoping Seq
	Seq                  uint64        // optional monotonic per-(Principal, Session) sequence (>0 enables dedup/order check)
	Stamp                capture.Stamp // node-issued stream generation and frame version
	MaxAge               time.Duration // optional relative freshness limit against node clock (0 = default capture.FreshLimit)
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
		return &Error{Code: ErrInvalidInput, Message: "expected 1..10 scroll steps on either axis"}
	}
	if a.ShiftWheel && y != 0 {
		return &Error{Code: ErrInvalidInput, Message: "shift_wheel requires horizontal only"}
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

// HardwareAdmin covers host-local device enumeration and configuration.
// Remote desktop and thin web clients depend only on Frames/Video/Control,
// never on local hardware enumeration.
type HardwareAdmin interface {
	Devices() []capture.Device
	Modes(path, format string) []capture.Mode
	Ports() []string
	DisplayNode(path string) string
}

// Provider is injected by the host executable. Local GUI settings enumerate
// the same device owner that opens the video and control sessions.
type Provider interface {
	HardwareAdmin
	NewVideo() Video
	OpenControl(frames Frames, port string, requireIdle bool) (Control, error)
}
