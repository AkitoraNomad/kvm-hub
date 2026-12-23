package transport

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/encoder"
	"kvm-hub/internal/kvm"
)

type offerRequest struct {
	SDP     string `json:"sdp"`
	Type    string `json:"type"`
	Codec   string `json:"codec,omitempty"`   // "auto", "h264", "h265"
	Bitrate int    `json:"bitrate,omitempty"` // optional bps override
	FPS     int    `json:"fps,omitempty"`     // optional fps override
}

type answerResponse struct {
	SDP       string `json:"sdp"`
	Type      string `json:"type"`
	PeerID    string `json:"peer_id"`
	Role      Role   `json:"role"`
	Codec     string `json:"codec"`
	CodecMode string `json:"codec_mode"`
	Bitrate   int    `json:"bitrate"`
	TargetFPS int    `json:"target_fps"`
}

type peerSession struct {
	id        string
	role      Role
	principal string
	codec     encoder.Codec
	server    *Server
	pc        *webrtc.PeerConnection
	track     *webrtc.TrackLocalStaticSample

	mu        sync.Mutex
	dc        *webrtc.DataChannel
	lease     kvm.Lease
	discTimer *time.Timer
	closed    bool
	stopCh    chan struct{}
}

func (p *peerSession) clearLease() {
	p.mu.Lock()
	lease := p.lease
	p.lease = 0
	p.mu.Unlock()
	if lease != 0 && p.server.cfg.Control != nil {
		p.server.cfg.Control.ReleaseLease(lease)
	}
}

func (p *peerSession) close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	lease := p.lease
	p.lease = 0
	if p.discTimer != nil {
		p.discTimer.Stop()
		p.discTimer = nil
	}
	close(p.stopCh)
	pc := p.pc
	p.mu.Unlock()

	if lease != 0 && p.server.cfg.Control != nil {
		p.server.cfg.Control.ReleaseLease(lease)
		auditLog(p.server.logger, p.principal, p.role, "lease_release_disconnect", p.id, nil)
	}
	if pc != nil {
		_ = pc.Close()
	}
}

func (p *peerSession) sendJSON(v any) {
	p.mu.Lock()
	dc := p.dc
	p.mu.Unlock()
	if dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
		return
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	_ = dc.SendText(string(raw))
}

func (p *peerSession) pushState() {
	st := p.server.buildStatus(p.role)
	p.mu.Lock()
	myLease := uint64(p.lease)
	p.mu.Unlock()
	p.sendJSON(map[string]any{
		"type":     "state",
		"my_lease": myLease,
		"status":   st,
	})
}

