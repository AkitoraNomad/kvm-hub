// Package transport serves kvm-node over WebRTC (video + DataChannel HID) and
// HTTP JSON APIs (signaling, status, lossless ROI sampling, structured actions,
// and the embedded thin browser remote-desktop client).
package transport

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"log"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/encoder"
	"kvm-hub/internal/kvm"
)

//go:embed web/index.html
var webFS embed.FS

// ControlSession extends backend.Control with emergency forced release (preemption)
// and non-revoking input clearing, matching *local.Control / *kvm.Session.
type ControlSession interface {
	backend.Control
	Release()
	ClearInputs(kvm.Lease) error
}

type ServerConfig struct {
	Video          backend.Video
	Capture        CaptureController  // optional; enables on-demand wake/idle sleep
	Control        ControlSession     // optional; nil runs read-only video mode
	EncoderFactory encoder.Factory
	EncodeConfig   encoder.Config
	CodecMode      string             // "auto" (default), "h264", or "h265"
	SupportedFPS   []int              // advertised FPS choices for UI (default [10,20,30,50,60])
	OnSetFPS       func(fps int) error // optional callback to reconfigure V4L2 capture FPS
	Auth           AuthConfig
	Logger         *log.Logger
}

type Server struct {
	cfg    ServerConfig
	logger *log.Logger

	frameSig chan struct{}

	mu             sync.Mutex
	encodeCfg      encoder.Config
	codecMode      string
	staticThrottle bool
	peers          map[string]*peerSession
	nextPeerID uint64
	forceIDR   atomic.Bool
	encActive  bool
	encCancel  context.CancelFunc
	encDone    chan struct{}

	lastEncMS atomic.Int64 // microseconds of last encoded frame
	encFrames atomic.Uint64
	encDrops  atomic.Uint64

	closed atomic.Bool
	mux    *http.ServeMux
}

func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Video == nil {
		return nil, errors.New("transport: Video backend is required")
	}
	if !cfg.Auth.Configured() {
		return nil, errors.New("transport: at least one auth token must be configured")
	}
	if cfg.CodecMode == "" {
		if cfg.EncodeConfig.Codec != "" {
			cfg.CodecMode = string(cfg.EncodeConfig.Codec)
		} else {
			cfg.CodecMode = "auto"
		}
	}
	if cfg.EncodeConfig.Codec == "" {
		cfg.EncodeConfig.Codec = encoder.CodecH264
	}
	if cfg.EncodeConfig.FPS <= 0 {
		cfg.EncodeConfig.FPS = 30
	}
	if cfg.EncodeConfig.Bitrate <= 0 {
		cfg.EncodeConfig.Bitrate = 6_000_000
	}
	if cfg.EncodeConfig.GOP <= 0 {
		cfg.EncodeConfig.GOP = cfg.EncodeConfig.FPS * 10
	}
	if len(cfg.SupportedFPS) == 0 {
		cfg.SupportedFPS = []int{10, 20, 30, 50, 60}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = log.Default()
	}
	s := &Server{
		cfg:            cfg,
		logger:         logger,
		frameSig:       make(chan struct{}, 1),
		encodeCfg:      cfg.EncodeConfig,
		codecMode:      cfg.CodecMode,
		staticThrottle: true,
		peers:          make(map[string]*peerSession),
		mux:            http.NewServeMux(),
	}
	s.routes()
	return s, nil
}

// NotifyFrame should be passed as the notify callback to backend.Video.Run.
// It never blocks the capture loop.
func (s *Server) NotifyFrame() {
	select {
	case s.frameSig <- struct{}{}:
	default:
	}
}

func (s *Server) RequestIDR() {
	s.forceIDR.Store(true)
	s.NotifyFrame()
}

