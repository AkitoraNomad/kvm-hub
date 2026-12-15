// Package gui owns MyGo views. Only this package depends on MyGo.
package gui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"golang.org/x/sys/unix"

	"kvm-hub/internal/backend"
	"kvm-hub/internal/capture"
	"kvm-hub/internal/kvm"
	"kvm-hub/internal/kwin"
	"kvm-hub/internal/settings"
	"kvm-hub/internal/wayland"
)

type connection struct {
	control backend.Control
	err     error
}

type pairResult struct {
	port string
	err  error
}

type app struct {
	dashboard
	display           atomic.Bool
	cfg, draft        settings.Settings
	win               *mygo.Window
	native            *wayland.Window
	theme             *ui.Theme
	driver            backend.Provider
	feed              backend.Video
	cancel            context.CancelFunc
	opening           chan connection
	pairing           chan pairResult
	pairCancel        context.CancelFunc
	videoDone         chan struct{}
	saving            chan string
	reopen            bool
	input             input
	allowTouchpad     func() (func() error, error)
	preview           preview
	panel             bool
	devices, ports    []string
	videoPaths        map[string]string
	videoNode         string
	formats           map[string][]string
	modes             []capture.Mode
	size, rate, limit string
	refresh           atomic.Bool
	notice, metrics   string
	lastTick          time.Time
	retryAt           time.Time
	views             int
	bench             *measurement
	timed             bool
}

func (a *app) updateVideoNode() {
	a.videoNode = a.driver.DisplayNode(a.cfg.Video.Device)
	if a.videoNode == "" {
		a.videoNode = "未选择"
	}
}
func (a *app) startVideo() {
	a.stopVideo()
	a.updateVideoNode()
	a.feed = a.driver.NewVideo()
	a.views = 0
	a.metrics = ""
	a.lastTick = time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.videoDone = make(chan struct{})
	a.preview.viewport.Active, _ = a.cfg.Active()
	a.preview.viewport.Mode = a.cfg.Fit
	a.refresh.Store(true)
	notify := a.win.Invalidate
	if a.native != nil && !a.cfg.MyGoOnly && a.cfg.Render == "packed" && a.cfg.Fit == "fit" {
		notify = a.videoNotifier(ctx)
	}
	send := notify
	notify = func() {
		if a.display.Load() {
			send()
		}
	}
	go func(feed backend.Video, cfg settings.Settings, done chan struct{}) {
		defer close(done)
		if cfg.PreviewFPS == 0 {
			feed.Run(ctx, cfg.Video, !cfg.Continuous, notify)
			return
		}
		// Coalesce notifications separately from capture: the GUI consumes the
		// newest frame at each tick, without building a backlog of redraw requests.
		var dirty atomic.Bool
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			t := time.NewTicker(time.Second / time.Duration(cfg.PreviewFPS))
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if dirty.Swap(false) {
						a.refresh.Store(true)
						notify()
					}
				}
			}
		}()
		feed.Run(ctx, cfg.Video, !cfg.Continuous, func() { dirty.Store(true) })
		<-finished
	}(a.feed, a.cfg, a.videoDone)
}

// A dedicated layer needs no MyGo layout or parent repaint for each frame.
// Never wait for the main thread from the capture worker: stopVideo joins it.
func (a *app) videoNotifier(ctx context.Context) func() {
	dirty := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-dirty:
				mygo.RunOnMain(func() {
					if ctx.Err() != nil || !a.display.Load() {
						return
					}
					if a.preview.layer != nil {
						if _, err := a.feed.Status(); err == nil {
							a.image()
							if a.preview.layer != nil {
								return
							}
						}
					}
					a.win.Invalidate()
				})
			}
		}
	}()
	return func() {
		select {
		case dirty <- struct{}{}:
		default:
		}
	}
}

func (a *app) stopVideo() {
	a.stopService()
	a.input.release()
	if a.cancel != nil {
		a.cancel()
		<-a.videoDone
		a.cancel = nil
	}
	a.preview.clear()
}

func (a *app) disconnect() {
	a.cancelPairing()
	if a.listener != nil && a.controlEnabled {
		a.stopService()
	}
	a.input.release()
	if a.input.session != nil {
		a.input.session.Close()
		a.input.session = nil
	}
}

