package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

// Single-plane V4L2 ABI, checked against linux/videodev2.h on linux/amd64.
// Use a nonblocking fd so even a disconnected source cannot hang a run.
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

type camera struct {
	fd, stride int
	maps       [][]byte
	streaming  bool
	format     string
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

func openCamera(path string) (*camera, error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	c := &camera{fd: fd}
	if err = c.start(); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

func (c *camera) start() error {
	// v4l2_format.fmt.pix starts at offset 8. V4L2_FIELD_NONE = 1.
	f := [52]uint32{capture, 0, width, height, yuyv, 1}
	if err := ioctl(c.fd, setFormat, &f); err != nil {
		return fmt.Errorf("S_FMT: %w", err)
	}
	if f[2] != width || f[3] != height || f[4] != yuyv || f[5] != 1 || f[6] < row {
		return fmt.Errorf("expected progressive 1080p YUYV, got %v", f[2:7])
	}
	c.stride = int(f[6])
	p := [51]uint32{capture, 0, 0, 1, 60}
	if err := ioctl(c.fd, setParams, &p); err != nil {
		return fmt.Errorf("S_PARM: %w", err)
	}
	c.format = fmt.Sprintf("YUYV %dx%d %d/%d fps stride=%d colorspace=%d ycbcr_enc=%d quantization=%d", width, height, p[4], p[3], c.stride, f[8], f[11], f[12])
	req := [5]uint32{4, capture, mmapIO}
	if err := ioctl(c.fd, requestBuffers, &req); err != nil {
		return fmt.Errorf("REQBUFS: %w", err)
	}
	if req[0] < 2 {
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

func (c *camera) close() {
	t := uint32(capture)
	if c.streaming {
		_ = ioctl(c.fd, streamOff, &t)
	}
	for _, m := range c.maps {
		_ = syscall.Munmap(m)
	}
	_ = syscall.Close(c.fd)
}

func (c *camera) next() (buffer, error) {
	b := buffer{Type: capture, Memory: mmapIO}
	if c.fd >= 1024 {
		return b, fmt.Errorf("fd %d exceeds select limit", c.fd)
	}
	for {
		var read syscall.FdSet
		read.Bits[c.fd/64] |= 1 << (c.fd % 64)
		tv := syscall.Timeval{Sec: 2}
		n, err := syscall.Select(c.fd+1, &read, nil, nil, &tv)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return b, err
		}
		if n == 0 {
			return b, fmt.Errorf("no video in 2s")
		}
		err = ioctl(c.fd, dequeueBuffer, &b)
		if err == syscall.EAGAIN {
			continue
		}
		return b, err
	}
}

func valid(used, capacity, stride int, flags uint32) bool {
	return flags&0x40 == 0 && stride >= row && used >= (height-1)*stride+row && used <= capacity
}