func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) Close() {
	if !s.closed.CompareAndSwap(false, true) {
		return
	}
	s.mu.Lock()
	peers := make([]*peerSession, 0, len(s.peers))
	for _, p := range s.peers {
		peers = append(peers, p)
	}
	s.peers = make(map[string]*peerSession)
	encCancel := s.encCancel
	encDone := s.encDone
	s.encCancel = nil
	s.encDone = nil
	s.encActive = false
	s.mu.Unlock()

	for _, p := range peers {
		p.close()
		if s.cfg.Capture != nil {
			s.cfg.Capture.Release()
		}
	}
	if encCancel != nil {
		encCancel()
	}
	if encDone != nil {
		<-encDone
	}
	if s.cfg.Control != nil {
		s.cfg.Control.Release()
	}
}

func (s *Server) routes() {
	s.mux.HandleFunc("/", s.handleIndex)
	s.mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	s.mux.HandleFunc("/api/v1/login", s.handleLogin)
	s.mux.HandleFunc("/api/v1/logout", s.handleLogout)
	s.mux.HandleFunc("/api/v1/status", s.withAuth(RoleViewer, s.handleStatus))
	s.mux.HandleFunc("/api/v1/stream", s.withAuth(RoleController, s.handleStreamConfig))
	s.mux.HandleFunc("/api/v1/webrtc/offer", s.withAuth(RoleViewer, s.handleWebRTCOffer))
	s.mux.HandleFunc("/api/v1/sample", s.withAuth(RoleViewer, s.handleSample))
	s.mux.HandleFunc("/api/v1/action", s.withAuth(RoleAIGateway, s.handleAction))
	s.mux.HandleFunc("/api/v1/release", s.withAuth(RoleController, s.handleRelease))
}