func (a *app) connect() {
	if a.opening != nil {
		a.reopen = true
		return
	}
	a.disconnect()
	a.retryAt = time.Time{}
	if a.cfg.Port == "off" || a.cfg.Port == "" {
		return
	}
	a.opening = make(chan connection, 1)
	driver, frames := a.driver, a.feed
	go func(path string, ch chan connection) {
		b, err := driver.OpenControl(frames, path, false)
		ch <- connection{b, err}
	}(a.cfg.Port, a.opening)
}

func (a *app) shutdown() {
	a.closeReader()
	a.disconnect()
	a.stopVideo()
	a.native.Close()
	if a.saving != nil {
		fmt.Fprintln(os.Stderr, <-a.saving)
	}
	if a.opening != nil {
		if b := (<-a.opening).control; b != nil {
			b.Close()
		}
	}
}

func (a *app) state() kvm.State {
	if a.input.session == nil {
		return kvm.State{}
	}
	return a.input.session.State()
}

func (a *app) pairBLE(pairer backend.BLEPairer) {
	ctx, cancel := context.WithCancel(context.Background())
	a.pairCancel = cancel
	ch := make(chan pairResult, 1)
	a.pairing = ch
	a.notice = ""
	go func() {
		port, err := pairer.PairBLE(ctx)
		ch <- pairResult{port, err}
	}()
}

func (a *app) cancelPairing() {
	if a.pairCancel != nil {
		a.pairCancel()
		a.pairCancel = nil
	}
}

func (a *app) poll() {
	select {
	case result := <-a.pairing:
		a.pairing = nil
		if a.pairCancel != nil {
			a.cancelPairing()
			if result.err != nil {
				a.notice = "蓝牙配对失败 · " + result.err.Error()
			} else if a.panel {
				if !slices.Contains(a.ports, result.port) {
					a.ports = append(a.ports, result.port)
				}
				a.draft.Port = result.port
				a.notice = "蓝牙已配对，点击「应用并重连」切换连接"
			}
		}
	default:
	}
	select {
	case a.notice = <-a.saving:
		a.saving = nil
	default:
	}
	select {
	case res := <-a.opening:
		a.opening = nil
		if a.reopen {
			a.reopen = false
			if res.control != nil {
				res.control.Close()
			}
			a.connect()
		} else if res.err != nil {
			a.notice = res.err.Error()
			if errors.Is(res.err, os.ErrNotExist) || strings.HasPrefix(a.cfg.Port, "ble://") {
				a.retryAt = time.Now().Add(3 * time.Second)
			}
		} else {
			a.input.session = res.control
			a.notice = ""
		}
	default:
	}
	// A failed transaction closes the transport. Re-handshake without
	// replaying input or granting the replacement connection a lease.
	if !a.timed && !a.panel && a.opening == nil {
		if errors.Is(a.state().Err, os.ErrClosed) || (!a.retryAt.IsZero() && time.Now().After(a.retryAt)) {
			a.connect()
		}
	}
	s, e := a.feed.Status()
	if a.listener != nil && a.controlEnabled && (!a.state().Ready || e != nil || time.Since(s.Last) > 750*time.Millisecond) {
		a.stopService()
		a.notice = "设备连接中断，已停止 MCP 控制"
	}
	if !a.input.takeoverUntil.IsZero() {
		if e != nil || time.Since(s.Last) > 500*time.Millisecond || !a.state().Ready || time.Now().After(a.input.takeoverUntil) {
			a.input.release()
			a.notice = "接管未完成，请检查设备后重新启用键鼠"
		} else {
			a.acquireLocal()
		}
	}
	if a.input.lockState() == wayland.Inactive {
		a.input.release()
		a.notice = "桌面已解除快捷键锁定，已释放控制"
	}
	if a.input.lease != 0 && (e != nil || time.Since(s.Last) > 500*time.Millisecond || !a.input.session.Heartbeat(a.input.lease)) {
		a.input.release()
	}
	if elapsed := time.Since(a.lastTick); elapsed >= time.Second {
		a.updateVideoNode()
		fps, _ := s.Rates()
		a.sampleRate(s.Frames, elapsed)
		a.metrics = fmt.Sprintf("采集 %.1f fps     预览 %.1f fps     取帧 %.2f ms     跳过 %d     缺口 %d", fps, float64(a.preview.frames-a.views)/elapsed.Seconds(), float64(a.preview.latency)/1e6, s.Skipped, s.Gaps)
		a.views = a.preview.frames
		a.lastTick = time.Now()
	}
}

