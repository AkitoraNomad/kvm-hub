//go:build linux

package hid

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	GadgetPrefix     = "hidg://"
	gadgetHoldWindow = 2000 * time.Millisecond
	gadgetWriteWait  = 100 * time.Millisecond
)

// GadgetPorts reports available Linux USB HID Gadget pairs (/dev/hidg0 keyboard
// + /dev/hidg1 absolute mouse) created by configfs.
func GadgetPorts() []string {
	if isCharDev("/dev/hidg0") && isCharDev("/dev/hidg1") {
		return []string{GadgetPrefix + "/dev/hidg0,/dev/hidg1"}
	}
	return nil
}

func isCharDev(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && (fi.Mode()&os.ModeCharDevice) != 0
}

type gadgetIO interface {
	writeKeyboard(report [8]byte) error
	writeMouse(report [7]byte) error
	online() bool
	close()
}

type linuxGadgetIO struct {
	kbdFD   int
	mouseFD int
	udcPath string
}

func openLinuxGadgetIO(kbdPath, mousePath string) (*linuxGadgetIO, error) {
	kfd, err := unix.Open(kbdPath, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", kbdPath, err)
	}
	mfd, err := unix.Open(mousePath, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		unix.Close(kfd)
		return nil, fmt.Errorf("%s: %w", mousePath, err)
	}
	udc := ""
	if matches, _ := filepath.Glob("/sys/class/udc/*/state"); len(matches) > 0 {
		udc = matches[0]
	}
	return &linuxGadgetIO{kbdFD: kfd, mouseFD: mfd, udcPath: udc}, nil
}

func writeNonBlock(fd int, buf []byte, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			return os.ErrDeadlineExceeded
		}
		ms := int(rem / time.Millisecond)
		if ms < 1 {
			ms = 1
		}
		pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}
		n, err := unix.Poll(pfd, ms)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return err
		}
		if n == 0 {
			return os.ErrDeadlineExceeded
		}
		if pfd[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			return errors.New("hidg endpoint not ready")
		}
		written, err := unix.Write(fd, buf)
		if err != nil {
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
				continue
			}
			return err
		}
		if written != len(buf) {
			return fmt.Errorf("short hidg write: %d/%d", written, len(buf))
		}
		return nil
	}
}

func (io *linuxGadgetIO) writeKeyboard(report [8]byte) error {
	return writeNonBlock(io.kbdFD, report[:], gadgetWriteWait)
}

func (io *linuxGadgetIO) writeMouse(report [7]byte) error {
	return writeNonBlock(io.mouseFD, report[:], gadgetWriteWait)
}

func (io *linuxGadgetIO) online() bool {
	if io.udcPath == "" {
		return false
	}
	raw, err := os.ReadFile(io.udcPath)
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(raw)) == "configured"
}

func (io *linuxGadgetIO) close() {
	if io.kbdFD >= 0 {
		unix.Close(io.kbdFD)
		io.kbdFD = -1
	}
	if io.mouseFD >= 0 {
		unix.Close(io.mouseFD)
		io.mouseFD = -1
	}
}

type gadgetState struct {
	buttons    uint8
	mods       uint8
	keys       [6]uint8
	x, y       int
	positioned bool
}

func (s gadgetState) held() bool {
	return s.buttons != 0 || s.mods != 0 || s.keys[0] != 0
}

// Gadget implements hid.Connection on top of Linux USB HID Gadget devices
// (/dev/hidg0 boot keyboard + /dev/hidg1 0..32767 absolute mouse), speaking
// the exact same ASCII protocol and safety semantics as the ESP32-S3 bridge.
type Gadget struct {
	io       gadgetIO
	now      func() time.Time
	mu       sync.Mutex
	state    gadgetState
	width    int
	height   int
	pending  bool
	deadline time.Time
	closed   bool
	stopCh   chan struct{}
	doneCh   chan struct{}
}

