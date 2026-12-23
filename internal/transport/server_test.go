package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/backend/local"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/encoder"
	"kvm-hub/internal/hid"
)

type fakeSource struct {
	mu     sync.Mutex
	w, h   int
	seq    uint32
	closed bool
}

func (s *fakeSource) Next(ctx context.Context) (*capture.Frame, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(15 * time.Millisecond):
	}
	s.mu.Lock()
	s.seq++
	seq := s.seq
	s.mu.Unlock()
	data := make([]byte, s.w*s.h*2)
	for i := 0; i < len(data); i += 2 {
		data[i] = byte((i + int(seq)) & 255)
		data[i+1] = 128
	}
	f := capture.NewFrame(capture.Format{Width: s.w, Height: s.h, Stride: s.w * 2, FPS: 30, Pixel: "YUYV", Matrix: "601"}, data, nil)
	f.Sequence = seq
	return f, nil
}
func (s *fakeSource) InvalidFrames() uint64 { return 0 }
func (s *fakeSource) Close()                {}

type mockHID struct {
	mu   sync.Mutex
	cmds []string
	held bool
}

func (m *mockHID) Command(cmd string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cmds = append(m.cmds, cmd)
	switch cmd {
	case "PING":
		return "OK PONG", nil
	case "STATUS":
		b := 0
		if m.held {
			b = 1
		}
		return "OK USB=1 SIZE=0,0 POS=100,100 BUTTONS=" + string(rune('0'+b)) + " MODS=0 KEYS=0 PENDING=0", nil
	case "RELEASE":
		m.held = false
		return "OK", nil
	case "DOWN LEFT":
		m.held = true
		return "OK", nil
	case "UP LEFT":
		m.held = false
		return "OK", nil
	default:
		return "OK", nil
	}
}
func (m *mockHID) Close() {}

var _ hid.Connection = (*mockHID)(nil)

type stubEncoder struct {
	cfg encoder.Config
	mu  sync.Mutex
	n   int
}

func (e *stubEncoder) Config() encoder.Config { return e.cfg }
func (e *stubEncoder) Close() error           { return nil }
func (e *stubEncoder) Encode(_ context.Context, f *capture.Frame, forceIDR bool) (encoder.Packet, error) {
	e.mu.Lock()
	e.n++
	e.mu.Unlock()
	// Minimal Annex-B H.264 SPS + PPS + IDR / P-slice payload
	nal := []byte{0, 0, 0, 1, 0x67, 0x42, 0xe0, 0x1f, 0, 0, 0, 1, 0x68, 0xce, 0x3c, 0x80, 0, 0, 0, 1, 0x65, 0x88, 0x84}
	return encoder.Packet{
		Data:       nal,
		Duration:   33 * time.Millisecond,
		KeyFrame:   forceIDR,
		EncodeTime: 2 * time.Millisecond,
		Generation: f.Generation,
	}, nil
}