func (a *app) image() {
	if a.cfg.PreviewFPS > 0 && !a.refresh.Swap(false) {
		return
	}
	f, v := a.feed.Latest(a.preview.version)
	if f == nil {
		return
	}
	if a.preview.generation != f.Generation {
		a.input.release()
	}
	a.preview.version = v
	if err := a.preview.update(f, a.cfg.Render); err != nil {
		a.input.release()
		a.notice = err.Error()
		return
	}
	if a.preview.layer != nil {
		a.preview.present()
		a.preview.latency = time.Since(f.At)
	}
	if a.bench != nil {
		a.bench.record(a.preview.latency)
	}
}

func (a *app) snapshot() {
	if a.saving != nil {
		return
	}
	f, _ := a.feed.Latest(0)
	if f == nil {
		return
	}
	shot := f.Clone()
	f.Release()
	dir, e := os.UserHomeDir()
	if e != nil {
		a.notice = e.Error()
		shot.Release()
		return
	}
	path := filepath.Join(dir, "kvm-"+time.Now().Format("20060102-150405.000")+".png")
	// Bound snapshot memory independently of capture rate and disk throughput.
	a.saving = make(chan string, 1)
	go func(result chan<- string) {
		defer shot.Release()
		if err := shot.Save(path); err != nil {
			result <- err.Error()
			return
		}
		result <- "已保存 " + path
	}(a.saving)
}

func (a *app) edit() {
	a.input.release()
	a.panel = true
	a.draft = a.cfg
	a.videoChoices(a.driver.Devices())
	a.ports = []string{"off"}
	a.ports = append(a.ports, a.driver.Ports()...)
	if a.cfg.Port != "" && !slices.Contains(a.ports, a.cfg.Port) {
		a.ports = append(a.ports, a.cfg.Port)
	}
	a.size = fmt.Sprintf("%dx%d", a.cfg.Video.Width, a.cfg.Video.Height)
	a.rate = fmt.Sprint(a.cfg.Video.FPS)
	a.limit = fmt.Sprint(a.cfg.PreviewFPS)
	a.modes = a.driver.Modes(a.cfg.Video.Device, a.cfg.Video.Format)
}

// Keep the short node in the selector and the corresponding stable link
// from the same enumeration for applying the selection.
func (a *app) videoChoices(devices []capture.Device) {
	a.devices = nil
	a.videoPaths = map[string]string{}
	a.formats = map[string][]string{}
	for _, d := range devices {
		for _, f := range d.Formats {
			if f == "MJPG" || f == "YUYV" {
				a.formats[d.Path] = append(a.formats[d.Path], f)
			}
		}
		if len(a.formats[d.Path]) == 0 {
			continue
		}
		a.devices = append(a.devices, d.Path)
		a.videoPaths[d.Path] = d.PreferredPath()
		if d.ByID != "" && a.cfg.Video.Device == d.ByID {
			a.draft.Video.Device = d.Path
		}
	}
	if !slices.Contains(a.devices, a.draft.Video.Device) {
		a.devices = append(a.devices, a.draft.Video.Device)
	}
}

func (a *app) videoPath(node string) string {
	if path := a.videoPaths[node]; path != "" {
		return path
	}
	return node
}

func (a *app) apply() {
	cfg := a.draft
	cfg.Video.Device = a.videoPath(cfg.Video.Device)
	if a.win != nil {
		cfg.WindowWidth, cfg.WindowHeight = a.win.Size()
	}
	if _, e := fmt.Sscanf(a.size, "%dx%d", &cfg.Video.Width, &cfg.Video.Height); e != nil {
		a.notice = e.Error()
		return
	}
	if _, e := fmt.Sscan(a.rate, &cfg.Video.FPS); e != nil {
		a.notice = e.Error()
		return
	}
	if _, e := fmt.Sscan(a.limit, &cfg.PreviewFPS); e != nil {
		a.notice = e.Error()
		return
	}
	if e := cfg.Save(); e != nil {
		a.notice = e.Error()
		return
	}
	reopen := a.listener != nil && !a.controlEnabled
	a.panel = false
	a.cfg = cfg
	a.notice = "设置已保存"
	if a.listener != nil && a.controlEnabled {
		a.notice = "设置已保存，设备重连后请重新授权 MCP 控制"
	}
	a.startVideo()
	a.connect()
	if reopen {
		a.startService()
	}
}

