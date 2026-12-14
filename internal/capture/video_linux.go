//go:build linux && (amd64 || arm64)

package capture

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	setFormat      = 0xc0d05605
	setParams      = 0xc0cc5616
	requestBuffers = 0xc0145608
	queryBuffer    = 0xc0585609
	queueBuffer    = 0xc058560f
	dequeueBuffer  = 0xc0585611
	streamOn       = 0x40045612
	streamOff      = 0x40045613
	capture        = 1
	mmapIO         = 1
	yuyv           = 0x56595559
)

type buffer struct {
	Index, Type, Used, Flags, Field uint32
	Time                            syscall.Timeval
	Timecode                        [16]byte
	Seq, Memory                     uint32
	Offset                          uint64
	Length, Reserved, Request       uint32
}

func ioctl[T any](fd int, op uintptr, p *T) error {
	for {
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), op, uintptr(unsafe.Pointer(p)))
		if errno == syscall.EINTR {
			continue
		}
		if errno == 0 {
			return nil
		}
		return errno
	}
}

type Device struct {
	Path, Name, ByID string
	Formats          []string
}

// PreferredPath pins retries to the same device even if its node changes.
func (d Device) PreferredPath() string {
	if d.ByID != "" {
		return d.ByID
	}
	return d.Path
}

func deviceLinks(dir string) map[string]string {
	links, _ := filepath.Glob(filepath.Join(dir, "*"))
	result := make(map[string]string)
	for _, link := range links {
		if node, err := filepath.EvalSymlinks(link); err == nil && result[node] == "" {
			result[node] = link
		}
	}
	return result
}

func fourCC(x uint32) string {
	return string([]byte{byte(x), byte(x >> 8), byte(x >> 16), byte(x >> 24)})
}