func startTestServer(t *testing.T) (*Server, *httptest.Server, *mockHID, func()) {
	t.Helper()
	feed := &capture.Feed{Open: func(capture.Config) (capture.Source, error) {
		return &fakeSource{w: 160, h: 120}, nil
	}}
	mh := &mockHID{}
	ctrl := local.NewControl(feed, mh)

	srv, err := NewServer(ServerConfig{
		Video:   feed,
		Control: ctrl,
		EncoderFactory: func(cfg encoder.Config) (encoder.Encoder, error) {
			return &stubEncoder{cfg: cfg}, nil
		},
		EncodeConfig: encoder.Config{Codec: encoder.CodecH264, FPS: 30, Bitrate: 2_000_000, GOP: 30},
		Auth: AuthConfig{
			ViewerToken:     "tok-view",
			ControllerToken: "tok-ctrl",
			AIGatewayToken:  "tok-ai",
		},
		Logger: log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		feed.Run(ctx, capture.Config{Width: 160, Height: 120, FPS: 30, Format: "YUYV"}, false, srv.NotifyFrame)
	}()

	// Wait for feed + HID readiness
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		st, err := feed.Status()
		if err == nil && st.Width == 160 && ctrl.State().Ready {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	ts := httptest.NewServer(srv.Handler())
	cleanup := func() {
		ts.Close()
		srv.Close()
		cancel()
		<-done
		ctrl.Close()
	}
	return srv, ts, mh, cleanup
}

func TestAuthRolesAndSampleAndAction(t *testing.T) {
	_, ts, _, cleanup := startTestServer(t)
	defer cleanup()

	doReq := func(method, path, tok string, body any) *http.Response {
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, ts.URL+path, r)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// Unauthenticated rejected
	resp := doReq("GET", "/api/v1/status", "", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", resp.StatusCode)
	}

	// Viewer can read status and ROI sample, cannot release or perform action
	resp = doReq("GET", "/api/v1/status", "tok-view", nil)
	var st statusResponse
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !st.Video.Online || st.Video.Width != 160 || !st.Control.Ready {
		t.Fatalf("status = %d %+v", resp.StatusCode, st)
	}

	resp = doReq("POST", "/api/v1/sample", "tok-view", sampleRequest{ROI: &[4]int{10, 20, 90, 80}, Color: true})
	img, err := png.Decode(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || err != nil || img.Bounds().Dx() != 80 || img.Bounds().Dy() != 60 {
		t.Fatalf("ROI sample = %d err=%v bounds=%v", resp.StatusCode, err, img)
	}

	resp = doReq("POST", "/api/v1/release", "tok-view", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer release = %d, want 403", resp.StatusCode)
	}

	// Controller can release, cannot call ai_gateway action
	resp = doReq("POST", "/api/v1/release", "tok-ctrl", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("controller release = %d, want 200", resp.StatusCode)
	}

	resp = doReq("POST", "/api/v1/action", "tok-ctrl", actionRequest{Kind: backend.ActionClick})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("controller action = %d, want 403", resp.StatusCode)
	}

	// AI Gateway executes action and enforces seq deduplication
	act := actionRequest{
		Kind:       backend.ActionClick,
		Principal:  "mcp",
		Session:    "s1",
		Seq:        1,
		Generation: st.Video.Generation,
		Version:    st.Video.Version,
		Size:       [2]int{160, 120},
		Active:     [4]int{0, 0, 160, 120},
		Point:      [2]int{80, 60},
	}
	resp = doReq("POST", "/api/v1/action", "tok-ai", act)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ai action = %d, want 200", resp.StatusCode)
	}
	// Replay same seq -> rejected as duplicate_seq
	resp = doReq("POST", "/api/v1/action", "tok-ai", act)
	var errBody map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&errBody)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || errBody["error_code"] != string(backend.ErrDuplicateSeq) || errBody["safe_to_retry"] != false {
		t.Fatalf("duplicate seq response = %d %+v", resp.StatusCode, errBody)
	}
}

func TestWebRTCLoopbackAndDisconnectRelease(t *testing.T) {
	srv, ts, mh, cleanup := startTestServer(t)
	defer cleanup()

	se := webrtc.SettingEngine{}
	se.SetIncludeLoopbackCandidate(true)
	me := &webrtc.MediaEngine{}
	if err := me.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(me), webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()

	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	}); err != nil {
		t.Fatal(err)
	}

	gotRTP := make(chan struct{}, 1)
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		buf := make([]byte, 1500)
		if _, _, err := tr.Read(buf); err == nil {
			select {
			case gotRTP <- struct{}{}:
			default:
			}
		}
	})

	dc, err := pc.CreateDataChannel("kvm-input", nil)
	if err != nil {
		t.Fatal(err)
	}
	dcOpen := make(chan struct{})
	leaseCh := make(chan uint64, 8)
	dc.OnOpen(func() { close(dcOpen) })
	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		var m struct {
			Type    string `json:"type"`
			MyLease uint64 `json:"my_lease"`
		}
		if json.Unmarshal(msg.Data, &m) == nil && m.Type == "state" && m.MyLease != 0 {
			select {
			case leaseCh <- m.MyLease:
			default:
			}
		}
	})

	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gather := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gather

	body, _ := json.Marshal(offerRequest{SDP: pc.LocalDescription().SDP, Type: pc.LocalDescription().Type.String()})
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/webrtc/offer", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok-ctrl")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var ans answerResponse
	if err := json.NewDecoder(resp.Body).Decode(&ans); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("offer status = %d", resp.StatusCode)
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: ans.SDP}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-dcOpen:
	case <-time.After(5 * time.Second):
		t.Fatal("datachannel open timeout")
	}

	// Verify RTP video packets arrive
	select {
	case <-gotRTP:
	case <-time.After(5 * time.Second):
		t.Fatal("no RTP video packets received")
	}

	// Acquire control and hold left mouse button
	_ = dc.SendText(`{"type":"acquire"}`)
	select {
	case <-leaseCh:
	case <-time.After(2 * time.Second):
		t.Fatal("acquire lease timeout")
	}
	_ = dc.SendText(`{"type":"button","button":0,"down":true,"x":1000,"y":2000}`)
	time.Sleep(150 * time.Millisecond)

	// Close peer abruptly -> server must automatically revoke lease & release held button
	_ = pc.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mh.mu.Lock()
		held := mh.held
		mh.mu.Unlock()
		if srv.cfg.Control.State().Lease == 0 && !held {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("lease or button still held after disconnect: state=%+v", srv.cfg.Control.State())
}

