package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"kvm-hub/internal/capture"
	"kvm-hub/internal/hid"
	"kvm-hub/internal/kvm"
	"kvm-hub/internal/settings"
)

const usage = "kvmctl devices | status | probe [-duration 30s] | snapshot [-o file.png] | pair-ble -port /dev/ttyUSB0 | hid [-port path|ble://address] CMD ... | type-us TEXT | test-corners [-port path]"

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if e := run(ctx, os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	if args[0] == "devices" {
		for _, v := range capture.Devices() {
			fmt.Println(v.Path, v.Name, v.Formats)
			if v.ByID != "" {
				fmt.Println("  by-id:", v.ByID)
			}
			for _, f := range v.Formats {
				if f != "YUYV" && f != "MJPG" {
					continue
				}
				for _, m := range capture.Modes(v.Path, f) {
					fmt.Printf("  %s %s  %s fps\n", f, m.Size, strings.Join(m.Rates, "/"))
				}
			}
		}
		for _, v := range hid.GadgetPorts() {
			fmt.Println(v, "USB HID Gadget")
		}
		for _, v := range hid.Ports() {
			fmt.Println(v, "CH340")
		}
		for _, v := range hid.BLEPorts() {
			fmt.Println(v, "KVM BLE")
		}
		return nil
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Println(usage)
		return nil
	}
	if !slices.Contains([]string{"status", "probe", "snapshot", "pair-ble", "hid", "type-us", "test-corners"}, args[0]) {
		return errors.New(usage)
	}
	cfg := settings.Defaults(capture.Devices(), hid.DefaultPort())
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	cfg.Flags(fs)
	path := fs.String("o", "snapshot.png", "new PNG or JPEG file")
	detail := fs.Bool("detail", false, "probe horizontal luma detail on one YUYV frame")
	duration := fs.Duration("duration", 10*time.Second, "probe duration")
	count := fs.Int("count", 1, "number of PING samples")
	if e := fs.Parse(args[1:]); e != nil {
		return e
	}
	if e := cfg.Validate(); e != nil {
		return e
	}
	if args[0] != "type-us" && args[0] != "hid" && fs.NArg() != 0 {
		return errors.New(usage)
	}
	if *duration <= 0 {
		return errors.New("duration must be positive")
	}
	if *detail && (args[0] != "probe" || cfg.Video.Format != "YUYV") {
		return errors.New("-detail requires probe with YUYV")
	}
	var videoErr error
	switch args[0] {
	case "snapshot", "probe":
		c, e := capture.Open(cfg.Video)
		if e != nil {
			return e
		}
		defer c.Close()
		fmt.Println(c.Format)
		if args[0] == "snapshot" {
			for i := 0; i < 8; i++ {
				f, e := c.Next(ctx)
				if e != nil {
					return e
				}
				if i == 7 {
					shot := f.Clone()
					f.Release()
					defer shot.Release()
					return shot.Save(*path)
				}
				f.Release()
			}
		}
		start := time.Now()
		cpu := cpuTime()
		var stats capture.Stats
		for time.Since(start) < *duration {
			f, e := c.Next(ctx)
			if e != nil {
				if ctx.Err() != nil {
					break
				}
				return e
			}
			stats.Observe(f)
			if *detail && stats.Frames == 8 {
				even, odd := horizontalDetail(f)
				fmt.Printf("luma_neighbor_mae_even=%.3f luma_neighbor_mae_odd=%.3f\n", even, odd)
			}
			f.Release()
		}
		if *detail && stats.Frames < 8 {
			return errors.New("need at least 8 frames for -detail, increase -duration")
		}
		fps, driver := stats.Rates()
		fmt.Printf("frames=%d invalid=%d gaps=%d repeated=%d backwards=%d fps=%.3f driver_fps=%.3f cpu=%.2f%%\n", stats.Frames, c.Invalid, stats.Gaps, stats.Repeated, stats.Backwards, fps, driver, (cpuTime()-cpu)*100/time.Since(start).Seconds())
		return nil
	case "status":
		c, e := capture.Open(cfg.Video)
		if e == nil {
			fmt.Println(c.Format)
			c.Close()
		} else {
			videoErr = e
		}
		if cfg.Port == "off" {
			return e
		}
	}
	if args[0] == "pair-ble" {
		uart, err := hid.Open(cfg.Port)
		if err != nil {
			return err
		}
		defer uart.Close()
		port, existing, err := hid.PairBLE(ctx, uart)
		if err == nil {
			if existing {
				fmt.Fprintln(os.Stderr, "此设备已配对，无需重复配对")
			}
			fmt.Println(port)
		}
		return err
	}
	b, e := hid.OpenDevice(cfg.Port)
	if e != nil {
		return e
	}
	defer b.Close()
	var st hid.Status
	// UART management must remain available while BLE owns the HID channel.
	if args[0] != "hid" || fs.Arg(0) != "BT" {
		st, e = hid.ReadStatus(b)
		if e != nil {
			return e
		}
	}
	switch args[0] {
	case "status":
		fmt.Println(st)
		return videoErr
	case "type-us":
		if fs.NArg() != 1 || !st.Released() || st.USB != 1 {
			return errors.New("expected one string and an idle, ready keyboard")
		}
		taps, e := hid.ASCII(fs.Arg(0))
		if e != nil {
			return e
		}
		for _, cmd := range taps {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if _, e = b.Command(cmd); e != nil {
				return e
			}
		}
		return nil
	case "test-corners":
		if !st.Released() || st.USB != 1 {
			return errors.New("HID not ready")
		}
		for _, p := range [][2]int{{0, 0}, {32767, 0}, {32767, 32767}, {0, 32767}, {16384, 16384}} {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			cmd := kvm.Move(p[0], p[1])
			fmt.Println(cmd)
			if _, e = b.Command(cmd); e != nil {
				return e
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(700 * time.Millisecond):
			}
		}
		return nil
	}
	cmd := strings.Join(fs.Args(), " ")
	if *count < 1 || *count > 10000 || *count != 1 && cmd != "PING" {
		return errors.New("only PING can be repeated (1–10000)")
	}
	var times []time.Duration
	for i := 0; i < *count; i++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		t := time.Now()
		line, e := b.Command(cmd)
		if e != nil {
			return e
		}
		times = append(times, time.Since(t))
		if *count == 1 {
			fmt.Println(line)
		}
	}
	if *count > 1 {
		slices.Sort(times)
		fmt.Printf("PING n=%d p50=%v p95=%v\n", *count, times[(*count-1)/2], times[(*count*95-1)/100])
	}
	return nil
}

// horizontalDetail measures the mean absolute difference between each
// interior Y sample and its two horizontal neighbors' average. A large
// parity imbalance can indicate resampling. Content also affects the result.
func horizontalDetail(f *capture.Frame) (even, odd float64) {
	if f.Width < 4 || f.Height == 0 {
		return 0, 0
	}
	var sum [2]int64
	for y := 0; y < f.Height; y++ {
		row := f.Data[y*f.Stride:][:2*f.Width]
		for x := 1; x < f.Width-1; x++ {
			i := 2 * x
			d := 2*int(row[i]) - int(row[i-2]) - int(row[i+2])
			sum[x%2] += int64(max(d, -d))
		}
	}
	// YUYV has an even width, so both parities have equal sample counts.
	n := float64((f.Width - 2) * f.Height)
	return float64(sum[0]) / n, float64(sum[1]) / n
}

func cpuTime() float64 {
	var u unix.Rusage
	unix.Getrusage(unix.RUSAGE_SELF, &u)
	return float64(u.Utime.Nano()+u.Stime.Nano()) / 1e9
}