func parseGadgetURI(uri string) (kbd, mouse string, err error) {
	if uri == "hidg" || uri == GadgetPrefix+"auto" || uri == GadgetPrefix {
		return "/dev/hidg0", "/dev/hidg1", nil
	}
	if !strings.HasPrefix(uri, GadgetPrefix) {
		return "", "", fmt.Errorf("invalid hidg URI %q", uri)
	}
	rest := strings.TrimPrefix(uri, GadgetPrefix)
	parts := strings.Split(rest, ",")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("expected hidg:///dev/hidg0,/dev/hidg1, got %q", uri)
	}
	return parts[0], parts[1], nil
}

// OpenGadget opens a Linux USB HID Gadget keyboard+mouse pair.
// Supported forms: "hidg", "hidg://auto", or "hidg:///dev/hidg0,/dev/hidg1".
func OpenGadget(uri string) (*Gadget, error) {
	kbd, mouse, err := parseGadgetURI(uri)
	if err != nil {
		return nil, err
	}
	io, err := openLinuxGadgetIO(kbd, mouse)
	if err != nil {
		return nil, err
	}
	return newGadget(io, time.Now), nil
}

func newGadget(io gadgetIO, now func() time.Time) *Gadget {
	g := &Gadget{
		io:     io,
		now:    now,
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	go g.watchdog()
	return g
}

func (g *Gadget) watchdog() {
	defer close(g.doneCh)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-g.stopCh:
			return
		case <-tick.C:
			g.mu.Lock()
			if !g.closed {
				g.serviceLocked()
			}
			g.mu.Unlock()
		}
	}
}

func (g *Gadget) Close() {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	if g.io.online() && (g.state.held() || g.pending) {
		_ = g.releaseLocked()
	}
	g.closed = true
	g.mu.Unlock()
	close(g.stopCh)
	<-g.doneCh
	g.io.close()
}

func (g *Gadget) serviceLocked() {
	online := g.io.online()
	if !online {
		g.pending = g.state.held()
		g.state.positioned = false
		return
	}
	if g.pending || (g.state.held() && !g.now().Before(g.deadline)) {
		_ = g.releaseLocked()
	}
}

func (g *Gadget) emitKeyboardLocked(s gadgetState) bool {
	var r [8]byte
	r[0] = s.mods
	copy(r[2:], s.keys[:])
	if err := g.io.writeKeyboard(r); err != nil {
		if s.mods != 0 || s.keys[0] != 0 {
			g.state.mods |= s.mods
			if s.keys[0] != 0 {
				g.state.keys = s.keys
			}
		}
		g.pending = g.state.held()
		return false
	}
	g.state = s
	return true
}

func (g *Gadget) emitMouseLocked(s gadgetState, wheel, pan int) bool {
	var r [7]byte
	r[0] = s.buttons
	binary.LittleEndian.PutUint16(r[1:3], uint16(s.x))
	binary.LittleEndian.PutUint16(r[3:5], uint16(s.y))
	r[5] = byte(int8(wheel))
	r[6] = byte(int8(pan))
	if err := g.io.writeMouse(r); err != nil {
		if s.buttons != 0 {
			g.state.buttons |= s.buttons
			g.state.x = s.x
			g.state.y = s.y
		}
		g.pending = g.state.held()
		return false
	}
	g.state = s
	return true
}

func (g *Gadget) releaseLocked() bool {
	s := g.state
	if s.mods != 0 || s.keys[0] != 0 {
		s.mods = 0
		s.keys = [6]uint8{}
		if !g.emitKeyboardLocked(s) {
			return false
		}
	}
	if s.buttons != 0 {
		s.buttons = 0
		if !g.emitMouseLocked(s, 0, 0) {
			return false
		}
	}
	g.pending = false
	return true
}

