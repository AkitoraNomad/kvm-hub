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
	"kvm-hub/internal/capture"
	"kvm-hub/internal/mcp"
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
	cfg := settings.Defaults()
	cfg.Flags(flag.CommandLine)
	relay := flag.Bool("connect", false, "use the running local KVM Hub service; no direct hardware access")
	offline := flag.String("image", "", "offline PNG or JPEG fixture")
	language := flag.String("ocr", "auto", "Tesseract language, e.g. chi_sim+eng")
	images := flag.Bool("allow-images", false, "enable explicit screenshot requests")
	flag.StringVar(&cfg.Area, "active", "", "active capture x,y,width,height")
	flag.Parse()
	if flag.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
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
	ocr := vision.Detect(*language)
	var v *vision.Engine
	if *offline != "" {
		var e error
		v, e = vision.OpenImage(*offline, ocr)
		if e != nil {
			return e
		}
	} else {
		feed := &capture.Feed{}
		active, _ := cfg.Active()
		v = vision.New(feed, active, ocr)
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
	g := mcp.New(v, mcp.Options{Images: *images})
	return g.Run(ctx, &sdk.StdioTransport{MaxLineLength: 64 << 10})
}
