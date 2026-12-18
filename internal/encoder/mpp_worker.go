//go:build linux

package encoder

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"kvm-hub/internal/capture"
)

const (
	shmMagic      uint32 = 0x4B454E43 // "KENC"
	flagForceIDR  uint32 = 1 << 0
	respKeyFrame  uint32 = 1 << 0
	defaultOutCap        = 2 * 1024 * 1024
)

// WorkerOptions configures an out-of-process hardware encoder worker
// (such as scripts/mpp_enc_worker.c compiled on RK3566), keeping the Go
// kvm-node binary CGO_ENABLED=0.
type WorkerOptions struct {
	Binary  string
	Threads int // OMP_NUM_THREADS for NEON YUYV->NV12 (default 2)
}

func (o WorkerOptions) Factory() Factory {
	return func(cfg Config) (Encoder, error) {
		return OpenMPPWorker(o, cfg)
	}
}

type MPPWorker struct {
	cfg     Config
	mu      sync.Mutex
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	shmFile *os.File
	shmPath string
	shmData []byte
	inCap   int
	outCap  int
	closed  bool
}

func OpenMPPWorker(opts WorkerOptions, cfg Config) (*MPPWorker, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if opts.Binary == "" {
		return nil, errors.New("encoder worker binary path is required")
	}
	if cfg.GOP <= 0 {
		cfg.GOP = cfg.FPS * 2
	}
	inCap := cfg.Width * cfg.Height * 2
	// Align input slot to 4096 bytes so output slot starts on a page boundary.
	inCap = (inCap + 4095) &^ 4095
	outCap := defaultOutCap
	totalSize := inCap + outCap

	shmDir := "/dev/shm"
	if fi, err := os.Stat(shmDir); err != nil || !fi.IsDir() {
		shmDir = os.TempDir()
	}
	shmFile, err := os.CreateTemp(shmDir, "kvm-node-enc-*.shm")
	if err != nil {
		return nil, fmt.Errorf("create encoder shm: %w", err)
	}
	shmPath := shmFile.Name()
	cleanupFile := func() {
		shmFile.Close()
		os.Remove(shmPath)
	}
	if err := shmFile.Truncate(int64(totalSize)); err != nil {
		cleanupFile()
		return nil, fmt.Errorf("truncate encoder shm: %w", err)
	}
	shmData, err := unix.Mmap(int(shmFile.Fd()), 0, totalSize, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		cleanupFile()
		return nil, fmt.Errorf("mmap encoder shm: %w", err)
	}

	args := []string{
		"-shm", shmPath,
		"-in-cap", strconv.Itoa(inCap),
		"-out-cap", strconv.Itoa(outCap),
		"-codec", string(cfg.Codec),
		"-w", strconv.Itoa(cfg.Width),
		"-h", strconv.Itoa(cfg.Height),
		"-fps", strconv.Itoa(cfg.FPS),
		"-bps", strconv.Itoa(cfg.Bitrate),
		"-gop", strconv.Itoa(cfg.GOP),
	}
	cmd := exec.Command(opts.Binary, args...)
	threads := opts.Threads
	if threads <= 0 {
		threads = 2
	}
	cmd.Env = append(os.Environ(), "OMP_NUM_THREADS="+strconv.Itoa(threads))
	cmd.Stderr = os.Stderr

	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = unix.Munmap(shmData)
		cleanupFile()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = unix.Munmap(shmData)
		cleanupFile()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = unix.Munmap(shmData)
		cleanupFile()
		return nil, fmt.Errorf("start encoder worker %s: %w", filepath.Base(opts.Binary), err)
	}

	// Handshake: worker writes "RDY\n" once MPP + shm are initialized.
	readyCh := make(chan error, 1)
	go func() {
		var hdr [4]byte
		if _, err := io.ReadFull(stdout, hdr[:]); err != nil {
			readyCh <- fmt.Errorf("encoder worker handshake failed: %w", err)
			return
		}
		if string(hdr[:]) != "RDY\n" {
			readyCh <- fmt.Errorf("unexpected encoder worker handshake %q", string(hdr[:]))
			return
		}
		readyCh <- nil
	}()
	select {
	case err := <-readyCh:
		if err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			_ = unix.Munmap(shmData)
			cleanupFile()
			return nil, err
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = unix.Munmap(shmData)
		cleanupFile()
		return nil, errors.New("encoder worker startup timed out")
	}

	return &MPPWorker{
		cfg:     cfg,
		cmd:     cmd,
		stdin:   stdin,
		stdout:  stdout,
		shmFile: shmFile,
		shmPath: shmPath,
		shmData: shmData,
		inCap:   inCap,
		outCap:  outCap,
	}, nil
}