func (g *Gadget) Command(cmd string) (string, error) {
	if err := Validate(cmd); err != nil {
		return "", err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return "", errors.New("hid gadget closed")
	}
	g.serviceLocked()
	reply := g.execLocked(strings.Fields(cmd))
	if strings.HasPrefix(reply, "ERR ") {
		return "", ProtocolError(reply)
	}
	return reply, nil
}

func (g *Gadget) execLocked(args []string) string {
	cmd := strings.ToUpper(args[0])
	n := len(args)
	online := g.io.online()
	now := g.now()

	if cmd == "PING" && n == 1 {
		return "OK PONG"
	}
	if cmd == "STATUS" && n == 1 {
		usbVal := 0
		if online {
			usbVal = 1
		}
		px, py := -1, -1
		if g.state.positioned {
			px, py = g.state.x, g.state.y
		}
		keysHeld := 0
		if g.state.keys[0] != 0 {
			keysHeld = 1
		}
		pend := 0
		if g.pending {
			pend = 1
		}
		return fmt.Sprintf("OK USB=%d SIZE=%d,%d POS=%d,%d BUTTONS=%d MODS=%d KEYS=%d PENDING=%d",
			usbVal, g.width, g.height, px, py, g.state.buttons, g.state.mods, keysHeld, pend)
	}
	if cmd == "SIZE" && n == 3 {
		w, okW := parseRange(args[1], 2, 32768)
		h, okH := parseRange(args[2], 2, 32768)
		if !okW || !okH {
			return "ERR RANGE"
		}
		g.width, g.height = w, h
		return "OK"
	}
	if !online {
		return "ERR USB"
	}
	if cmd == "RELEASE" && n == 1 {
		if g.releaseLocked() {
			return "OK"
		}
		return "ERR USB"
	}
	if g.pending {
		return "ERR USB"
	}
	if cmd == "KEEP" && n == 1 {
		g.deadline = now.Add(gadgetHoldWindow)
		return "OK"
	}

	old := g.state
	s := old
	isKbd := false
	tap := false
	wheel, pan := 0, 0

	switch {
	case (cmd == "MOVE" || cmd == "ABS") && n == 3:
		pixels := cmd == "MOVE"
		if pixels && g.width == 0 {
			return "ERR SIZE"
		}
		maxX, maxY := 32767, 32767
		if pixels {
			maxX, maxY = g.width-1, g.height-1
		}
		x, okX := parseRange(args[1], 0, maxX)
		y, okY := parseRange(args[2], 0, maxY)
		if !okX || !okY {
			return "ERR RANGE"
		}
		if pixels {
			x = (x*32767 + (g.width-1)/2) / (g.width - 1)
			y = (y*32767 + (g.height-1)/2) / (g.height - 1)
		}
		s.x, s.y, s.positioned = x, y, true

	case (cmd == "DOWN" || cmd == "UP" || cmd == "CLICK") && n == 2:
		mask := gadgetButtonMask(args[1])
		if mask == 0 {
			return "ERR BUTTON"
		}
		if !s.positioned {
			return "ERR POSITION"
		}
		tap = cmd == "CLICK"
		if tap && (s.buttons&mask) != 0 {
			return "ERR HELD"
		}
		if cmd == "UP" {
			s.buttons &^= mask
		} else {
			s.buttons |= mask
		}

	case cmd == "WHEEL" && (n == 2 || n == 3):
		var okW, okP bool
		wheel, okW = parseRange(args[1], -127, 127)
		if !okW {
			return "ERR RANGE"
		}
		if n == 3 {
			pan, okP = parseRange(args[2], -127, 127)
			if !okP {
				return "ERR RANGE"
			}
		}
		if !s.positioned {
			return "ERR POSITION"
		}

	case (cmd == "KEY" || cmd == "KEYDOWN" || cmd == "KEYUP") && n >= 2:
		isKbd = true
		tap = cmd == "KEY"
		up := cmd == "KEYUP"
		for _, tok := range args[1:] {
			code := gadgetKeycode(tok)
			if code == 0 {
				return "ERR KEY"
			}
			if code >= 224 {
				mask := uint8(1) << (code - 224)
				if tap && (s.mods&mask) != 0 {
					return "ERR HELD"
				}
				if up {
					s.mods &^= mask
				} else {
					s.mods |= mask
				}
			} else {
				idx := 0
				for idx < 6 && s.keys[idx] != 0 && int(s.keys[idx]) != code {
					idx++
				}
				if up {
					if idx < 6 && s.keys[idx] != 0 {
						copy(s.keys[idx:], s.keys[idx+1:])
						s.keys[5] = 0
					}
				} else {
					if idx == 6 {
						return "ERR ROLLOVER"
					}
					if tap && s.keys[idx] != 0 {
						return "ERR HELD"
					}
					s.keys[idx] = uint8(code)
				}
			}
		}

	default:
		return "ERR SYNTAX"
	}

	if isKbd {
		if !g.emitKeyboardLocked(s) {
			return "ERR USB"
		}
		if tap && !g.emitKeyboardLocked(old) {
			return "ERR USB"
		}
	} else {
		if !g.emitMouseLocked(s, wheel, pan) {
			return "ERR USB"
		}
		if tap && !g.emitMouseLocked(old, 0, 0) {
			return "ERR USB"
		}
	}
	g.deadline = now.Add(gadgetHoldWindow)
	return "OK"
}

