// Run this probe as a separate program on a Wayland desktop. The focused
// test window briefly requests shortcut inhibition and displays only
// synthetic video. No capture device or serial port is opened.
package main

import (
	"fmt"
	"os"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"kvm-hub/internal/wayland"
)

func main() {
	var backend *wayland.Window
	var layer *wayland.Layer
	var locked, resized, reopened bool
	frame := make([]byte, 320*180*2)
	for x := 0; x < len(frame); x += 4 {
		frame[x], frame[x+1], frame[x+2], frame[x+3] = byte(x/16), 128, byte(x/16), 128
	}
	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{Title: "KVM Hub · Wayland", Width: 480, Height: 320, Content: ui.View(func(c *ui.Context) {
			ui.Text(c, "正在测试快捷键锁定与视频缩放，窗口会自动关闭。")
		})})
		backend = wayland.Open(win.NativeHandle())
		win.OnBlur(func() {
			if backend != nil {
				backend.Restore()
			}
		})
		win.OnClosed(func() { mygo.App.Quit() })
		go func() {
			for n := 0; n < 25; n++ {
				time.Sleep(100 * time.Millisecond)
				win.Update(func() {
					if backend == nil || !win.IsFocused() {
						return
					}
					if !locked {
						if backend.State() == wayland.Unavailable {
							backend.Inhibit()
						}
						if backend.State() == wayland.Active {
							backend.Restore()
							locked = backend.State() == wayland.Unavailable
						}
					}
					if layer == nil {
						layer = backend.NewLayer(320, 180)
					}
					w, h := win.Size()
					if layer == nil || !layer.Present(frame, [4]float32{1.402, -.344136, -.714136, 1.772}, false, n%2 == 0, 10, 40, w-20, h-50) {
						mygo.App.Quit()
						return
					}
					if n == 3 {
						win.SetSize(640, 400)
					}
					if n > 3 && w >= 630 {
						resized = true
					}
					if n == 6 {
						layer.Close()
						layer = nil
					}
					if n > 6 {
						reopened = true
					}
					if locked && resized && reopened {
						mygo.App.Quit()
					}
				})
			}
			mygo.App.Quit()
		}()
	})
	if err := mygo.App.Run(); err != nil {
		panic(err)
	}
	layer.Close()
	backend.Close()
	fmt.Printf("active and restored=%t resized=%t reopened=%t\n", locked, resized, reopened)
	if !locked || !resized || !reopened {
		os.Exit(1)
	}
}