func (w *MPPWorker) Config() Config { return w.cfg }

func (w *MPPWorker) Encode(ctx context.Context, frame *capture.Frame, forceIDR bool) (Packet, error) {
	if err := ctx.Err(); err != nil {
		return Packet{}, err
	}
	if frame == nil {
		return Packet{}, errors.New("nil capture frame")
	}
	if frame.Pixel != "YUYV" {
		return Packet{}, fmt.Errorf("encoder worker requires YUYV frame, got %q", frame.Pixel)
	}
	if frame.Width != w.cfg.Width || frame.Height != w.cfg.Height {
		return Packet{}, fmt.Errorf("frame size %dx%d does not match encoder %dx%d", frame.Width, frame.Height, w.cfg.Width, w.cfg.Height)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return Packet{}, errors.New("encoder worker closed")
	}

	rowBytes := w.cfg.Width * 2
	dst := w.shmData[:w.inCap]
	if frame.Stride == rowBytes {
		copy(dst[:rowBytes*w.cfg.Height], frame.Data[:rowBytes*w.cfg.Height])
	} else {
		for y := 0; y < w.cfg.Height; y++ {
			copy(dst[y*rowBytes:(y+1)*rowBytes], frame.Data[y*frame.Stride:y*frame.Stride+rowBytes])
		}
	}

	var req [16]byte
	binary.LittleEndian.PutUint32(req[0:4], shmMagic)
	binary.LittleEndian.PutUint32(req[4:8], uint32(rowBytes))
	var flags uint32
	if forceIDR {
		flags |= flagForceIDR
	}
	binary.LittleEndian.PutUint32(req[8:12], flags)
	binary.LittleEndian.PutUint32(req[12:16], uint32(rowBytes*w.cfg.Height))

	if _, err := w.stdin.Write(req[:]); err != nil {
		return Packet{}, fmt.Errorf("write encoder request: %w", err)
	}

	var resp [16]byte
	if _, err := io.ReadFull(w.stdout, resp[:]); err != nil {
		return Packet{}, fmt.Errorf("read encoder response: %w", err)
	}
	status := binary.LittleEndian.Uint32(resp[0:4])
	pktLen := int(binary.LittleEndian.Uint32(resp[4:8]))
	respFlags := binary.LittleEndian.Uint32(resp[8:12])
	encUS := binary.LittleEndian.Uint32(resp[12:16])
	if status != 0 {
		return Packet{}, fmt.Errorf("encoder worker returned error status %d", status)
	}
	if pktLen < 0 || pktLen > w.outCap {
		return Packet{}, fmt.Errorf("invalid encoded packet length %d (cap %d)", pktLen, w.outCap)
	}

	out := make([]byte, pktLen)
	copy(out, w.shmData[w.inCap:w.inCap+pktLen])
	return Packet{
		Data:       out,
		Duration:   time.Second / time.Duration(w.cfg.FPS),
		KeyFrame:   (respFlags & respKeyFrame) != 0,
		EncodeTime: time.Duration(encUS) * time.Microsecond,
		Generation: frame.Generation,
	}, nil
}

func (w *MPPWorker) Close() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	_ = w.stdin.Close()
	_ = w.stdout.Close()
	cmd := w.cmd
	shmData := w.shmData
	shmFile := w.shmFile
	shmPath := w.shmPath
	w.mu.Unlock()

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
	if shmData != nil {
		_ = unix.Munmap(shmData)
	}
	if shmFile != nil {
		_ = shmFile.Close()
	}
	if shmPath != "" {
		_ = os.Remove(shmPath)
	}
	return nil
}

// FindDefaultWorker looks for a pre-installed native MPP worker binary on the node.
func FindDefaultWorker() string {
	candidates := []string{
		"/usr/local/bin/kvm-mpp-enc",
		"/home/radxa/kvm-node-hevc/kvm-mpp-enc",
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append([]string{filepath.Join(filepath.Dir(exe), "kvm-mpp-enc")}, candidates...)
	}
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0111 != 0 {
			return p
		}
	}
	if p, err := exec.LookPath("kvm-mpp-enc"); err == nil {
		return strings.TrimSpace(p)
	}
	return ""
}

// Suppress unused import lint if bufio is not needed.
var _ = bufio.NewReader
