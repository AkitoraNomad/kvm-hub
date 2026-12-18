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
func (Provider) Ports() []string {
	ports := append(hid.GadgetPorts(), hid.Ports()...)
	return append(ports, hid.BLEPorts()...)
}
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

type seqKey struct {
	principal string
	session   string
}

type seqEntry struct {
	key seqKey
	seq uint64
}

const maxSeqSessions = 64

// Control embeds the existing session so manual input keeps its coalescing
// queue and does not go through the higher-level action executor.
type Control struct {
	*kvm.Session
	frames  backend.Frames
	device  hid.Device
	seqMu   sync.Mutex
	lastSeq []seqEntry // bounded LRU of high-water marks per (principal, session)
}

// NewControl takes ownership of the device. The video source is borrowed.
func NewControl(frames backend.Frames, dev hid.Device) *Control {
	return &Control{Session: kvm.NewSession(dev), frames: frames, device: dev}
}

func (c *Control) checkAndAdvanceSeq(principal, session string, seq uint64) error {
	if seq == 0 {
		return nil
	}
	key := seqKey{principal: principal, session: session}
	c.seqMu.Lock()
	defer c.seqMu.Unlock()
	for i := len(c.lastSeq) - 1; i >= 0; i-- {
		if c.lastSeq[i].key == key {
			if seq <= c.lastSeq[i].seq {
				return &backend.Error{Code: backend.ErrDuplicateSeq, Message: "duplicate or out-of-order action sequence"}
			}
			entry := seqEntry{key: key, seq: seq}
			copy(c.lastSeq[i:], c.lastSeq[i+1:])
			c.lastSeq[len(c.lastSeq)-1] = entry
			return nil
		}
	}
	if len(c.lastSeq) >= maxSeqSessions {
		copy(c.lastSeq, c.lastSeq[1:])
		c.lastSeq[len(c.lastSeq)-1] = seqEntry{key: key, seq: seq}
		return nil
	}
	c.lastSeq = append(c.lastSeq, seqEntry{key: key, seq: seq})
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