func TestAutoCodecNegotiationAndStreamConfig(t *testing.T) {
	sdpBoth := "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 116 102\r\na=rtpmap:116 H265/90000\r\na=rtpmap:102 H264/90000\r\n"
	sdpH264Only := "v=0\r\nm=video 9 UDP/TLS/RTP/SAVPF 102\r\na=rtpmap:102 H264/90000\r\n"

	if !sdpSupportsCodec(sdpBoth, encoder.CodecH265) || !sdpSupportsCodec(sdpBoth, encoder.CodecH264) {
		t.Fatal("expected sdpBoth to support H265 and H264")
	}
	if sdpSupportsCodec(sdpH264Only, encoder.CodecH265) || !sdpSupportsCodec(sdpH264Only, encoder.CodecH264) {
		t.Fatal("expected sdpH264Only to support H264 only")
	}

	var switchedFPS int
	feed := &capture.Feed{Open: func(capture.Config) (capture.Source, error) {
		return &fakeSource{w: 160, h: 120}, nil
	}}
	srv, err := NewServer(ServerConfig{
		Video:          feed,
		CodecMode:      "auto",
		EncodeConfig:   encoder.Config{Codec: encoder.CodecH264, FPS: 30, Bitrate: 6_000_000, GOP: 60},
		SupportedFPS:   []int{10, 20, 30, 60},
		OnSetFPS:       func(fps int) error { switchedFPS = fps; return nil },
		Auth:           AuthConfig{ViewerToken: "tok-v", ControllerToken: "tok-c"},
		Logger:         log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// auto prefers H265 when advertised, falls back to H264 otherwise
	if c, _, err := srv.negotiateCodec(sdpBoth, "auto", RoleController); err != nil || c != encoder.CodecH265 {
		t.Fatalf("auto on sdpBoth = (%q, %v), want h265", c, err)
	}
	if c, _, err := srv.negotiateCodec(sdpH264Only, "auto", RoleController); err != nil || c != encoder.CodecH264 {
		t.Fatalf("auto on sdpH264Only = (%q, %v), want h264", c, err)
	}
	if _, _, err := srv.negotiateCodec(sdpH264Only, "h265", RoleController); err == nil {
		t.Fatal("expected error requesting h265 on h264-only SDP")
	}

	// POST /api/v1/stream rejects viewer, accepts controller and invokes OnSetFPS
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/stream", bytes.NewReader([]byte(`{"bitrate":12000000,"fps":60}`)))
	req.Header.Set("Authorization", "Bearer tok-v")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer stream config = %d, want 403", resp.StatusCode)
	}

	req, _ = http.NewRequest("POST", ts.URL+"/api/v1/stream", bytes.NewReader([]byte(`{"bitrate":12000000,"fps":60}`)))
	req.Header.Set("Authorization", "Bearer tok-c")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		OK     bool           `json:"ok"`
		Status statusResponse `json:"status"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !out.OK || switchedFPS != 60 || out.Status.Bitrate != 12_000_000 || out.Status.TargetFPS != 60 {
		t.Fatalf("controller stream config = %d %+v switchedFPS=%d", resp.StatusCode, out, switchedFPS)
	}

	// Verify static_throttle toggle
	req, _ = http.NewRequest("POST", ts.URL+"/api/v1/stream", bytes.NewReader([]byte(`{"static_throttle":false}`)))
	req.Header.Set("Authorization", "Bearer tok-c")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || out.Status.StaticThrottle {
		t.Fatalf("expected static_throttle=false, got %d %+v", resp.StatusCode, out)
	}
}

func TestLumaGridDeadband(t *testing.T) {
	var g lumaGrid
	makeFrame := func(val byte) *capture.Frame {
		data := make([]byte, 64*64*2)
		for i := 0; i < len(data); i += 2 {
			data[i] = val
			data[i+1] = 128
		}
		f := capture.NewFrame(capture.Format{Width: 64, Height: 64, Stride: 128, Pixel: "YUYV"}, data, nil)
		f.Generation = 1
		return f
	}
	f0 := makeFrame(100)
	if !g.changed(f0, 8) {
		t.Fatal("first frame must report changed")
	}
	// Small 3-LSB HDMI noise across frame must be ignored
	fNoise := makeFrame(103)
	if g.changed(fNoise, 8) {
		t.Fatal("3-LSB noise should not trigger changed")
	}
	// Single-pixel strong change (e.g. cursor/text) must trigger immediately
	fCursor := makeFrame(100)
	fCursor.Data[0] = 130
	if !g.changed(fCursor, 8) {
		t.Fatal("strong cursor change must trigger immediately")
	}
}

func TestPasswordLoginCookieBasicAuthAndClearInputs(t *testing.T) {
	feed := &capture.Feed{Open: func(capture.Config) (capture.Source, error) {
		return &fakeSource{w: 160, h: 120}, nil
	}}
	mh := &mockHID{}
	ctrl := local.NewControl(feed, mh)
	ctrl.SetTTL(5 * time.Second)
	defer ctrl.Close()

	srv, err := NewServer(ServerConfig{
		Video:   feed,
		Control: ctrl,
		Auth: AuthConfig{
			Username: "akitora",
			Password: "akitora",
		},
		Logger: log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Wrong password -> 401
	resp, err := http.Post(ts.URL+"/api/v1/login", "application/json", bytes.NewReader([]byte(`{"username":"akitora","password":"wrong"}`)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong password status = %d, want 401", resp.StatusCode)
	}

	// 2. Correct username/password -> 200 + session cookie
	resp, err = http.Post(ts.URL+"/api/v1/login", "application/json", bytes.NewReader([]byte(`{"username":"akitora","password":"akitora"}`)))
	if err != nil {
		t.Fatal(err)
	}
	cookies := resp.Cookies()
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(cookies) == 0 {
		t.Fatalf("login status=%d cookies=%v", resp.StatusCode, cookies)
	}

	// 3. Session cookie authenticates /api/v1/status
	req, _ := http.NewRequest("GET", ts.URL+"/api/v1/status", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cookie status = %d, want 200", resp.StatusCode)
	}

	// 4. HTTP Basic Auth also works
	req, _ = http.NewRequest("GET", ts.URL+"/api/v1/status", nil)
	req.SetBasicAuth("akitora", "akitora")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("basic auth status = %d, want 200", resp.StatusCode)
	}

	// 5. ClearInputs releases held button WITHOUT revoking active lease
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !ctrl.State().Ready {
		time.Sleep(20 * time.Millisecond)
	}
	lease, err := ctrl.Acquire("web/p1")
	if err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Button(lease, 0, true, 1000, 1000); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	if err := ctrl.ClearInputs(lease); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	mh.mu.Lock()
	held := mh.held
	mh.mu.Unlock()
	if held {
		t.Fatal("expected ClearInputs to release held button")
	}
	if ctrl.State().Lease != lease {
		t.Fatalf("expected lease %d preserved after ClearInputs, got %d", lease, ctrl.State().Lease)
	}
}
