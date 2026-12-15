// Package local owns V4L2, serial and BLE devices on this host.
package local

import (
	"context"
	"errors"
	"path/filepath"
	"sync"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/hid"
	"kvm-hub/internal/kvm"
)

type Provider struct{}

var _ backend.Provider = Provider{}

func (Provider) Devices() []capture.Device                { return capture.Devices() }
func (Provider) Modes(path, format string) []capture.Mode { return capture.Modes(path, format) }
func (Provider) DefaultPort() string                      { return hid.DefaultPort() }
func (Provider) Ports() []string                          { return append(hid.Ports(), hid.BLEPorts()...) }
func (Provider) DisplayNode(path string) string {
	if path == "" {
		return ""
	}
	if node, err := filepath.EvalSymlinks(path); err == nil {
		return node
	}
	return filepath.Base(path)
}

func (Provider) NewVideo() backend.Video { return &capture.Feed{} }

func (Provider) OpenControl(frames backend.Frames, port string, requireIdle bool) (backend.Control, error) {
	b, err := hid.OpenDevice(port)
	if err != nil {
		return nil, err
	}
	if requireIdle {
		st, err := hid.ReadStatus(b)
		if err != nil || st.USB != 1 || !st.Released() {
			b.Close()
			if err != nil {
				return nil, err
			}
			return nil, &backend.Error{Code: backend.ErrControlBusy, Message: "USB not ready or input already held"}
		}
	}
	return NewControl(frames, b), nil
}

// Control embeds the existing session so manual input keeps its coalescing
// queue and does not go through the higher-level action executor.
type Control struct {
	*kvm.Session
	frames  backend.Frames
	device  hid.Device
	seqMu   sync.Mutex
	lastSeq map[string]uint64
}

// NewControl takes ownership of the device. The video source is borrowed.
func NewControl(frames backend.Frames, dev hid.Device) *Control {
	return &Control{Session: kvm.NewSession(dev), frames: frames, device: dev}
}

func (c *Control) checkSeq(principal string, seq uint64) error {
	if seq == 0 {
		return nil
	}
	c.seqMu.Lock()
	defer c.seqMu.Unlock()
	if c.lastSeq == nil {
		c.lastSeq = make(map[string]uint64, 2)
	}
	if seq <= c.lastSeq[principal] {
		return &backend.Error{Code: backend.ErrStaleFrame, Message: "duplicate or out-of-order action sequence"}
	}
	c.lastSeq[principal] = seq
	return nil
}

func (c *Control) PairBLE(ctx context.Context) (string, bool, error) {
	uart, ok := c.device.(*hid.Bridge)
	if !ok {
		return "", false, errors.New("pairing requires a wired serial port")
	}
	if c.State().Lease != 0 {
		return "", false, &backend.Error{Code: backend.ErrControlBusy, Message: "release control before pairing"}
	}
	return hid.PairBLE(ctx, uart)
}

func (c *Control) Close() {
	c.Session.Close()
	if closer, ok := c.device.(interface{ Close() }); ok {
		closer.Close()
	}
}
