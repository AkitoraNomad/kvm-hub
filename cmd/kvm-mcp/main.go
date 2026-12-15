// kvm-mcp speaks MCP over stdin/stdout. Diagnostics go to stderr only.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"kvm-hub/internal/backend"
	"kvm-hub/internal/backend/local"
	"kvm-hub/internal/layout"
	"kvm-hub/internal/mcp"
	"kvm-hub/internal/ocr"
	"kvm-hub/internal/settings"
	"kvm-hub/internal/vision"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if e := run(ctx); e != nil && ctx.Err() == nil {
		log.Fatal(e)
	}
}
func run(ctx context.Context) error {
	cfg := settings.Base()
	cfg.Video.Device, cfg.Port = "auto", "auto"
	cfg.Flags(flag.CommandLine)
	relay := flag.Bool("connect", false, "use the running local KVM Hub service; no direct hardware access")
	offline := flag.String("image", "", "offline PNG or JPEG fixture")
	provider := ocr.Flags(flag.CommandLine)
	layoutCfg := layout.Flags(flag.CommandLine)
	input := flag.String("input", "off", "input authority: off, move, or control (requires an idle HID bridge)")
	images := flag.Bool("allow-images", false, "enable explicit screenshot requests")
	desktop := flag.Bool("desktop-keys", false, "allow launcher, IDE shortcuts and Enter (can execute commands, requires -input control)")
	edit := flag.Bool("edit-keys", false, "allow BACKSPACE, DELETE and CTRL Z (requires -input control)")
	enter := flag.Bool("enter-key", false, "allow ENTER, which can submit commands (requires -input control)")
	ide := flag.Bool("ide-keys", false, "allow CTRL B and CTRL ALT B (requires -input control)")
	flag.StringVar(&cfg.Area, "active", "", "active capture x,y,width,height")
	flag.Parse()
	if flag.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}
	if *desktop && *input != "control" {
		return fmt.Errorf("-desktop-keys requires -input control")
	}
	if *ide && *input != "control" {
		return fmt.Errorf("-ide-keys requires -input control")
	}
	if (*edit || *enter) && *input != "control" {
		return fmt.Errorf("-edit-keys and -enter-key require -input control")
	}
	if *relay {
		if flag.NFlag() != 1 {
			return fmt.Errorf("-connect uses the permissions and settings of the GUI; do not supply other flags")
		}
		return mcp.Relay(ctx, mcp.SocketPath())
	}
	if e := cfg.Validate(); e != nil {
		return e
	}
	driver := local.Provider{}
	if *offline == "" && (cfg.Video.Device == "auto" || *input != "off" && cfg.Port == "auto") {
		defaults := settings.Defaults(driver.Devices(), driver.DefaultPort())
		if cfg.Video.Device == "auto" {
			cfg.Video.Device = defaults.Video.Device
		}
		if cfg.Port == "auto" {
			cfg.Port = defaults.Port
		}
	}
	if *input != "off" && (*input != "move" && *input != "control" || *offline != "" || cfg.Port == "" || cfg.Port == "off") {
		return fmt.Errorf("input requires move or control, live capture and a serial or BLE bridge")
	}
	ocrProvider, closeProvider := provider.Open()
	defer closeProvider()
	layoutProvider, closeLayout := layoutCfg.Open()
	defer closeLayout()
	var feed backend.Video
	var v *vision.Engine
	if *offline != "" {
		if cfg.Area != "" {
			return fmt.Errorf("offline mode uses the full image; use roi for a subregion")
		}
		var e error
		v, e = vision.OpenImageWithLayout(*offline, ocrProvider, layoutProvider)
		if e != nil {
			return e
		}
	} else {
		feed = driver.NewVideo()
		active, _ := cfg.Active()
		v = vision.NewWithLayout(feed, active, ocrProvider, layoutProvider)
		stream, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		defer func() { cancel(); <-done }()
		go func() { defer close(done); feed.Run(stream, cfg.Video, true, func() {}) }()
		until := time.Now().Add(2 * time.Second)
		for time.Now().Before(until) && ctx.Err() == nil {
			st, err := feed.Status()
			if err != nil || st.Frames > 0 {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
	}
	opts := mcp.Options{Images: *images, DesktopKeys: *desktop, IDEKeys: *ide, EditKeys: *edit, EnterKey: *enter}
	if *input != "off" {
		if !v.Status().Online {
			return fmt.Errorf("input needs a live video stream; check device ownership or use -connect with an active GUI service")
		}
		control, e := driver.OpenControl(feed, cfg.Port, true)
		if e != nil {
			return e
		}
		defer control.Close()
		opts.Input = control
		opts.MoveOnly = *input == "move"
		deadline := time.Now().Add(time.Second)
		for !opts.Input.State().Ready && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond * 10)
		}
		if !opts.Input.State().Ready {
			return fmt.Errorf("HID session unavailable")
		}
	}
	g := mcp.New(v, opts)
	return g.Run(ctx, &sdk.StdioTransport{MaxLineLength: 64 << 10})
}
