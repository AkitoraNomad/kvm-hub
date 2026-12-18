//go:build linux

package encoder

import (
	"context"
	"encoding/binary"
	"io"
	"os"
	"testing"

	"golang.org/x/sys/unix"

	"kvm-hub/internal/capture"
)

// TestMain allows this test binary to act as a mock encoder worker when
// invoked with KVM_MOCK_ENC_WORKER=1.
func TestMain(m *testing.M) {
	if os.Getenv("KVM_MOCK_ENC_WORKER") == "1" {
		runMockWorker()
		return
	}
	os.Exit(m.Run())
}

func runMockWorker() {
	var shmPath string
	var inCap, outCap int
	for i := 1; i < len(os.Args); i++ {
		switch os.Args[i] {
		case "-shm":
			shmPath = os.Args[i+1]
			i++
		case "-in-cap":
			for _, c := range os.Args[i+1] {
				inCap = inCap*10 + int(c-'0')
			}
			i++
		case "-out-cap":
			for _, c := range os.Args[i+1] {
				outCap = outCap*10 + int(c-'0')
			}
			i++
		}
	}
	f, err := os.OpenFile(shmPath, os.O_RDWR, 0)
	if err != nil {
		os.Exit(2)
	}
	defer f.Close()
	mem, err := unix.Mmap(int(f.Fd()), 0, inCap+outCap, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		os.Exit(3)
	}
	defer unix.Munmap(mem)

	_, _ = os.Stdout.Write([]byte("RDY\n"))
	var req [16]byte
	for {
		if _, err := io.ReadFull(os.Stdin, req[:]); err != nil {
			return
		}
		flags := binary.LittleEndian.Uint32(req[8:12])
		// Emit a synthetic Annex-B H.264 NAL (IDR if forceIDR, else P-slice)
		var nal []byte
		if flags&flagForceIDR != 0 {
			nal = []byte{0, 0, 0, 1, 0x65, mem[0], mem[1]}
		} else {
			nal = []byte{0, 0, 0, 1, 0x41, mem[0], mem[1]}
		}
		copy(mem[inCap:], nal)
		var resp [16]byte
		binary.LittleEndian.PutUint32(resp[0:4], 0)
		binary.LittleEndian.PutUint32(resp[4:8], uint32(len(nal)))
		if flags&flagForceIDR != 0 {
			binary.LittleEndian.PutUint32(resp[8:12], respKeyFrame)
		}
		binary.LittleEndian.PutUint32(resp[12:16], 1234)
		if _, err := os.Stdout.Write(resp[:]); err != nil {
			return
		}
	}
}

func TestMPPWorkerProtocol(t *testing.T) {
	t.Setenv("KVM_MOCK_ENC_WORKER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Codec: CodecH264, Width: 160, Height: 120, FPS: 30, Bitrate: 2_000_000, GOP: 60}
	w, err := OpenMPPWorker(WorkerOptions{Binary: exe, Threads: 2}, cfg)
	if err != nil {
		t.Fatalf("OpenMPPWorker: %v", err)
	}
	defer w.Close()

	raw := make([]byte, 160*120*2)
	raw[0], raw[1] = 0xAA, 0x55
	f := capture.NewFrame(capture.Format{Width: 160, Height: 120, Stride: 320, Pixel: "YUYV"}, raw, nil)
	f.Generation = 7
	defer f.Release()

	pkt, err := w.Encode(context.Background(), f, true)
	if err != nil {
		t.Fatalf("Encode IDR: %v", err)
	}
	if !pkt.KeyFrame || len(pkt.Data) != 7 || pkt.Data[4] != 0x65 || pkt.Data[5] != 0xAA || pkt.Generation != 7 {
		t.Fatalf("unexpected IDR packet: %+v", pkt)
	}

	pkt2, err := w.Encode(context.Background(), f, false)
	if err != nil {
		t.Fatalf("Encode P: %v", err)
	}
	if pkt2.KeyFrame || pkt2.Data[4] != 0x41 {
		t.Fatalf("unexpected P packet: %+v", pkt2)
	}
}
