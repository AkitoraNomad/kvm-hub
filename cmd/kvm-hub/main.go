package main

import (
	"context"
	"flag"
	"kvm-hub/internal/gui"
	"kvm-hub/internal/settings"
	"log"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	cfg, err := settings.Load()
	if err != nil {
		log.Printf("ignored settings: %v", err)
		cfg = settings.Defaults()
	}
	cfg.Flags(flag.CommandLine)
	flag.StringVar(&cfg.Render, "render", cfg.Render, "packed, nv12 or rgba")
	flag.StringVar(&cfg.Fit, "fit", cfg.Fit, "fit, fill or 1:1")
	flag.StringVar(&cfg.Area, "active", cfg.Area, "active x,y,width,height")
	flag.BoolVar(&cfg.Continuous, "continuous", cfg.Continuous, "also redraw identical frames")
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
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := gui.Run(ctx, cfg, *bench); err != nil {
		log.Fatal(err)
	}
}
