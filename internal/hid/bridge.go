// Package hid speaks the s3_hid ASCII protocol. It knows nothing about UI or leases.
package hid

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

type Status struct {
	USB, Width, Height, X, Y, Buttons, Mods, Keys, Pending int
}

func (s Status) Released() bool {
	return s.Buttons == 0 && s.Mods == 0 && s.Keys == 0 && s.Pending == 0
}

func (s Status) String() string {
	return fmt.Sprintf("USB=%d SIZE=%d,%d POS=%d,%d BUTTONS=%d MODS=%d KEYS=%d PENDING=%d", s.USB, s.Width, s.Height, s.X, s.Y, s.Buttons, s.Mods, s.Keys, s.Pending)
}

func ParseStatus(line string) (Status, error) {
	var s Status
	n, err := fmt.Sscanf(line, "OK USB=%d SIZE=%d,%d POS=%d,%d BUTTONS=%d MODS=%d KEYS=%d PENDING=%d",
		&s.USB, &s.Width, &s.Height, &s.X, &s.Y, &s.Buttons, &s.Mods, &s.Keys, &s.Pending)
	if err != nil || n != 9 || line != "OK "+s.String() {
		return Status{}, fmt.Errorf("invalid STATUS %q", line)
	}
	return s, nil
}

type Device interface{ Command(string) (string, error) }

func ReadStatus(d Device) (Status, error) {
	r, err := d.Command("STATUS")
	if err != nil {
		return Status{}, err
	}
	return ParseStatus(r)
}

func Release(d Device) (Status, error) {
	if _, err := d.Command("RELEASE"); err != nil {
		return Status{}, err
	}
	s, err := ReadStatus(d)
	if err == nil && (!s.Released() || s.USB != 1) {
		err = errors.New("release not confirmed")
	}
	return s, err
}

func Ports() []string {
	paths, _ := filepath.Glob("/sys/class/tty/ttyUSB*")
	var found []string
	for _, p := range paths {
		vid, _ := os.ReadFile(p + "/device/../../idVendor")
		pid, _ := os.ReadFile(p + "/device/../../idProduct")
		if strings.TrimSpace(string(vid)) == "1a86" && strings.TrimSpace(string(pid)) == "7523" {
			found = append(found, "/dev/"+filepath.Base(p))
		}
	}
	return found
}

func DefaultPort() string {
	if port := os.Getenv("S3_PORT"); port != "" {
		return port
	}
	if ports := Ports(); len(ports) == 1 {
		return ports[0]
	}
	return ""
}

type Bridge struct {
	mu sync.Mutex
	fd int
}

type ProtocolError string

func (e ProtocolError) Error() string { return string(e) }

func Open(path string) (*Bridge, error) {
	if path == "" {
		return nil, errors.New("select a CH340 serial port")
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	b := &Bridge{fd: fd}
	if err = b.init(); err != nil {
		b.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return b, nil
}

func (b *Bridge) init() error {
	if err := unix.Flock(b.fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return err
	}
	if err := unix.IoctlSetInt(b.fd, unix.TIOCEXCL, 0); err != nil {
		return err
	}
	if err := unix.IoctlSetPointerInt(b.fd, unix.TIOCMBIS, unix.TIOCM_DTR|unix.TIOCM_RTS); err != nil {
		return err
	}
	t := &unix.Termios{Cflag: unix.CS8 | unix.CREAD | unix.CLOCAL | unix.B115200, Ispeed: unix.B115200, Ospeed: unix.B115200}
	t.Cc[unix.VMIN] = 1
	if err := unix.IoctlSetTermios(b.fd, unix.TCSETS, t); err != nil {
		return err
	}
	if err := unix.IoctlSetInt(b.fd, unix.TCFLSH, unix.TCIFLUSH); err != nil {
		return err
	}
	end := time.Now().Add(3 * time.Second)
	for time.Now().Before(end) {
		if _, err := b.exchange("\nPING", 350*time.Millisecond, true); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrDeadlineExceeded) {
			return err
		}
	}
	return errors.New("no PONG")
}

func (b *Bridge) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.close()
}

func (b *Bridge) close() {
	if b.fd >= 0 {
		unix.Close(b.fd)
		b.fd = -1
	}
}

func Validate(s string) error {
	fields := strings.Fields(s)
	if len(s) > 96 || len(fields) < 1 || len(fields) > 15 {
		return errors.New("expected 1–15 fields, at most 96 ASCII bytes")
	}
	for _, c := range s {
		if c != '\t' && (c < 32 || c > 126) {
			return errors.New("invalid command byte")
		}
	}
	return nil
}

func (b *Bridge) Command(cmd string) (string, error) {
	if err := Validate(cmd); err != nil {
		return "", err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fd < 0 {
		return "", os.ErrClosed
	}
	reply, e := b.exchange(cmd, 500*time.Millisecond, false)
	if e != nil {
		if _, ok := e.(ProtocolError); !ok {
			b.close()
			return "", fmt.Errorf("delivery unknown, reconnect before continuing: %w", e)
		}
	}
	return reply, e
}

func (b *Bridge) exchange(cmd string, timeout time.Duration, syncing bool) (string, error) {
	end := time.Now().Add(timeout)
	buf := []byte(cmd + "\n")
	var data [256]byte
	used := 0
	for time.Now().Before(end) {
		events := int16(unix.POLLIN)
		if len(buf) > 0 {
			events = unix.POLLOUT
		}
		poll := []unix.PollFd{{Fd: int32(b.fd), Events: events}}
		n, e := unix.Poll(poll, max(1, int(time.Until(end).Milliseconds())))
		if e == unix.EINTR || n == 0 && e == nil {
			continue
		}
		if e != nil {
			return "", e
		}
		if poll[0].Revents&events == 0 {
			return "", errors.New("serial disconnected")
		}
		if len(buf) > 0 {
			n, e = unix.Write(b.fd, buf)
			if e == unix.EINTR || e == unix.EAGAIN {
				continue
			}
			if e != nil {
				return "", e
			}
			buf = buf[n:]
			continue
		}
		n, e = unix.Read(b.fd, data[used:])
		if e == unix.EINTR || e == unix.EAGAIN {
			continue
		}
		if e != nil {
			return "", e
		}
		if n == 0 {
			return "", errors.New("serial EOF")
		}
		used += n
		for {
			i := strings.IndexByte(string(data[:used]), '\n')
			if i < 0 {
				break
			}
			line := strings.TrimSpace(string(data[:i]))
			used = copy(data[:], data[i+1:used])
			if syncing {
				if line == "OK PONG" {
					return line, nil
				}
				continue
			}
			if strings.HasPrefix(line, "ERR ") {
				return "", ProtocolError(line)
			}
			if line == "OK" || strings.HasPrefix(line, "OK ") {
				return line, nil
			}
		}
		if used == len(data) {
			return "", errors.New("oversized serial reply")
		}
	}
	return "", os.ErrDeadlineExceeded
}