func (s *Server) withAuth(minRole Role, next func(http.ResponseWriter, *http.Request, Role)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		role, ok := s.cfg.Auth.Authenticate(r)
		if !ok {
			writeJSONError(w, http.StatusUnauthorized, backend.ErrUnauthorized, "请先登录", true)
			return
		}
		allowed := false
		switch minRole {
		case RoleViewer:
			allowed = role.CanView()
		case RoleController:
			allowed = role.CanControl()
		case RoleAIGateway:
			allowed = role.CanAction()
		}
		if !allowed {
			writeJSONError(w, http.StatusForbidden, backend.ErrUnauthorized, fmt.Sprintf("role %q lacks permission", role), true)
			return
		}
		next(w, r, role)
	}
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.cfg.Auth.PasswordEnabled() {
		writeJSONError(w, http.StatusBadRequest, backend.ErrInvalidInput, "password login is not configured on this node", true)
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, backend.ErrInvalidInput, "invalid login request", true)
		return
	}
	if !s.cfg.Auth.ValidateCredentials(req.Username, req.Password) {
		auditLog(s.logger, req.Username, "", "login", r.RemoteAddr, errors.New("invalid credentials"))
		writeJSONError(w, http.StatusUnauthorized, backend.ErrUnauthorized, "用户名或密码错误", true)
		return
	}
	http.SetCookie(w, s.cfg.Auth.IssueSessionCookie(time.Now()))
	auditLog(s.logger, req.Username, RoleAIGateway, "login", r.RemoteAddr, nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"role":     RoleAIGateway,
		"username": s.cfg.Auth.Username,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	http.SetCookie(w, ClearSessionCookie())
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/index.html" {
		http.NotFound(w, r)
		return
	}
	data, err := webFS.ReadFile("web/index.html")
	if err != nil {
		http.Error(w, "ui missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

type statusResponse struct {
	Role           Role        `json:"role"`
	Codec          string      `json:"codec"`
	CodecMode      string      `json:"codec_mode"`
	Bitrate        int         `json:"bitrate"`
	TargetFPS      int         `json:"target_fps"`
	SupportedFPS   []int       `json:"supported_fps"`
	StaticThrottle bool        `json:"static_throttle"`
	Peers          int         `json:"peers"`
	Video          videoStatus `json:"video"`
	Control        hidStatus   `json:"control"`
	Encode         encodeStats `json:"encode"`
}

type videoStatus struct {
	Online     bool    `json:"online"`
	Sleeping   bool    `json:"sleeping,omitempty"`
	Width      int     `json:"width"`
	Height     int     `json:"height"`
	Pixel      string  `json:"pixel"`
	FPS        float64 `json:"fps"`
	Generation uint64  `json:"generation"`
	Version    uint64  `json:"version"`
	Frames     uint64  `json:"frames"`
	Error      string  `json:"error,omitempty"`
}

type hidStatus struct {
	Available bool   `json:"available"`
	Ready     bool   `json:"ready"`
	USB       int    `json:"usb"`
	Owner     string `json:"owner,omitempty"`
	Lease     uint64 `json:"lease"`
	Held      bool   `json:"held"`
	Error     string `json:"error,omitempty"`
}

type encodeStats struct {
	LastMS float64 `json:"last_ms"`
	Frames uint64  `json:"frames"`
	Drops  uint64  `json:"drops"`
}

func (s *Server) buildStatus(role Role) statusResponse {
	st, verr := s.cfg.Video.Status()
	fps, _ := st.Rates()
	sleeping := s.cfg.Capture != nil && s.cfg.Capture.Sleeping()
	vs := videoStatus{
		Online:     !sleeping && verr == nil && st.Width > 0 && capture.Fresh(st.Last),
		Sleeping:   sleeping,
		Width:      st.Width,
		Height:     st.Height,
		Pixel:      st.Pixel,
		FPS:        fps,
		Generation: st.Generation,
		Version:    st.Version,
		Frames:     st.Frames,
	}
	if verr != nil {
		vs.Error = verr.Error()
	}

	var hs hidStatus
	if s.cfg.Control != nil {
		cs := s.cfg.Control.State()
		hs = hidStatus{
			Available: true,
			Ready:     cs.Ready,
			USB:       cs.Status.USB,
			Owner:     cs.Owner,
			Lease:     uint64(cs.Lease),
			Held:      !cs.Status.Released(),
		}
		if cs.Err != nil {
			hs.Error = cs.Err.Error()
		}
	}

	s.mu.Lock()
	peers := len(s.peers)
	ecfg := s.encodeCfg
	cmode := s.codecMode
	sth := s.staticThrottle
	s.mu.Unlock()

	return statusResponse{
		Role:           role,
		Codec:          string(ecfg.Codec),
		CodecMode:      cmode,
		Bitrate:        ecfg.Bitrate,
		TargetFPS:      ecfg.FPS,
		SupportedFPS:   s.cfg.SupportedFPS,
		StaticThrottle: sth,
		Peers:          peers,
		Video:          vs,
		Control:        hs,
		Encode: encodeStats{
			LastMS: float64(s.lastEncMS.Load()) / 1000.0,
			Frames: s.encFrames.Load(),
			Drops:  s.encDrops.Load(),
		},
	}
}

type streamConfigRequest struct {
	Codec          string `json:"codec,omitempty"`           // "auto", "h264", "h265"
	Bitrate        int    `json:"bitrate,omitempty"`         // bps (500_000..30_000_000)
	FPS            int    `json:"fps,omitempty"`             // target fps (5..60)
	StaticThrottle *bool  `json:"static_throttle,omitempty"` // skip encoding unchanged static frames
}

func (s *Server) applyStreamParams(codec string, bitrate, fps int, staticThrottle *bool) (reconnectNeeded bool, err error) {
	if codec != "" && codec != "auto" && codec != string(encoder.CodecH264) && codec != string(encoder.CodecH265) {
		return false, fmt.Errorf("unsupported codec %q (expected auto, h264, or h265)", codec)
	}
	if bitrate != 0 && (bitrate < 500_000 || bitrate > 30_000_000) {
		return false, fmt.Errorf("bitrate %d out of range (500000..30000000)", bitrate)
	}
	if fps != 0 && (fps < 5 || fps > 60) {
		return false, fmt.Errorf("fps %d out of range (5..60)", fps)
	}

	s.mu.Lock()
	oldFPS := s.encodeCfg.FPS
	oldCodec := s.encodeCfg.Codec
	if codec != "" {
		s.codecMode = codec
		if codec == string(encoder.CodecH264) || codec == string(encoder.CodecH265) {
			s.encodeCfg.Codec = encoder.Codec(codec)
		}
	}
	if bitrate > 0 {
		s.encodeCfg.Bitrate = bitrate
	}
	if fps > 0 {
		s.encodeCfg.FPS = fps
		s.encodeCfg.GOP = fps * 10
	}
	if staticThrottle != nil {
		s.staticThrottle = *staticThrottle
	}
	newCodec := s.encodeCfg.Codec
	newFPS := s.encodeCfg.FPS
	s.mu.Unlock()

	if newFPS != oldFPS && s.cfg.OnSetFPS != nil {
		if err := s.cfg.OnSetFPS(newFPS); err != nil {
			s.mu.Lock()
			s.encodeCfg.FPS = oldFPS
			s.encodeCfg.GOP = oldFPS * 10
			s.mu.Unlock()
			return false, err
		}
	}
	s.RequestIDR()
	return newCodec != oldCodec, nil
}

func (s *Server) handleStreamConfig(w http.ResponseWriter, r *http.Request, role Role) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req streamConfigRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, backend.ErrInvalidInput, "invalid stream config JSON", true)
		return
	}
	reconnect, err := s.applyStreamParams(req.Codec, req.Bitrate, req.FPS, req.StaticThrottle)
	auditLog(s.logger, string(role), role, "stream_config",
		fmt.Sprintf("codec=%s bitrate=%d fps=%d", req.Codec, req.Bitrate, req.FPS), err)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, backend.ErrInvalidInput, err.Error(), true)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"reconnect_needed": reconnect,
		"status":           s.buildStatus(role),
	})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request, role Role) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, s.buildStatus(role))
}

