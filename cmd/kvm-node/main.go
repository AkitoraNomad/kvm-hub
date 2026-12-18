// Command kvm-node runs a headless Linux KVM hardware node (CGO_ENABLED=0).
// It exclusively owns V4L2 video capture and USB HID (Linux USB Gadget /dev/hidg*,
// ESP32-S3 serial, or BLE), streams hardware-encoded H.264/H.265 over WebRTC,
// arbitrates single-holder HID leases over DataChannel, and exposes role-scoped
// HTTP APIs for thin browser remote desktop and remote kvm-hub/MCP clients.
package main

import (
	"context"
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
	"sync"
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

type feedRunner struct {
	root   context.Context
	feed   *capture.Feed
	notify func()

	mu     sync.Mutex
	cfg    capture.Config
	cancel context.CancelFunc
	done   chan struct{}
}

func (r *feedRunner) startLocked() {
	cctx, cancel := context.WithCancel(r.root)
	done := make(chan struct{})
	cfg := r.cfg
	r.cancel = cancel
	r.done = done
	go func() {
		defer close(done)
		log.Printf("video capture starting: device=%s %dx%d@%dfps %s",
			cfg.Device, cfg.Width, cfg.Height, cfg.FPS, cfg.Format)
		// dedup=false so WebRTC encoder gets steady frame cadence when active.
		r.feed.Run(cctx, cfg, false, r.notify)
	}()
}

func (r *feedRunner) Start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.startLocked()
}

func (r *feedRunner) SetFPS(fps int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cfg.FPS == fps {
		return nil
	}
	if r.cancel != nil {
		r.cancel()
		<-r.done
	}
	r.cfg.FPS = fps
	r.startLocked()
	return nil
}

func (r *feedRunner) Stop() {
	r.mu.Lock()
	cancel := r.cancel
	done := r.done
	r.cancel = nil
	r.done = nil
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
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
	codec := fs.String("codec", "auto", "video codec mode: auto (prefer h265, fallback h264), h264, or h265")
	bitrate := fs.Int("bitrate", 6_000_000, "target video bitrate in bps")
	gop := fs.Int("gop", 300, "GOP length in frames (0 = 10*fps)")
	workerBin := fs.String("encoder-worker", encoder.FindDefaultWorker(), "path to native MPP encoder worker binary (kvm-mpp-enc)")
	encThreads := fs.Int("encoder-threads", 2, "NEON conversion threads for encoder worker")
	token := fs.String("token", os.Getenv("KVM_NODE_TOKEN"), "master token (ai_gateway + controller + viewer); auto-generated if all tokens empty")
	ctrlToken := fs.String("controller-token", os.Getenv("KVM_NODE_CONTROLLER_TOKEN"), "controller-scoped token")
	viewToken := fs.String("viewer-token", os.Getenv("KVM_NODE_VIEWER_TOKEN"), "read-only viewer token")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}

	auth := transport.AuthConfig{
		ViewerToken:     *viewToken,
		ControllerToken: *ctrlToken,
		AIGatewayToken:  *token,
	}
	if !auth.Configured() {
		auth.AIGatewayToken = transport.GenerateToken()
		log.Printf("generated session token (full access): %s", auth.AIGatewayToken)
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
		ctrl = local.NewControl(feed, dev)
		defer ctrl.Close()
		log.Printf("HID device opened: %s", cfg.Port)
	} else {
		log.Printf("HID disabled (-port off); running in video-only mode")
	}

	runner := &feedRunner{root: ctx, feed: feed, cfg: cfg.Video}
	srv, err := transport.NewServer(transport.ServerConfig{
		Video:          feed,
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

	runner.notify = srv.NotifyFrame
	runner.Start()
	defer runner.Stop()

	httpSrv := &http.Server{
		Addr:              *listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Printf("kvm-node listening on http://%s", *listen)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		log.Printf("shutting down kvm-node...")
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = httpSrv.Shutdown(shutCtx)
		shutCancel()
		srv.Close()
		runner.Stop()
		return nil
	case err := <-errCh:
		srv.Close()
		return err
	}
}
