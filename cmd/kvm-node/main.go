// Command kvm-node runs a headless Linux KVM hardware node (CGO_ENABLED=0).
// It exclusively owns V4L2 video capture and USB HID (Linux USB Gadget /dev/hidg*,
// ESP32-S3 serial, or BLE), streams hardware-encoded H.264/H.265 over WebRTC,
// arbitrates single-holder HID leases over DataChannel, and exposes role-scoped
// HTTP APIs for thin browser remote desktop and remote kvm-hub/MCP clients.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"kvm-hub/internal/backend/local"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/encoder"
	"kvm-hub/internal/hid"
	"kvm-hub/internal/settings"
	"kvm-hub/internal/transport"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if err := run(ctx, os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}

func supportedFPSFor(driver local.Provider, cfg capture.Config) []int {
	targetSize := fmt.Sprintf("%dx%d", cfg.Width, cfg.Height)
	var rates []int
	for _, m := range driver.Modes(cfg.Device, cfg.Format) {
		if m.Size != targetSize {
			continue
		}
		for _, rs := range m.Rates {
			rs = strings.TrimSpace(rs)
			if v, err := strconv.Atoi(rs); err == nil && v >= 5 && v <= 60 && !slices.Contains(rates, v) {
				rates = append(rates, v)
			}
		}
	}
	if len(rates) == 0 {
		rates = []int{10, 20, 30, 60}
	}
	slices.Sort(rates)
	return rates
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func run(ctx context.Context, args []string) error {
	driver := local.Provider{}
	defaultPort := hid.DefaultPort()
	if defaultPort == "" {
		if gports := hid.GadgetPorts(); len(gports) > 0 {
			defaultPort = gports[0]
		} else {
			defaultPort = "off"
		}
	}
	cfg := settings.Defaults(driver.Devices(), defaultPort)

	fs := flag.NewFlagSet("kvm-node", flag.ContinueOnError)
	cfg.Flags(fs)
	listen := fs.String("listen", ":8080", "HTTP/WebRTC listen address")
	listenTLS := fs.String("listen-tls", ":8443", "HTTPS/WebRTC listen address for Secure Context / Keyboard Lock (empty disables HTTPS)")
	tlsDir := fs.String("tls-dir", "", "directory for auto-generated self-signed TLS cert/key (default ~/.local/share/kvm-node/tls)")
	codec := fs.String("codec", "auto", "video codec mode: auto (prefer h265, fallback h264), h264, or h265")
	bitrate := fs.Int("bitrate", 6_000_000, "target video bitrate in bps")
	gop := fs.Int("gop", 300, "GOP length in frames (0 = 10*fps)")
	workerBin := fs.String("encoder-worker", encoder.FindDefaultWorker(), "path to native MPP encoder worker binary (kvm-mpp-enc)")
	encThreads := fs.Int("encoder-threads", 2, "NEON conversion threads for encoder worker")
	captureIdle := fs.Duration("capture-idle-timeout", 30*time.Second, "stop V4L2 capture after this idle duration with no clients (0 disables auto-sleep)")
	user := fs.String("user", envOr("KVM_NODE_USER", "akitora"), "web login username")
	pass := fs.String("password", envOr("KVM_NODE_PASSWORD", "akitora"), "web login password")
	token := fs.String("token", os.Getenv("KVM_NODE_TOKEN"), "optional bearer token (ai_gateway + controller + viewer)")
	ctrlToken := fs.String("controller-token", os.Getenv("KVM_NODE_CONTROLLER_TOKEN"), "optional controller-scoped bearer token")
	viewToken := fs.String("viewer-token", os.Getenv("KVM_NODE_VIEWER_TOKEN"), "optional read-only viewer bearer token")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}

	auth := transport.AuthConfig{
		Username:        *user,
		Password:        *pass,
		ViewerToken:     *viewToken,
		ControllerToken: *ctrlToken,
		AIGatewayToken:  *token,
	}
	if !auth.Configured() {
		return errors.New("authentication must be configured via -user/-password or token flags")
	}

	codecMode := strings.ToLower(strings.TrimSpace(*codec))
	if codecMode != "auto" && codecMode != string(encoder.CodecH264) && codecMode != string(encoder.CodecH265) {
		return fmt.Errorf("unsupported -codec %q (use auto, h264, or h265)", *codec)
	}
	initCodec := encoder.CodecH264
	if codecMode == string(encoder.CodecH265) {
		initCodec = encoder.CodecH265
	}
	encCfg := encoder.Config{
		Codec:   initCodec,
		FPS:     cfg.Video.FPS,
		Bitrate: *bitrate,
		GOP:     *gop,
	}

	var encFactory encoder.Factory
	if *workerBin != "" {
		encFactory = encoder.WorkerOptions{
			Binary:  *workerBin,
			Threads: *encThreads,
		}.Factory()
		log.Printf("hardware encoder worker: %s (codec_mode=%s bitrate=%d gop=%d threads=%d)",
			*workerBin, codecMode, encCfg.Bitrate, encCfg.GOP, *encThreads)
	} else {
		log.Printf("WARNING: no encoder worker found (-encoder-worker); WebRTC video track will stay idle (HTTP status/sample/HID remain active)")
	}

	feed := &capture.Feed{}
	var ctrl transport.ControlSession
	if cfg.Port != "" && cfg.Port != "off" {
		dev, err := hid.OpenDevice(cfg.Port)
		if err != nil {
			return fmt.Errorf("open HID %q: %w", cfg.Port, err)
		}
		lc := local.NewControl(feed, dev)
		// Tolerate transient WAN/WireGuard jitter and background tab throttling
		// without revoking the interactive control lease.
		lc.SetTTL(30 * time.Second)
		ctrl = lc
		defer ctrl.Close()
		log.Printf("HID device opened: %s (lease_ttl=30s)", cfg.Port)
	} else {
		log.Printf("HID disabled (-port off); running in video-only mode")
	}

	runner := transport.NewIdleCapture(ctx, feed, cfg.Video, *captureIdle, log.Default())
	srv, err := transport.NewServer(transport.ServerConfig{
		Video:          feed,
		Capture:        runner,
		Control:        ctrl,
		EncoderFactory: encFactory,
		EncodeConfig:   encCfg,
		CodecMode:      codecMode,
		SupportedFPS:   supportedFPSFor(driver, cfg.Video),
		OnSetFPS:       runner.SetFPS,
		Auth:           auth,
	})
	if err != nil {
		return err
	}
	defer srv.Close()

	runner.SetNotify(srv.NotifyFrame)
	runner.Start()
	defer runner.Stop()

	httpSrv := &http.Server{
		Addr:              *listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	var httpsSrv *http.Server
	if addr := strings.TrimSpace(*listenTLS); addr != "" {
		cert, certPath, terr := transport.EnsureSelfSignedTLS(*tlsDir)
		if terr != nil {
			log.Printf("WARNING: HTTPS disabled (self-signed cert failed: %v)", terr)
		} else {
			httpsSrv = &http.Server{
				Addr:              addr,
				Handler:           srv.Handler(),
				ReadHeaderTimeout: 10 * time.Second,
				TLSConfig: &tls.Config{
					MinVersion:   tls.VersionTLS12,
					Certificates: []tls.Certificate{cert},
				},
			}
			log.Printf("HTTPS self-signed certificate ready: %s", certPath)
		}
	}

	errCh := make(chan error, 2)
	go func() {
		log.Printf("kvm-node listening on http://%s", *listen)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	if httpsSrv != nil {
		go func() {
			log.Printf("kvm-node listening on https://%s (Secure Context / Keyboard Lock)", httpsSrv.Addr)
			if err := httpsSrv.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}

	select {
	case <-ctx.Done():
		log.Printf("shutting down kvm-node...")
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = httpSrv.Shutdown(shutCtx)
		if httpsSrv != nil {
			_ = httpsSrv.Shutdown(shutCtx)
		}
		shutCancel()
		srv.Close()
		runner.Stop()
		return nil
	case err := <-errCh:
		if httpsSrv != nil {
			_ = httpsSrv.Close()
		}
		_ = httpSrv.Close()
		srv.Close()
		return err
	}
}
