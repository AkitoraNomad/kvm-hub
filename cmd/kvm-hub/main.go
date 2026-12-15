package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"kvm-hub/internal/backend/local"
	"kvm-hub/internal/gui"
	"kvm-hub/internal/layout"
	"kvm-hub/internal/ocr"
	"kvm-hub/internal/settings"
)

func main() {
	driver := local.Provider{}
	defaults := settings.Defaults(driver.Devices(), driver.DefaultPort())
	cfg, err := settings.Load(defaults)
	if err != nil {
		log.Printf("ignored settings: %v", err)
		cfg = defaults
	}
	cfg.Flags(flag.CommandLine)
	flag.IntVar(&cfg.WindowWidth, "window-width", cfg.WindowWidth, "initial width in DIPs")
	flag.IntVar(&cfg.WindowHeight, "window-height", cfg.WindowHeight, "initial height in DIPs")
	flag.BoolVar(&cfg.MyGoOnly, "mygo-only", cfg.MyGoOnly, "disable Wayland video layer (keep shortcut inhibition)")
	flag.StringVar(&cfg.Render, "render", cfg.Render, "packed, nv12 or rgba")
	flag.StringVar(&cfg.Fit, "fit", cfg.Fit, "fit, fill or 1:1")
	flag.StringVar(&cfg.Area, "active", cfg.Area, "active x,y,width,height")
	flag.IntVar(&cfg.PreviewFPS, "preview-fps", cfg.PreviewFPS, "limit texture updates per second (0 follows source)")
	flag.BoolVar(&cfg.Continuous, "continuous", cfg.Continuous, "also redraw identical frames")
	launch := gui.Launch{Backend: driver}
	flag.BoolVar(&launch.Desktop, "desktop", false, "open local desktop directly")
	flag.BoolVar(&launch.MCP, "mcp", false, "start the local read-only MCP service")
	flag.BoolVar(&launch.Images, "allow-images", false, "allow explicit MCP screenshots")
	provider := ocr.Flags(flag.CommandLine)
	layoutCfg := layout.Flags(flag.CommandLine)
	bench := flag.Duration("bench", 0, "measure preview after 3s warmup and quit, e.g. 30s")
	flag.Parse()
	if err := cfg.Validate(); err != nil {
		log.Fatal(err)
	}
	if *bench < 0 {
		log.Fatal("invalid benchmark duration")
	}
	if *bench > 0 {
		cfg.Port = "off"
	} else {
		backend, closeProvider := provider.Open()
		defer closeProvider()
		interactive, closeInteractive := provider.OpenGUI(backend)
		defer closeInteractive()
		launch.Provider = interactive
		layoutProvider, closeLayout := layoutCfg.OpenWithFallback(layout.Windows{})
		defer closeLayout()
		launch.Layout = layoutProvider
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := gui.Run(ctx, cfg, *bench, launch); err != nil {
		log.Fatal(err)
	}
}
