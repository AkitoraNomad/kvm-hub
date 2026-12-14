package kvm

import (
	"image"
	"sync"
	"testing"
	"time"

	"kvm-hub/internal/hid"
)

type mock struct {
	mu    sync.Mutex
	lines []string
	st    hid.Status
}

func (m *mock) Command(cmd string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lines = append(m.lines, cmd)
	switch cmd {
	case "STATUS":
		return "OK " + m.st.String(), nil
	case "DOWN LEFT":
		m.st.Buttons = 1
	case "RELEASE":
		m.st.Buttons = 0
	}
	return "OK", nil
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	end := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(end) {
			t.Fatal("timeout")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLease(t *testing.T) {
	m := &mock{st: hid.Status{USB: 1}}
	s := NewSession(m)
	defer s.Close()
	waitFor(t, func() bool { return s.State().Ready })
	id, e := s.Acquire("a")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Acquire("b"); e == nil {
		t.Fatal("double owner")
	}
	if e = s.Send(id, "ABS 1 2", "ABS 3 4", "DOWN LEFT"); e != nil {
		t.Fatal(e)
	}
	waitFor(t, func() bool { return s.State().Lease == 0 && s.State().Status.Released() })
	if s.Heartbeat(id) || s.Send(id, "UP LEFT") == nil {
		t.Fatal("stale event")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lines[1] != "ABS 3 4" || m.lines[2] != "DOWN LEFT" {
		t.Fatal(m.lines)
	}
	var keep, release bool
	for _, v := range m.lines {
		if v == "KEEP" {
			if release {
				t.Fatal("renewed after release")
			}
			keep = true
		}
		if v == "RELEASE" {
			release = true
		}
	}
	if !keep || !release {
		t.Fatal(m.lines)
	}
}

func TestGeometry(t *testing.T) {
	v := Viewport{W: 1920, H: 1200, Frame: image.Pt(1920, 1080)}
	if _, _, ok := v.Abs(0, 59); ok {
		t.Fatal("border")
	}
	if x, y, ok := v.Abs(1919, 1139); !ok || x != 32767 || y != 32767 {
		t.Fatal(x, y)
	}
	v.Active = image.Rect(20, 10, 1900, 1070)
	if x, y, ok := v.Abs(20, 70); !ok || x != 0 || y != 0 {
		t.Fatal(x, y)
	}
}

func TestHeartbeatAndRevoke(t *testing.T) {
	m := &mock{st: hid.Status{USB: 1}}
	s := NewSession(m)
	defer s.Close()
	waitFor(t, func() bool { return s.State().Ready })
	id, _ := s.Acquire("local")
	if e := s.Send(id, "ABS 120 300", "DOWN LEFT"); e != nil {
		t.Fatal(e)
	}
	for range 20 {
		time.Sleep(250 * time.Millisecond)
		if !s.Heartbeat(id) {
			t.Fatal("dropped a live drag")
		}
	}
	s.Release()
	waitFor(t, func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.st.Released()
	})
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for _, cmd := range m.lines {
		if cmd == "KEEP" {
			count++
		}
	}
	if count < 7 {
		t.Fatal("missing watchdog renewal", m.lines)
	}
}

//go:noinline
func pointerSink(s *Session) interface{ Pointer(Lease, int, int) error } { return s }

// Measure pointer coalescing without device I/O or worker scheduling noise.
func BenchmarkLocalPointer(b *testing.B) {
	s := &Session{state: State{Lease: 1}, expiry: time.Now().Add(time.Hour), wake: make(chan struct{}, 1)}
	sink := pointerSink(s)
	sink.Pointer(1, 0, 0)
	b.ReportAllocs()
	for b.Loop() {
		if err := sink.Pointer(1, 16384, 16384); err != nil {
			b.Fatal(err)
		}
	}
}
