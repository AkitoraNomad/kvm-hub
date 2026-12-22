package transport

import (
	"context"
	"log"
	"sync"
	"time"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/capture"
)

// CaptureController manages on-demand video capture power state: wake on peer
// connect or HTTP sample/action activity, and stop V4L2 streaming after an idle
// window with no connected peers.
type CaptureController interface {
	Acquire()
	Release()
	Touch()
	WaitReady(ctx context.Context) error
	Sleeping() bool
}

// IdleCapture wraps a backend.Video feed with automatic idle sleep/wake and
// serialized V4L2 stop/start transitions so two capture loops never overlap on
// the same video device.
type IdleCapture struct {
	root        context.Context
	feed        backend.Video
	logger      *log.Logger
	idleTimeout time.Duration

	mu         sync.Mutex
	cfg        capture.Config
	notify     func()
	peers      int
	holdUntil  time.Time
	running    bool
	closed     bool
	cancel     context.CancelFunc
	done       chan struct{}
	prevDone   chan struct{}
	sleepTimer *time.Timer
	frameCh    chan struct{}
}

// NewIdleCapture creates an on-demand capture controller.
// If idleTimeout <= 0, auto-sleep is disabled and capture runs continuously.
func NewIdleCapture(root context.Context, feed backend.Video, cfg capture.Config, idleTimeout time.Duration, logger *log.Logger) *IdleCapture {
	if logger == nil {
		logger = log.Default()
	}
	return &IdleCapture{
		root:        root,
		feed:        feed,
		cfg:         cfg,
		idleTimeout: idleTimeout,
		logger:      logger,
		frameCh:     make(chan struct{}),
	}
}

// SetNotify registers the downstream frame notification callback (e.g. Server.NotifyFrame).
func (c *IdleCapture) SetNotify(fn func()) {
	c.mu.Lock()
	c.notify = fn
	c.mu.Unlock()
}

// Start initializes capture: runs immediately when auto-sleep is disabled, or
// stays in low-power standby until the first WebRTC peer or sample request.
func (c *IdleCapture) Start() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	if c.idleTimeout <= 0 {
		c.startLocked("startup")
		return
	}
	c.logger.Printf("video capture standby: device=%s %dx%d@%dfps %s (idle_timeout=%s)",
		c.cfg.Device, c.cfg.Width, c.cfg.Height, c.cfg.FPS, c.cfg.Format, c.idleTimeout)
}

func (c *IdleCapture) onFrame() {
	c.mu.Lock()
	close(c.frameCh)
	c.frameCh = make(chan struct{})
	notify := c.notify
	c.mu.Unlock()
	if notify != nil {
		notify()
	}
}

func (c *IdleCapture) startLocked(reason string) {
	if c.running || c.closed || c.root.Err() != nil {
		return
	}
	cctx, cancel := context.WithCancel(c.root)
	done := make(chan struct{})
	prev := c.prevDone
	cfg := c.cfg
	c.running = true
	c.cancel = cancel
	c.done = done
	c.prevDone = nil

	go func() {
		defer close(done)
		if prev != nil {
			<-prev
		}
		if cctx.Err() != nil {
			return
		}
		c.logger.Printf("video capture starting (%s): device=%s %dx%d@%dfps %s",
			reason, cfg.Device, cfg.Width, cfg.Height, cfg.FPS, cfg.Format)
		// dedup=false so WebRTC encoder gets steady frame cadence when active.
		c.feed.Run(cctx, cfg, false, c.onFrame)
	}()
}

func (c *IdleCapture) cancelRunningLocked() {
	if !c.running {
		return
	}
	if c.cancel != nil {
		c.cancel()
	}
	c.prevDone = c.done
	c.cancel = nil
	c.done = nil
	c.running = false
}

func (c *IdleCapture) stopTimerLocked() {
	if c.sleepTimer != nil {
		c.sleepTimer.Stop()
		c.sleepTimer = nil
	}
}

func (c *IdleCapture) scheduleSleepLocked() {
	if c.idleTimeout <= 0 {
		return
	}
	if c.peers > 0 || !c.running || c.closed {
		c.stopTimerLocked()
		return
	}
	wait := time.Until(c.holdUntil)
	if wait <= 0 {
		c.stopTimerLocked()
		c.logger.Printf("video capture sleeping (idle for %s)", c.idleTimeout)
		c.cancelRunningLocked()
		return
	}
	c.stopTimerLocked()
	c.sleepTimer = time.AfterFunc(wait, c.checkSleep)
}

func (c *IdleCapture) checkSleep() {
	c.mu.Lock()
	c.scheduleSleepLocked()
	c.mu.Unlock()
}

// Acquire holds capture awake for an active streaming peer.
func (c *IdleCapture) Acquire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.peers++
	c.stopTimerLocked()
	if !c.running {
		c.startLocked("peer")
	}
}

// Release releases a streaming peer hold and schedules idle sleep if no peers remain.
func (c *IdleCapture) Release() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peers > 0 {
		c.peers--
	}
	if c.peers == 0 && c.idleTimeout > 0 && !c.closed {
		hold := time.Now().Add(c.idleTimeout)
		if hold.After(c.holdUntil) {
			c.holdUntil = hold
		}
		c.scheduleSleepLocked()
	}
}

// Touch wakes capture (if sleeping) and extends the idle sleep deadline.
func (c *IdleCapture) Touch() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	if c.idleTimeout > 0 {
		hold := time.Now().Add(c.idleTimeout)
		if hold.After(c.holdUntil) {
			c.holdUntil = hold
		}
	}
	if !c.running {
		c.startLocked("request")
	}
	c.scheduleSleepLocked()
}

// WaitReady wakes capture if needed and waits briefly for a fresh video frame.
func (c *IdleCapture) WaitReady(ctx context.Context) error {
	c.Touch()
	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for {
		c.mu.Lock()
		ch := c.frameCh
		closed := c.closed
		c.mu.Unlock()

		st, err := c.feed.Status()
		if err == nil && st.Width > 0 && capture.Fresh(st.Last) {
			return nil
		}
		if closed {
			return context.Canceled
		}
		select {
		case <-waitCtx.Done():
			return waitCtx.Err()
		case <-ch:
		}
	}
}

// Sleeping reports whether capture is intentionally paused in idle standby.
func (c *IdleCapture) Sleeping() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.running && !c.closed
}

// SetFPS updates the capture frame rate; restarts V4L2 only if currently awake.
func (c *IdleCapture) SetFPS(fps int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cfg.FPS == fps {
		return nil
	}
	c.cfg.FPS = fps
	if c.running && !c.closed {
		c.cancelRunningLocked()
		c.startLocked("fps_change")
	}
	return nil
}

// Stop permanently shuts down capture and waits for the active V4L2 loop to exit.
func (c *IdleCapture) Stop() {
	c.mu.Lock()
	c.closed = true
	c.stopTimerLocked()
	if c.cancel != nil {
		c.cancel()
	}
	done := c.done
	prev := c.prevDone
	c.cancel = nil
	c.done = nil
	c.prevDone = nil
	c.running = false
	c.mu.Unlock()

	if done != nil {
		<-done
	}
	if prev != nil {
		<-prev
	}
}
