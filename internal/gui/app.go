// Package gui owns MyGo views. Only this package depends on MyGo.
package gui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"golang.org/x/sys/unix"

	"kvm-hub/internal/capture"
	"kvm-hub/internal/hid"
	"kvm-hub/internal/kvm"
	"kvm-hub/internal/settings"
)

type connection struct {
	bridge *hid.Bridge
	err    error
}
type app struct {
	cfg, draft      settings.Settings
	win             *mygo.Window
	theme           *ui.Theme
	feed            *capture.Feed
	cancel          context.CancelFunc
	opening         chan connection
	videoDone       chan struct{}
	bridge          *hid.Bridge
	input           input
	preview         preview
	panel           bool
	devices, ports  []string
	size, rate      string
	notice, metrics string
	lastTick        time.Time
	views           int
	bench           *measurement
}

func (a *app) startVideo() {
	a.stopVideo()
	a.feed = &capture.Feed{}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.videoDone = make(chan struct{})
	a.preview.viewport.Active, _ = a.cfg.Active()
	a.preview.viewport.Mode = a.cfg.Fit
	go func(feed *capture.Feed, cfg settings.Settings, done chan struct{}) {
		defer close(done)
		feed.Run(ctx, cfg.Video, !cfg.Continuous, a.win.Invalidate)
	}(a.feed, a.cfg, a.videoDone)
}
func (a *app) stopVideo() {
	a.input.release()
	if a.cancel != nil {
		a.cancel()
		<-a.videoDone
		a.cancel = nil
	}
	a.preview.clear()
}
func (a *app) disconnect() {
	a.input.release()
	if a.input.session != nil {
		a.input.session.Close()
		a.input.session = nil
	}
	if a.bridge != nil {
		a.bridge.Close()
		a.bridge = nil
	}
}
func (a *app) connect() {
	if a.opening != nil {
		return
	}
	a.disconnect()
	if a.cfg.Port == "off" || a.cfg.Port == "" {
		return
	}
	a.opening = make(chan connection, 1)
	go func(path string, ch chan connection) {
		b, err := hid.Open(path)
		ch <- connection{b, err}
	}(a.cfg.Port, a.opening)
}
func (a *app) shutdown() {
	a.disconnect()
	a.stopVideo()
	if a.opening != nil {
		if b := (<-a.opening).bridge; b != nil {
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
func (a *app) poll() {
	select {
	case res := <-a.opening:
		a.opening = nil
		if res.err != nil {
			a.notice = res.err.Error()
		} else {
			a.bridge = res.bridge
			a.input.session = kvm.NewSession(res.bridge)
			a.notice = ""
		}
	default:
	}
	s, e := a.feed.Status()
	if a.input.lease != 0 && (e != nil || time.Since(s.Last) > 500*time.Millisecond || !a.input.session.Heartbeat(a.input.lease)) {
		a.input.release()
	}
	if elapsed := time.Since(a.lastTick); elapsed >= time.Second {
		fps, _ := s.Rates()
		a.metrics = fmt.Sprintf("采集 %.1f fps     预览 %.1f fps     取帧 %.2f ms     跳过 %d     缺口 %d", fps, float64(a.preview.frames-a.views)/elapsed.Seconds(), float64(a.preview.latency)/1e6, s.Skipped, s.Gaps)
		a.views = a.preview.frames
		a.lastTick = time.Now()
	}
}

func (a *app) image() {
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
	if a.bench != nil {
		a.bench.record(a.preview.latency)
	}
}
func (a *app) snapshot() {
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
	go func() {
		defer shot.Release()
		err := shot.Save(path)
		a.win.Update(func() {
			if err != nil {
				a.notice = err.Error()
			} else {
				a.notice = "已保存 " + path
			}
		})
	}()
}

func (a *app) edit() {
	a.input.release()
	a.panel = true
	a.draft = a.cfg
	a.devices = []string{a.cfg.Video.Device}
	for _, d := range capture.Devices() {
		if !slices.Contains(a.devices, d.Path) {
			a.devices = append(a.devices, d.Path)
		}
	}
	a.ports = []string{"off"}
	a.ports = append(a.ports, hid.Ports()...)
	if a.cfg.Port != "" && !slices.Contains(a.ports, a.cfg.Port) {
		a.ports = append(a.ports, a.cfg.Port)
	}
	a.size = fmt.Sprintf("%dx%d", a.cfg.Video.Width, a.cfg.Video.Height)
	a.rate = fmt.Sprint(a.cfg.Video.FPS)
}
func (a *app) apply() {
	cfg := a.draft
	if _, e := fmt.Sscanf(a.size, "%dx%d", &cfg.Video.Width, &cfg.Video.Height); e != nil {
		a.notice = e.Error()
		return
	}
	if _, e := fmt.Sscan(a.rate, &cfg.Video.FPS); e != nil {
		a.notice = e.Error()
		return
	}
	if e := cfg.Save(); e != nil {
		a.notice = e.Error()
		return
	}
	a.panel = false
	a.cfg = cfg
	a.notice = "设置已保存"
	a.startVideo()
	a.connect()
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
	var p95 time.Duration
	if len(m.times) > 0 {
		slices.Sort(m.times)
		p95 = m.times[(len(m.times)*95-1)/100]
	}
	fmt.Printf("seconds=%.2f capture=%.2f updates=%.2f p95=%v cpu=%.2f%% skipped_total=%d gaps_total=%d\n", elapsed, (float64(s.Frames)-float64(m.frames))/elapsed, float64(len(m.times))/elapsed, p95, (cpu()-m.cpu)*100/elapsed, s.Skipped, s.Gaps)
}

// Run's timed mode only measures preview. No serial device is opened.
func Run(ctx context.Context, cfg settings.Settings, duration time.Duration) error {
	a := &app{cfg: cfg, theme: ui.DarkTheme(), lastTick: time.Now()}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	var failed bool
	mygo.App.WhenReady(func() {
		a.win = mygo.NewWindow(mygo.WindowOptions{Title: "KVM Hub", Width: 1280, Height: 824, MinWidth: 880, MinHeight: 480, Content: ui.View(a.view)})
		a.win.OnBlur(a.input.release)
		a.win.OnMinimize(a.input.release)
		a.win.OnHide(a.input.release)
		a.win.OnClosed(func() { a.input.release(); cancel() })
		a.startVideo()
		if duration == 0 {
			a.connect()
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
							a.bench.report(s)
							failed = e != nil || s.Frames <= a.bench.frames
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