type sampleRequest struct {
	AfterGeneration uint64 `json:"after_generation"`
	AfterVersion    uint64 `json:"after_version"`
	ROI             *[4]int `json:"roi,omitempty"` // [x0, y0, x1, y1]
	Color           bool   `json:"color"`
}

func (s *Server) handleSample(w http.ResponseWriter, r *http.Request, role Role) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req sampleRequest
	if r.Method == http.MethodPost {
		if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, backend.ErrInvalidInput, "invalid sample request JSON", true)
			return
		}
	} else {
		req.Color = r.URL.Query().Get("color") != "0"
	}

	if s.cfg.Capture != nil {
		if err := s.cfg.Capture.WaitReady(r.Context()); err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, backend.ErrStaleFrame, "video waking timed out: "+err.Error(), true)
			return
		}
	}
	after := capture.Stamp{Generation: req.AfterGeneration, Version: req.AfterVersion}
	sample, err := s.cfg.Video.Sample(r.Context(), after, req.Color)
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, backend.ErrStaleFrame, err.Error(), true)
		return
	}
	w.Header().Set("X-KVM-Generation", strconv.FormatUint(sample.Generation, 10))
	w.Header().Set("X-KVM-Version", strconv.FormatUint(sample.Version, 10))
	w.Header().Set("X-KVM-At-NS", strconv.FormatInt(sample.At.UnixNano(), 10))

	if !req.Color && sample.Gray == nil {
		w.Header().Set("X-KVM-Changed", "0")
		w.WriteHeader(http.StatusNotModified)
		return
	}

	var img image.Image = sample.Gray
	if req.Color {
		img = sample.Color
	}
	if img == nil {
		writeJSONError(w, http.StatusServiceUnavailable, backend.ErrStaleFrame, "empty sample image", true)
		return
	}
	bounds := img.Bounds()
	if req.ROI != nil {
		roi := image.Rect(req.ROI[0], req.ROI[1], req.ROI[2], req.ROI[3]).Intersect(bounds)
		if roi.Empty() {
			writeJSONError(w, http.StatusBadRequest, backend.ErrInvalidInput, "ROI outside frame bounds", true)
			return
		}
		if sub, ok := img.(interface {
			SubImage(image.Rectangle) image.Image
		}); ok {
			img = sub.SubImage(roi)
			bounds = roi
		}
	}

	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "", err.Error(), false)
		return
	}
	w.Header().Set("X-KVM-Changed", "1")
	w.Header().Set("X-KVM-Width", strconv.Itoa(bounds.Dx()))
	w.Header().Set("X-KVM-Height", strconv.Itoa(bounds.Dy()))
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(buf.Bytes())
}