type measurement struct {
	start  time.Time
	cpu    float64
	frames uint64
	times  []time.Duration
}

func cpu() float64 {
	var u unix.Rusage
	unix.Getrusage(unix.RUSAGE_SELF, &u)
	return float64(u.Utime.Nano()+u.Stime.Nano()) / 1e9
}

func (m *measurement) record(d time.Duration) { m.times = append(m.times, d) }
func (m *measurement) report(s capture.Stats) {
	elapsed := time.Since(m.start).Seconds()
	var p95, p99 time.Duration
	var u unix.Rusage
	unix.Getrusage(unix.RUSAGE_SELF, &u)
	if len(m.times) > 0 {
		slices.Sort(m.times)
		p95 = m.times[(len(m.times)*95-1)/100]
		p99 = m.times[(len(m.times)*99-1)/100]
	}
	fmt.Printf("seconds=%.2f capture=%.2f updates=%.2f p95=%v p99=%v peak_rss=%.1fMiB cpu=%.2f%% skipped_total=%d gaps_total=%d\n", elapsed, (float64(s.Frames)-float64(m.frames))/elapsed, float64(len(m.times))/elapsed, p95, p99, float64(u.Maxrss)/1024, (cpu()-m.cpu)*100/elapsed, s.Skipped, s.Gaps)
}

// Run's timed mode only measures preview. No serial device is opened.
func Run(ctx context.Context, cfg settings.Settings, duration time.Duration, launch Launch) error {
	if launch.Backend == nil {
		return errors.New("missing device backend")
	}
	a := &app{driver: launch.Backend, cfg: cfg, timed: duration > 0, theme: ui.DarkTheme(), lastTick: time.Now()}
	if slices.Contains(strings.Split(os.Getenv("XDG_CURRENT_DESKTOP"), ":"), "KDE") {
		a.allowTouchpad = kwin.AllowWhileTyping
	}
	a.home = duration == 0 && !launch.Desktop
	a.display.Store(!a.home)
	a.images = launch.Images
	if !a.timed {
		a.ocr = launch.Provider
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	failed := duration > 0
	mygo.App.WhenReady(func() {
		a.win = mygo.NewWindow(mygo.WindowOptions{Title: "KVM Hub", Width: cfg.WindowWidth, Height: cfg.WindowHeight, MinWidth: 880, MinHeight: 480, Content: ui.View(a.view)})
		a.native = wayland.Open(a.win.NativeHandle())
		a.win.OnBlur(a.input.release)
		hide := func() { a.input.release(); a.preview.detach() }
		a.win.OnMinimize(hide)
		a.win.OnHide(hide)
		a.win.OnClosed(func() { hide(); cancel() })
		a.startVideo()
		if duration == 0 {
			a.connect()
			if launch.MCP {
				a.startService()
			}
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := time.NewTicker(250 * time.Millisecond)
			defer t.Stop()
			started := time.Now()
			for {
				select {
				case <-ctx.Done():
					mygo.App.Quit()
					return
				case <-t.C:
					a.win.Update(func() {
						if ctx.Err() != nil {
							return
						}
						a.poll()
						if duration <= 0 {
							return
						}
						if a.bench == nil && time.Since(started) >= 3*time.Second {
							s, _ := a.feed.Status()
							a.bench = &measurement{start: time.Now(), cpu: cpu(), frames: s.Frames}
						} else if a.bench != nil && time.Since(a.bench.start) >= duration {
							s, e := a.feed.Status()
							fmt.Printf("mode=%s continuous=%t limit=%d viewport=%.0fx%.0f scale=%.2f ", a.preview.backend(), cfg.Continuous, cfg.PreviewFPS, a.preview.viewport.W, a.preview.viewport.H, a.preview.viewport.Scale)
							a.bench.report(s)
							failed = e != nil || s.Frames <= a.bench.frames || a.preview.frames == 0 || cfg.Continuous && len(a.bench.times) == 0
							cancel()
						}
					})
				}
			}
		}()
	})
	err := mygo.App.Run()
	cancel()
	wg.Wait()
	a.shutdown()
	if failed {
		return fmt.Errorf("no live capture during measurement")
	}
	return err
}