type dcMessage struct {
	Type   string `json:"type"`
	Force  bool   `json:"force"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Button int    `json:"button"`
	Down   bool   `json:"down"`
	V      int    `json:"v"`
	H      int    `json:"h"`
	Code   int    `json:"code"`
	Keys   string `json:"keys"`
}

func (p *peerSession) handleDCMessage(raw []byte) {
	var msg dcMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return
	}
	if msg.Type == "idr" {
		p.server.RequestIDR()
		return
	}
	if msg.Type == "ping" {
		p.sendJSON(map[string]any{"type": "pong", "ts": time.Now().UnixMilli()})
		return
	}
	if !p.role.CanControl() || p.server.cfg.Control == nil {
		if msg.Type == "acquire" || msg.Type == "release" {
			p.sendJSON(map[string]any{"type": "error", "message": "control not permitted for this token"})
		}
		return
	}

	ctrl := p.server.cfg.Control
	switch msg.Type {
	case "acquire":
		lease, err := p.server.acquireControl(p.principal, msg.Force)
		auditLog(p.server.logger, p.principal, p.role, "acquire", fmt.Sprintf("force=%t", msg.Force), err)
		if err != nil {
			p.sendJSON(map[string]any{"type": "error", "message": err.Error()})
			p.pushState()
			return
		}
		p.mu.Lock()
		p.lease = lease
		p.mu.Unlock()
		p.pushState()

	case "release":
		p.mu.Lock()
		lease := p.lease
		p.lease = 0
		p.mu.Unlock()
		if msg.Force {
			ctrl.Release()
		} else if lease != 0 {
			ctrl.ReleaseLease(lease)
		}
		auditLog(p.server.logger, p.principal, p.role, "release", fmt.Sprintf("force=%t", msg.Force), nil)
		p.pushState()

	case "clear_inputs":
		p.mu.Lock()
		lease := p.lease
		p.mu.Unlock()
		if lease != 0 {
			if err := ctrl.ClearInputs(lease); err != nil {
				p.onInputError(lease, err)
			}
		}

	case "heartbeat":
		p.mu.Lock()
		lease := p.lease
		p.mu.Unlock()
		if lease != 0 && !ctrl.Heartbeat(lease) {
			p.mu.Lock()
			if p.lease == lease {
				p.lease = 0
			}
			p.mu.Unlock()
			p.pushState()
		}

	case "pointer":
		p.mu.Lock()
		lease := p.lease
		p.mu.Unlock()
		if lease != 0 {
			if err := ctrl.Pointer(lease, msg.X, msg.Y); err != nil {
				p.onInputError(lease, err)
			}
		}

	case "button":
		p.mu.Lock()
		lease := p.lease
		p.mu.Unlock()
		if lease != 0 {
			if err := ctrl.Button(lease, kvm.Button(msg.Button), msg.Down, msg.X, msg.Y); err != nil {
				p.onInputError(lease, err)
			}
		}

	case "wheel":
		p.mu.Lock()
		lease := p.lease
		p.mu.Unlock()
		if lease != 0 {
			if err := ctrl.Wheel(lease, msg.X, msg.Y, msg.V, msg.H); err != nil {
				p.onInputError(lease, err)
			}
		}

	case "key":
		p.mu.Lock()
		lease := p.lease
		p.mu.Unlock()
		if lease != 0 {
			if err := ctrl.Key(lease, msg.Code, msg.Down); err != nil {
				p.onInputError(lease, err)
			}
		}

	case "chord":
		p.mu.Lock()
		lease := p.lease
		p.mu.Unlock()
		if lease != 0 {
			if err := ctrl.Chord(lease, msg.Keys); err != nil {
				p.onInputError(lease, err)
			}
		}
	}
}

func (p *peerSession) onInputError(lease kvm.Lease, err error) {
	if p.server.cfg.Control.State().Lease != lease {
		p.mu.Lock()
		if p.lease == lease {
			p.lease = 0
		}
		p.mu.Unlock()
		p.sendJSON(map[string]any{"type": "error", "message": err.Error()})
		p.pushState()
	}
}

func codecCapability(c encoder.Codec, sdp string) webrtc.RTPCodecCapability {
	if c == encoder.CodecH265 {
		return webrtc.RTPCodecCapability{
			MimeType:  webrtc.MimeTypeH265,
			ClockRate: 90000,
		}
	}
	// Prefer Main Profile (4d001f, CABAC) when client advertises it; fallback to Constrained Baseline (42e01f).
	fmtp := "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"
	if strings.Contains(strings.ToLower(sdp), "profile-level-id=4d00") {
		fmtp = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=4d001f"
	}
	return webrtc.RTPCodecCapability{
		MimeType:    webrtc.MimeTypeH264,
		ClockRate:   90000,
		SDPFmtpLine: fmtp,
	}
}

// sdpSupportsCodec checks whether the video media section of an SDP offer
// advertises the given codec (H264 or H265/HEVC).
func sdpSupportsCodec(sdp string, codec encoder.Codec) bool {
	inVideo := false
	for _, line := range strings.Split(sdp, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "m=") {
			inVideo = strings.HasPrefix(line, "m=video ")
			continue
		}
		if !inVideo || !strings.HasPrefix(line, "a=rtpmap:") {
			continue
		}
		upper := strings.ToUpper(line)
		switch codec {
		case encoder.CodecH265:
			if strings.Contains(upper, " H265/") || strings.Contains(upper, " HEVC/") {
				return true
			}
		case encoder.CodecH264:
			if strings.Contains(upper, " H264/") {
				return true
			}
		}
	}
	return false
}

func (s *Server) negotiateCodec(sdp, requested string, role Role) (chosen encoder.Codec, mode string, err error) {
	s.mu.Lock()
	activePeers := len(s.peers)
	currentCodec := s.encodeCfg.Codec
	defaultMode := s.codecMode
	s.mu.Unlock()

	mode = strings.ToLower(strings.TrimSpace(requested))
	if mode == "" {
		mode = defaultMode
		if mode == "" {
			mode = "auto"
		}
	}
	hasH265 := sdpSupportsCodec(sdp, encoder.CodecH265)
	hasH264 := sdpSupportsCodec(sdp, encoder.CodecH264)

	switch mode {
	case "auto":
		// If another peer is already streaming and the new client supports the
		// active codec, reuse it; otherwise prefer H.265 when supported.
		if activePeers > 0 && ((currentCodec == encoder.CodecH265 && hasH265) || (currentCodec == encoder.CodecH264 && hasH264)) {
			chosen = currentCodec
		} else if hasH265 {
			chosen = encoder.CodecH265
		} else if hasH264 {
			chosen = encoder.CodecH264
		} else {
			return "", mode, fmt.Errorf("client SDP advertises neither H.265 nor H.264 video codec")
		}
	case string(encoder.CodecH265):
		if !hasH265 {
			return "", mode, fmt.Errorf("browser SDP does not support H.265/HEVC WebRTC decoding")
		}
		chosen = encoder.CodecH265
	case string(encoder.CodecH264):
		if !hasH264 {
			return "", mode, fmt.Errorf("browser SDP does not support H.264 WebRTC decoding")
		}
		chosen = encoder.CodecH264
	default:
		return "", mode, fmt.Errorf("unsupported codec %q (expected auto, h264, or h265)", mode)
	}

	if !role.CanControl() && activePeers > 0 && chosen != currentCodec {
		// Read-only viewer cannot switch an active controller's codec.
		if (currentCodec == encoder.CodecH265 && hasH265) || (currentCodec == encoder.CodecH264 && hasH264) {
			chosen = currentCodec
		}
	}
	return chosen, mode, nil
}

func (s *Server) handleWebRTCOffer(w http.ResponseWriter, r *http.Request, role Role) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.closed.Load() {
		writeJSONError(w, http.StatusServiceUnavailable, "", "server closing", false)
		return
	}
	var req offerRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil || req.SDP == "" {
		writeJSONError(w, http.StatusBadRequest, backend.ErrInvalidInput, "invalid SDP offer", true)
		return
	}

	chosenCodec, codecMode, err := s.negotiateCodec(req.SDP, req.Codec, role)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, backend.ErrInvalidInput, err.Error(), true)
		return
	}
	if s.cfg.Capture != nil {
		// Warm up V4L2 capture in parallel with WebRTC ICE/SDP setup.
		s.cfg.Capture.Touch()
	}
	if role.CanControl() && (req.Bitrate > 0 || req.FPS > 0) {
		if _, err := s.applyStreamParams(codecMode, req.Bitrate, req.FPS, nil); err != nil {
			writeJSONError(w, http.StatusBadRequest, backend.ErrInvalidInput, err.Error(), true)
			return
		}
	}
	s.mu.Lock()
	if role.CanControl() || len(s.peers) == 0 {
		s.codecMode = codecMode
		s.encodeCfg.Codec = chosenCodec
	}
	ecfg := s.encodeCfg
	s.mu.Unlock()

	me := &webrtc.MediaEngine{}
	if err := me.RegisterDefaultCodecs(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "", err.Error(), false)
		return
	}
	_ = me.RegisterHeaderExtension(
		webrtc.RTPHeaderExtensionCapability{URI: playoutDelayURI},
		webrtc.RTPCodecTypeVideo,
	)
	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(me, ir); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "", err.Error(), false)
		return
	}
	ir.Add(&playoutDelayFactory{})
	se := webrtc.SettingEngine{}
	se.SetIncludeLoopbackCandidate(true)
	api := webrtc.NewAPI(
		webrtc.WithMediaEngine(me),
		webrtc.WithInterceptorRegistry(ir),
		webrtc.WithSettingEngine(se),
	)
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "", err.Error(), false)
		return
	}

	track, err := webrtc.NewTrackLocalStaticSample(codecCapability(chosenCodec, req.SDP), "video", "kvm-node")
	if err != nil {
		_ = pc.Close()
		writeJSONError(w, http.StatusInternalServerError, "", err.Error(), false)
		return
	}
	rtpSender, err := pc.AddTrack(track)
	if err != nil {
		_ = pc.Close()
		writeJSONError(w, http.StatusInternalServerError, "", err.Error(), false)
		return
	}

	// Read incoming RTCP packets to catch PLI/FIR keyframe requests.
	go func() {
		rtcpBuf := make([]byte, 1500)
		for {
			n, _, rerr := rtpSender.Read(rtcpBuf)
			if rerr != nil {
				return
			}
			pkts, perr := rtcp.Unmarshal(rtcpBuf[:n])
			if perr != nil {
				continue
			}
			for _, pkt := range pkts {
				switch pkt.(type) {
				case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
					s.RequestIDR()
				}
			}
		}
	}()

	s.mu.Lock()
	s.nextPeerID++
	peerID := fmt.Sprintf("p%d", s.nextPeerID)
	s.mu.Unlock()

	peer := &peerSession{
		id:        peerID,
		role:      role,
		principal: fmt.Sprintf("web/%s", peerID),
		codec:     chosenCodec,
		server:    s,
		pc:        pc,
		track:     track,
		stopCh:    make(chan struct{}),
	}

	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() != "kvm-input" {
			return
		}
		peer.mu.Lock()
		peer.dc = dc
		peer.mu.Unlock()

		dc.OnOpen(func() {
			peer.pushState()
			go func() {
				tick := time.NewTicker(500 * time.Millisecond)
				defer tick.Stop()
				for {
					select {
					case <-peer.stopCh:
						return
					case <-tick.C:
						// Keep the control lease alive while this WebRTC DataChannel
						// remains open and connected so background tab timer throttling
						// or brief WAN jitter never revokes user control.
						if s.cfg.Control != nil && dc.ReadyState() == webrtc.DataChannelStateOpen &&
							pc.ConnectionState() == webrtc.PeerConnectionStateConnected {
							peer.mu.Lock()
							lease := peer.lease
							peer.mu.Unlock()
							if lease != 0 && !s.cfg.Control.Heartbeat(lease) {
								peer.mu.Lock()
								if peer.lease == lease {
									peer.lease = 0
								}
								peer.mu.Unlock()
							}
						}
						peer.pushState()
					}
				}
			}()
		})
		dc.OnMessage(func(msg webrtc.DataChannelMessage) {
			peer.handleDCMessage(msg.Data)
		})
		dc.OnClose(func() {
			peer.clearLease()
		})
	})

	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateConnected:
			peer.mu.Lock()
			if peer.discTimer != nil {
				peer.discTimer.Stop()
				peer.discTimer = nil
			}
			peer.mu.Unlock()
			s.RequestIDR()
		case webrtc.PeerConnectionStateDisconnected:
			// Transient ICE disconnection: release any held keys safely without
			// revoking the lease, and allow a 20s recovery window before teardown.
			peer.mu.Lock()
			lease := peer.lease
			if !peer.closed && peer.discTimer == nil {
				peer.discTimer = time.AfterFunc(20*time.Second, func() {
					s.removePeer(peerID)
				})
			}
			peer.mu.Unlock()
			if lease != 0 && s.cfg.Control != nil {
				_ = s.cfg.Control.ClearInputs(lease)
			}
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			s.removePeer(peerID)
		}
	})

	offer := webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: req.SDP}
	if err := pc.SetRemoteDescription(offer); err != nil {
		_ = pc.Close()
		writeJSONError(w, http.StatusBadRequest, backend.ErrInvalidInput, "SetRemoteDescription: "+err.Error(), true)
		return
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		_ = pc.Close()
		writeJSONError(w, http.StatusInternalServerError, "", "CreateAnswer: "+err.Error(), false)
		return
	}
	gatherDone := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		_ = pc.Close()
		writeJSONError(w, http.StatusInternalServerError, "", "SetLocalDescription: "+err.Error(), false)
		return
	}
	select {
	case <-gatherDone:
	case <-r.Context().Done():
		_ = pc.Close()
		return
	case <-time.After(5 * time.Second):
	}

	s.addPeer(peer)
	auditLog(s.logger, peer.principal, role, "webrtc_connect", fmt.Sprintf("addr=%s codec=%s mode=%s", r.RemoteAddr, chosenCodec, codecMode), nil)

	localDesc := pc.LocalDescription()
	writeJSON(w, http.StatusOK, answerResponse{
		SDP:       localDesc.SDP,
		Type:      localDesc.Type.String(),
		PeerID:    peerID,
		Role:      role,
		Codec:     string(chosenCodec),
		CodecMode: codecMode,
		Bitrate:   ecfg.Bitrate,
		TargetFPS: ecfg.FPS,
	})
}

func (s *Server) addPeer(p *peerSession) {
	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		p.close()
		return
	}
	s.peers[p.id] = p
	s.forceIDR.Store(true)
	if !s.encActive && s.cfg.EncoderFactory != nil {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		s.encActive = true
		s.encCancel = cancel
		s.encDone = done
		go s.runEncoderLoop(ctx, done)
	}
	s.mu.Unlock()
	if s.cfg.Capture != nil {
		s.cfg.Capture.Acquire()
	}
	s.NotifyFrame()
}

func (s *Server) removePeer(id string) {
	s.mu.Lock()
	p, ok := s.peers[id]
	if ok {
		delete(s.peers, id)
	}
	var encCancel context.CancelFunc
	if len(s.peers) == 0 && s.encActive {
		encCancel = s.encCancel
		s.encActive = false
		s.encCancel = nil
		s.encDone = nil
	}
	s.mu.Unlock()

	if ok {
		p.close()
		if s.cfg.Capture != nil {
			s.cfg.Capture.Release()
		}
	}
	if encCancel != nil {
		encCancel()
	}
}

// lumaGrid samples YUYV luma on an 8x8 stride (~0.2ms for 1080p) to ignore
// 1-4 LSB HDMI capture noise while immediately catching cursor, text, or window changes.
type lumaGrid struct {
	w, h int
	gen  uint64
	buf  []byte
}

func (g *lumaGrid) changed(f *capture.Frame, threshold int) bool {
	if f == nil || f.Pixel != "YUYV" || f.Width < 16 || f.Height < 16 {
		return true
	}
	const step = 8
	cols := (f.Width + step - 1) / step
	rows := (f.Height + step - 1) / step
	n := cols * rows
	if g.w != f.Width || g.h != f.Height || g.gen != f.Generation || len(g.buf) != n {
		g.w, g.h, g.gen = f.Width, f.Height, f.Generation
		if cap(g.buf) < n {
			g.buf = make([]byte, n)
		} else {
			g.buf = g.buf[:n]
		}
		idx := 0
		for y := 0; y < f.Height; y += step {
			row := f.Data[y*f.Stride:]
			for x := 0; x < f.Width; x += step {
				g.buf[idx] = row[x*2]
				idx++
			}
		}
		return true
	}
	diffCount := 0
	strongDiff := false
	idx := 0
	for y := 0; y < f.Height; y += step {
		row := f.Data[y*f.Stride:]
		for x := 0; x < f.Width; x += step {
			v := row[x*2]
			d := int(v) - int(g.buf[idx])
			if d < 0 {
				d = -d
			}
			if d > threshold {
				diffCount++
				if d >= threshold*2 {
					strongDiff = true
				}
				g.buf[idx] = v
			}
			idx++
		}
	}
	return strongDiff || diffCount >= 2
}

func (s *Server) runEncoderLoop(ctx context.Context, done chan struct{}) {
	defer close(done)
	var enc encoder.Encoder
	defer func() {
		if enc != nil {
			_ = enc.Close()
		}
	}()

	var lastVer uint64
	var lastGen uint64
	var lastSentAt time.Time
	var grid lumaGrid
	settleLeft := 0
	const staticKeepalive = time.Second
	const lumaDeadband = 8

	s.mu.Lock()
	tickFPS := max(1, s.encodeCfg.FPS)
	s.mu.Unlock()
	ticker := time.NewTicker(time.Second / time.Duration(tickFPS))
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.frameSig:
		case <-ticker.C:
		}

		s.mu.Lock()
		targetCfg := s.encodeCfg
		throttle := s.staticThrottle
		s.mu.Unlock()
		if max(1, targetCfg.FPS) != tickFPS {
			tickFPS = max(1, targetCfg.FPS)
			ticker.Reset(time.Second / time.Duration(tickFPS))
		}

		// Grab the newest available frame; if unchanged, skip unless IDR requested.
		after := lastVer
		if s.forceIDR.Load() {
			after = 0
		}
		frame, ver := s.cfg.Video.Latest(after)
		if frame == nil {
			continue
		}
		if ver > lastVer+1 && lastVer > 0 {
			s.encDrops.Add(ver - lastVer - 1)
		}
		lastVer = ver

		targetCfg.Width = frame.Width
		targetCfg.Height = frame.Height
		needReopen := enc == nil || enc.Config() != targetCfg
		forceIDR := s.forceIDR.Load() || frame.Generation != lastGen || needReopen

		// Static-frame deadband throttle: zero added latency on any change,
		// 2 trailing crisp-up frames after motion stops, then 1 fps keepalive.
		if throttle && !forceIDR {
			if grid.changed(frame, lumaDeadband) {
				settleLeft = 2
			} else if settleLeft > 0 {
				settleLeft--
			} else if !lastSentAt.IsZero() && time.Since(lastSentAt) < staticKeepalive {
				frame.Release()
				continue
			}
		} else {
			grid.changed(frame, lumaDeadband)
			settleLeft = 2
		}

		if needReopen {
			if enc != nil {
				_ = enc.Close()
				enc = nil
			}
			var err error
			enc, err = s.cfg.EncoderFactory(targetCfg)
			if err != nil {
				frame.Release()
				s.logger.Printf("[encoder] open %s %dx%d@%dfps %dbps failed: %v",
					targetCfg.Codec, targetCfg.Width, targetCfg.Height, targetCfg.FPS, targetCfg.Bitrate, err)
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
				}
				continue
			}
			forceIDR = true
		}

		if s.forceIDR.Swap(false) || frame.Generation != lastGen {
			forceIDR = true
		}
		lastGen = frame.Generation

		pkt, err := enc.Encode(ctx, frame, forceIDR)
		frame.Release()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.logger.Printf("[encoder] encode failed: %v", err)
			_ = enc.Close()
			enc = nil
			continue
		}
		s.lastEncMS.Store(pkt.EncodeTime.Microseconds())
		s.encFrames.Add(1)

		if len(pkt.Data) == 0 {
			continue
		}
		now := time.Now()
		dur := pkt.Duration
		if !lastSentAt.IsZero() {
			if wallDelta := now.Sub(lastSentAt); wallDelta >= 5*time.Millisecond && wallDelta <= 2*time.Second {
				dur = wallDelta
			}
		}
		lastSentAt = now
		sample := media.Sample{
			Data:     pkt.Data,
			Duration: dur,
		}

		activeCodec := enc.Config().Codec
		s.mu.Lock()
		tracks := make([]*webrtc.TrackLocalStaticSample, 0, len(s.peers))
		for _, p := range s.peers {
			if p.codec == activeCodec {
				tracks = append(tracks, p.track)
			}
		}
		s.mu.Unlock()

		for _, tr := range tracks {
			_ = tr.WriteSample(sample)
		}
	}
}
