//go:build linux

package hid

import (
	"encoding/binary"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeGadgetIO struct {
	mu      sync.Mutex
	up      bool
	failErr error
	kbds    [][8]byte
	mice    [][7]byte
	closed  bool
}

func (f *fakeGadgetIO) writeKeyboard(r [8]byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failErr != nil {
		return f.failErr
	}
	f.kbds = append(f.kbds, r)
	return nil
}

func (f *fakeGadgetIO) writeMouse(r [7]byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failErr != nil {
		return f.failErr
	}
	f.mice = append(f.mice, r)
	return nil
}

func (f *fakeGadgetIO) online() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.up
}

func (f *fakeGadgetIO) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
}

func TestGadgetProtocolReports(t *testing.T) {
	io := &fakeGadgetIO{up: true}
	now := time.Unix(1000, 0)
	g := newGadget(io, func() time.Time { return now })
	defer g.Close()

	if rep, err := g.Command("PING"); err != nil || rep != "OK PONG" {
		t.Fatalf("PING = %q, %v", rep, err)
	}
	st, err := ReadStatus(g)
	if err != nil || st.USB != 1 || !st.Released() || st.X != -1 || st.Y != -1 {
		t.Fatalf("initial status = %+v, %v", st, err)
	}

	// Absolute move + click + wheel
	if _, err := g.Command("ABS 16384 8192"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Command("CLICK LEFT"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Command("WHEEL -3 2"); err != nil {
		t.Fatal(err)
	}
	io.mu.Lock()
	if len(io.mice) != 4 {
		t.Fatalf("mouse reports = %d, want 4", len(io.mice))
	}
	// Report 0: ABS move
	if gotX := binary.LittleEndian.Uint16(io.mice[0][1:3]); gotX != 16384 {
		t.Fatalf("x = %d, want 16384", gotX)
	}
	if gotY := binary.LittleEndian.Uint16(io.mice[0][3:5]); gotY != 8192 {
		t.Fatalf("y = %d, want 8192", gotY)
	}
	// Report 1/2: LEFT down then up
	if io.mice[1][0] != 1 || io.mice[2][0] != 0 {
		t.Fatalf("click buttons = %d -> %d, want 1 -> 0", io.mice[1][0], io.mice[2][0])
	}
	// Report 3: WHEEL -3 2
	if int8(io.mice[3][5]) != -3 || int8(io.mice[3][6]) != 2 {
		t.Fatalf("wheel = (%d,%d), want (-3,2)", int8(io.mice[3][5]), int8(io.mice[3][6]))
	}
	io.mu.Unlock()

	// Keyboard chord + keydown/keyup
	if _, err := g.Command("KEY CTRL C"); err != nil {
		t.Fatal(err)
	}
	io.mu.Lock()
	if len(io.kbds) != 2 {
		t.Fatalf("kbd reports = %d, want 2", len(io.kbds))
	}
	if io.kbds[0][0] != 1 || io.kbds[0][2] != 6 {
		t.Fatalf("CTRL+C report = %v, want mods=1 key0=6", io.kbds[0])
	}
	if io.kbds[1] != ([8]byte{}) {
		t.Fatalf("CTRL+C release = %v, want zero", io.kbds[1])
	}
	io.mu.Unlock()

	// Watchdog auto-releases held key after 2s without KEEP
	if _, err := g.Command("KEYDOWN SHIFT"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2500 * time.Millisecond)
	st, err = ReadStatus(g)
	if err != nil || !st.Released() {
		t.Fatalf("after watchdog expiry status = %+v, %v", st, err)
	}

	// USB offline/online with failed write marks pending and recovers via auto-release
	io.mu.Lock()
	io.failErr = errors.New("write timeout")
	io.mu.Unlock()
	if _, err := g.Command("KEYDOWN A"); err == nil {
		t.Fatal("expected ERR USB on write failure")
	}
	io.mu.Lock()
	io.failErr = nil
	io.up = false
	io.mu.Unlock()
	st, err = ReadStatus(g)
	if err != nil || st.USB != 0 || st.Pending != 1 {
		t.Fatalf("offline pending status = %+v, %v", st, err)
	}
	io.mu.Lock()
	io.up = true
	io.mu.Unlock()
	st, err = ReadStatus(g)
	if err != nil || st.USB != 1 || st.Pending != 0 || !st.Released() {
		t.Fatalf("recovered status = %+v, %v", st, err)
	}
}

func TestParseGadgetURI(t *testing.T) {
	for _, tc := range []struct {
		in      string
		kbd     string
		mouse   string
		wantErr bool
	}{
		{"hidg", "/dev/hidg0", "/dev/hidg1", false},
		{"hidg://auto", "/dev/hidg0", "/dev/hidg1", false},
		{"hidg:///dev/hidg2,/dev/hidg3", "/dev/hidg2", "/dev/hidg3", false},
		{"hidg:///dev/hidg0", "", "", true},
		{"/dev/ttyUSB0", "", "", true},
	} {
		k, m, err := parseGadgetURI(tc.in)
		if (err != nil) != tc.wantErr || k != tc.kbd || m != tc.mouse {
			t.Errorf("parseGadgetURI(%q) = (%q,%q,%v), want (%q,%q,err=%v)", tc.in, k, m, err, tc.kbd, tc.mouse, tc.wantErr)
		}
	}
}