func Devices() []Device {
	var list []Device
	byID := deviceLinks("/dev/v4l/by-id")
	paths, _ := filepath.Glob("/dev/video*")
	for _, path := range paths {
		fd, e := unix.Open(path, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if e != nil {
			continue
		}
		var cap [26]uint32
		e = ioctl(fd, 0x80685600, &cap)
		flags := cap[21]
		if flags&0x80000000 != 0 {
			flags = cap[22]
		}
		if e == nil && flags&1 != 0 && flags&0x4000000 != 0 {
			name, _ := os.ReadFile("/sys/class/video4linux/" + filepath.Base(path) + "/name")
			dev := Device{Path: path, Name: strings.TrimSpace(string(name)), ByID: byID[path]}
			for i := uint32(0); i < 128; i++ {
				desc := [16]uint32{i, capture}
				if ioctl(fd, 0xc0405602, &desc) != nil {
					break
				}
				dev.Formats = append(dev.Formats, fourCC(desc[11]))
			}
			list = append(list, dev)
		}
		unix.Close(fd)
	}
	return list
}

type Camera struct {
	Format
	fd        int
	maps      [][]byte
	streaming bool
	Invalid   uint64
	mu        sync.Mutex
	held      int
	closed    bool
	fault     error
}

func Open(cfg Config) (*Camera, error) {
	if cfg.Device == "" {
		return nil, errors.New("no capture card selected; select a video device or pass -device")
	}
	if cfg.Width < 2 || cfg.Height < 2 || cfg.FPS <= 0 || cfg.Width > 16384 || cfg.Height > 16384 || cfg.FPS > 1000 {
		return nil, errors.New("invalid video mode")
	}
	fd, err := unix.Open(cfg.Device, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", cfg.Device, err)
	}
	c := &Camera{fd: fd}
	if err = c.start(cfg); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (c *Camera) start(cfg Config) error {
	const mjpg = 0x47504a4d
	pixel := uint32(yuyv)
	if cfg.Format == "MJPG" {
		pixel = mjpg
	} else if cfg.Format != "YUYV" {
		return fmt.Errorf("unsupported format %q", cfg.Format)
	}
	f := [52]uint32{capture, 0, uint32(cfg.Width), uint32(cfg.Height), pixel, 1}
	if err := ioctl(c.fd, setFormat, &f); err != nil {
		return fmt.Errorf("S_FMT: %w", err)
	}
	if err := checkFormat(cfg, f); err != nil {
		return err
	}
	w, h := int(f[2]), int(f[3])
	p := [51]uint32{capture, 0, 0, 1, uint32(cfg.FPS)}
	if err := ioctl(c.fd, setParams, &p); err != nil {
		return fmt.Errorf("S_PARM: %w", err)
	}
	if p[3] == 0 || p[4] == 0 {
		return errors.New("invalid frame interval")
	}
	c.Format = Format{Width: w, Height: h, Stride: int(f[6]), FPS: float64(p[4]) / float64(p[3]), Pixel: cfg.Format, Matrix: "601", Full: f[12] == 1 || (f[12] == 0 && f[8] == 7)}
	if f[11] == 2 || (f[11] == 0 && f[8] == 3) {
		c.Matrix = "709"
	}
	if cfg.Matrix == "601" || cfg.Matrix == "709" {
		c.Matrix = cfg.Matrix
	}
	if cfg.Range == "full" || cfg.Range == "limited" {
		c.Full = cfg.Range == "full"
	}
	req := [5]uint32{6, capture, mmapIO}
	if err := ioctl(c.fd, requestBuffers, &req); err != nil {
		return fmt.Errorf("REQBUFS: %w", err)
	}
	if req[0] < 4 {
		return fmt.Errorf("only %d capture buffers", req[0])
	}
	for i := uint32(0); i < req[0]; i++ {
		b := buffer{Index: i, Type: capture, Memory: mmapIO}
		if err := ioctl(c.fd, queryBuffer, &b); err != nil {
			return fmt.Errorf("QUERYBUF: %w", err)
		}
		data, err := syscall.Mmap(c.fd, int64(uint32(b.Offset)), int(b.Length), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
		if err != nil {
			return err
		}
		c.maps = append(c.maps, data)
		if err := ioctl(c.fd, queueBuffer, &b); err != nil {
			return fmt.Errorf("QBUF: %w", err)
		}
	}
	t := uint32(capture)
	if err := ioctl(c.fd, streamOn, &t); err != nil {
		return fmt.Errorf("STREAMON: %w", err)
	}
	c.streaming = true
	return nil
}

func checkFormat(cfg Config, f [52]uint32) error {
	w, h, got := f[2], f[3], fourCC(f[4])
	if got != cfg.Format {
		return fmt.Errorf("%s: requested %s, got %q %dx%d; check video device", cfg.Device, cfg.Format, got, w, h)
	}
	if w < 2 || h < 2 || w > 16384 || h > 16384 || w%2 != 0 || h%2 != 0 || f[5] != 1 || (f[4] == yuyv && f[6] < w*2) {
		return fmt.Errorf("%s: unsupported %s %dx%d field=%d stride=%d", cfg.Device, got, w, h, f[5], f[6])
	}
	return nil
}

// Only the reader calls Close, after Next has returned. Outstanding leases
// keep the mappings alive even across disconnect and window redraw.
func (c *Camera) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	t := uint32(capture)
	if c.streaming {
		_ = ioctl(c.fd, streamOff, &t)
	}
	unix.Close(c.fd)
	c.unmap()
}

func (c *Camera) unmap() {
	if !c.closed || c.held != 0 {
		return
	}
	for _, m := range c.maps {
		_ = syscall.Munmap(m)
	}
	c.maps = nil
}

func (c *Camera) release(b buffer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.held--
	if c.closed {
		c.unmap()
		return
	}
	if err := ioctl(c.fd, queueBuffer, &b); err != nil {
		c.fault = fmt.Errorf("QBUF: %w", err)
	}
}

func valid(f Format, b buffer, n int) bool {
	used := int(b.Used)
	if b.Flags&0x40 != 0 || used > n || used == 0 {
		return false
	}
	return f.Pixel == "MJPG" || used >= (f.Height-1)*f.Stride+2*f.Width
}

func (c *Camera) Next(ctx context.Context) (*Frame, error) {
	deadline := time.Now().Add(2 * time.Second)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, errors.New("no valid frame in 2s")
		}
		c.mu.Lock()
		fault := c.fault
		c.mu.Unlock()
		if fault != nil {
			return nil, fault
		}
		n, e := unix.Poll([]unix.PollFd{{Fd: int32(c.fd), Events: unix.POLLIN}}, 100)
		if e == unix.EINTR || n == 0 && e == nil {
			continue
		}
		if e != nil {
			return nil, e
		}
		b := buffer{Type: capture, Memory: mmapIO}
		if e = ioctl(c.fd, dequeueBuffer, &b); e == unix.EAGAIN {
			continue
		}
		if e != nil {
			return nil, fmt.Errorf("DQBUF: %w", e)
		}
		if int(b.Index) >= len(c.maps) {
			return nil, errors.New("invalid buffer index")
		}
		m := c.maps[b.Index]
		if !valid(c.Format, b, len(m)) {
			c.Invalid++
			if e = ioctl(c.fd, queueBuffer, &b); e != nil {
				return nil, e
			}
			continue
		}
		c.mu.Lock()
		c.held++
		c.mu.Unlock()
		f := NewFrame(c.Format, m[:b.Used:b.Used], func() { c.release(b) })
		f.Sequence, f.DriverNS = b.Seq, b.Time.Nano()
		return f, nil
	}
}

func (c *Camera) InvalidFrames() uint64 { return c.Invalid }