type actionRequest struct {
	Kind       backend.ActionKind `json:"kind"`
	Principal  string             `json:"principal"`
	Session    string             `json:"session"`
	Seq        uint64             `json:"seq"`
	Generation uint64             `json:"generation"`
	Version    uint64             `json:"version"`
	MaxAgeMS   int64              `json:"max_age_ms"`
	Size       [2]int             `json:"size"`
	Active     [4]int             `json:"active"`
	Point      [2]int             `json:"point"`
	End        [2]int             `json:"end"`
	Horizontal int                `json:"horizontal"`
	Vertical   int                `json:"vertical"`
	ShiftWheel bool               `json:"shift_wheel"`
	Text       string             `json:"text"`
	Keys       string             `json:"keys"`
}

func (s *Server) handleAction(w http.ResponseWriter, r *http.Request, role Role) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.cfg.Control == nil {
		writeJSONError(w, http.StatusServiceUnavailable, backend.ErrControlBusy, "HID control disabled on this node", true)
		return
	}
	var req actionRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, backend.ErrInvalidInput, "invalid action JSON", true)
		return
	}
	act := backend.Action{
		Kind:       req.Kind,
		Principal:  req.Principal,
		Session:    req.Session,
		Seq:        req.Seq,
		Stamp:      capture.Stamp{Generation: req.Generation, Version: req.Version},
		MaxAge:     time.Duration(req.MaxAgeMS) * time.Millisecond,
		Size:       image.Pt(req.Size[0], req.Size[1]),
		Active:     image.Rect(req.Active[0], req.Active[1], req.Active[2], req.Active[3]),
		Point:      image.Pt(req.Point[0], req.Point[1]),
		End:        image.Pt(req.End[0], req.End[1]),
		Horizontal: req.Horizontal,
		Vertical:   req.Vertical,
		ShiftWheel: req.ShiftWheel,
		Text:       req.Text,
		Keys:       req.Keys,
	}
	if act.Principal == "" {
		act.Principal = "ai_gateway"
	}
	if s.cfg.Capture != nil {
		s.cfg.Capture.Touch()
	}
	err := s.cfg.Control.Perform(r.Context(), act)
	// Audit without ever logging raw typed text.
	auditLog(s.logger, act.Principal, role, "action."+string(act.Kind), fmt.Sprintf("session=%s seq=%d", act.Session, act.Seq), err)
	if err != nil {
		code := backend.CodeOf(err)
		status := http.StatusConflict
		switch code {
		case backend.ErrInvalidInput:
			status = http.StatusBadRequest
		case backend.ErrUnauthorized:
			status = http.StatusForbidden
		case backend.ErrCanceled:
			status = http.StatusRequestTimeout
		case backend.ErrDeliveryUncertain:
			status = http.StatusBadGateway
		}
		writeJSONError(w, status, code, err.Error(), backend.SafeToRetry(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleRelease(w http.ResponseWriter, r *http.Request, role Role) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.cfg.Control != nil {
		s.cfg.Control.Release()
	}
	s.mu.Lock()
	for _, p := range s.peers {
		p.clearLease()
	}
	s.mu.Unlock()
	auditLog(s.logger, string(role), role, "emergency_release", r.RemoteAddr, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) acquireControl(owner string, force bool) (kvm.Lease, error) {
	if s.cfg.Control == nil {
		return 0, errors.New("HID control unavailable on this node")
	}
	lease, err := s.cfg.Control.Acquire(owner)
	if err == nil || !force {
		return lease, err
	}
	// Preemption: revoke current holder and wait briefly for RELEASE confirmation.
	s.cfg.Control.Release()
	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		lease, err = s.cfg.Control.Acquire(owner)
		if err == nil {
			return lease, nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	return 0, err
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, code backend.ErrorCode, msg string, safeToRetry bool) {
	writeJSON(w, status, map[string]any{
		"ok":            false,
		"error_code":    code,
		"message":       msg,
		"safe_to_retry": safeToRetry,
	})
}