func parseRange(s string, lo, hi int) (int, bool) {
	v, err := strconv.Atoi(s)
	if err != nil || v < lo || v > hi {
		return 0, false
	}
	return v, true
}

func gadgetButtonMask(s string) uint8 {
	switch strings.ToUpper(s) {
	case "LEFT":
		return 1 << 0
	case "RIGHT":
		return 1 << 1
	case "MIDDLE":
		return 1 << 2
	case "BACK":
		return 1 << 3
	case "FORWARD":
		return 1 << 4
	default:
		return 0
	}
}

var gadgetKeyNames = map[string]int{
	"ENTER": 40, "ESC": 41, "BACKSPACE": 42, "TAB": 43, "SPACE": 44,
	"-": 45, "=": 46, "[": 47, "]": 48, "\\": 49, ";": 51, "'": 52,
	"`": 53, ",": 54, ".": 55, "/": 56, "CAPSLOCK": 57,
	"PRINTSCREEN": 70, "SCROLLLOCK": 71, "PAUSE": 72, "INSERT": 73,
	"HOME": 74, "PAGEUP": 75, "DELETE": 76, "END": 77, "PAGEDOWN": 78,
	"RIGHT": 79, "LEFT": 80, "DOWN": 81, "UP": 82, "NUMLOCK": 83,
	"CTRL": 224, "SHIFT": 225, "ALT": 226, "GUI": 227, "WIN": 227,
	"LCTRL": 224, "LSHIFT": 225, "LALT": 226, "LGUI": 227,
	"RCTRL": 228, "RSHIFT": 229, "RALT": 230, "RGUI": 231,
}

func gadgetKeycode(s string) int {
	if len(s) == 1 {
		c := s[0]
		switch {
		case c >= 'A' && c <= 'Z':
			return int(c-'A') + 4
		case c >= 'a' && c <= 'z':
			return int(c-'a') + 4
		case c >= '1' && c <= '9':
			return int(c-'1') + 30
		case c == '0':
			return 39
		}
	}
	if len(s) >= 2 && (s[0] == 'F' || s[0] == 'f') {
		if n, ok := parseRange(s[1:], 1, 24); ok {
			if n <= 12 {
				return n + 57
			}
			return n + 91
		}
	}
	if len(s) >= 2 && s[0] == '#' {
		if n, ok := parseRange(s[1:], 4, 231); ok {
			return n
		}
	}
	return gadgetKeyNames[strings.ToUpper(s)]
}
