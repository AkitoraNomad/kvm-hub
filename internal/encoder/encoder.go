// Package encoder defines hardware video encoding interfaces for kvm-node.
package encoder

import (
	"context"
	"fmt"
	"time"

	"kvm-hub/internal/capture"
)

type Codec string

const (
	CodecH264 Codec = "h264"
	CodecH265 Codec = "h265"
)

func (c Codec) Valid() bool {
	return c == CodecH264 || c == CodecH265
}

func (c Codec) MimeType() string {
	switch c {
	case CodecH265:
		return "video/H265"
	default:
		return "video/H264"
	}
}

type Config struct {
	Codec   Codec
	Width   int
	Height  int
	FPS     int
	Bitrate int
	GOP     int
}

func (c Config) Validate() error {
	if !c.Codec.Valid() {
		return fmt.Errorf("unsupported codec %q (expected h264 or h265)", c.Codec)
	}
	if c.Width < 96 || c.Height < 64 || c.Width%2 != 0 || c.Height%2 != 0 {
		return fmt.Errorf("invalid encoder dimensions %dx%d", c.Width, c.Height)
	}
	if c.FPS < 1 || c.FPS > 120 {
		return fmt.Errorf("invalid encoder fps %d", c.FPS)
	}
	if c.Bitrate < 200_000 || c.Bitrate > 50_000_000 {
		return fmt.Errorf("invalid encoder bitrate %d", c.Bitrate)
	}
	return nil
}

// Packet is one Annex-B encoded access unit (NAL units prefixed with 00 00 00 01).
type Packet struct {
	Data       []byte
	Duration   time.Duration
	KeyFrame   bool
	EncodeTime time.Duration
	Generation uint64
	Version    uint64
}

type Encoder interface {
	Encode(ctx context.Context, frame *capture.Frame, forceIDR bool) (Packet, error)
	Config() Config
	Close() error
}

type Factory func(Config) (Encoder, error)
