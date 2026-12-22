package transport

import (
	"context"
	"encoding/json"
	"image/png"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"kvm-hub/internal/capture"
)

func TestIdleCaptureStandbyWakeAndSleep(t *testing.T) {
	var opens atomic.Int32
	var active atomic.Int32
	var overlap atomic.Bool

	feed := &capture.Feed{Open: func(capture.Config) (capture.Source, error) {
		opens.Add(1)
		if active.Add(1) > 1 {
			overlap.Store(true)
		}
		return &trackingSource{fakeSource: fakeSource{w: 160, h: 120}, active: &active}, nil
	}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	idle := NewIdleCapture(ctx, feed, capture.Config{Width: 160, Height: 120, FPS: 30, Format: "YUYV"}, 120*time.Millisecond, log.New(io.Discard, "", 0))
	srv, err := NewServer(ServerConfig{
		Video:   feed,
		Capture: idle,
		Auth:    AuthConfig{AIGatewayToken: "tok-idle"},
		Logger:  log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	idle.SetNotify(srv.NotifyFrame)
	idle.Start()
	defer idle.Stop()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Starts in standby; /api/v1/status must NOT wake capture.
	if !idle.Sleeping() {
		t.Fatal("expected capture to start sleeping in standby")
	}
	st := fetchStatus(t, ts.URL, "tok-idle")
	if !st.Video.Sleeping || st.Video.Online {
		t.Fatalf("expected sleeping=true online=false, got %+v", st.Video)
	}
	if opens.Load() != 0 {
		t.Fatalf("expected 0 V4L2 opens during standby status poll, got %d", opens.Load())
	}

	// 2. /api/v1/sample wakes capture, waits for first fresh frame, returns PNG.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/sample?color=1", nil)
	req.Header.Set("Authorization", "Bearer tok-idle")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sample failed: status=%d body=%s", resp.StatusCode, body)
	}
	if _, err := png.DecodeConfig(bytesReader(body)); err != nil {
		t.Fatalf("invalid PNG response: %v", err)
	}
	if idle.Sleeping() {
		t.Fatal("expected capture to be awake right after sample")
	}

	// 3. After idleTimeout with no peers, capture sleeps again automatically.
	waitCond(t, time.Second, func() bool { return idle.Sleeping() && active.Load() == 0 })

	// 4. Peer Acquire holds capture awake past idleTimeout; Release sleeps after idleTimeout.
	idle.Acquire()
	waitCond(t, time.Second, func() bool { return !idle.Sleeping() && active.Load() == 1 })
	time.Sleep(180 * time.Millisecond)
	if idle.Sleeping() || active.Load() != 1 {
		t.Fatalf("expected capture held awake while peer active (sleeping=%v active=%d)", idle.Sleeping(), active.Load())
	}
	// Rapid SetFPS while awake must serialize cleanly without overlapping opens.
	_ = idle.SetFPS(20)
	_ = idle.SetFPS(30)
	idle.Release()
	waitCond(t, time.Second, func() bool { return idle.Sleeping() && active.Load() == 0 })

	if overlap.Load() {
		t.Fatal("detected overlapping V4L2 capture opens")
	}
}

type trackingSource struct {
	fakeSource
	active *atomic.Int32
}

func (s *trackingSource) Close() {
	s.active.Add(-1)
}

func fetchStatus(t *testing.T, baseURL, token string) statusResponse {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/status", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status HTTP %d", resp.StatusCode)
	}
	var st statusResponse
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func bytesReader(b []byte) io.Reader {
	return &sliceReader{b: b}
}

type sliceReader struct {
	b []byte
	i int
}

func (r *sliceReader) Read(p []byte) (int, error) {
	if r.i >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.i:])
	r.i += n
	return n, nil
}

func waitCond(t *testing.T, timeout time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", timeout)
}
