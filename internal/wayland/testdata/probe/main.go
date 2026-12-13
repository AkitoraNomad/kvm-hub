// Run as a separate program in a focused Wayland window. No device is opened.
// The check only requests compositor inhibition and observes its response.
package main

import (
	"fmt"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"kvm-hub/internal/wayland"
	"os"
	"time"
)

func main() {
	var backend *wayland.Window
	var ok bool
	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{Title: "KVM Hub · Wayland", Width: 480, Height: 160, Content: ui.View(func(c *ui.Context) {
			ui.Text(c, "正在测试快捷键锁定，窗口会自动关闭。")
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
					if backend.State() == wayland.Unavailable {
						fmt.Println("request", backend.Inhibit())
					}
					if backend.State() == wayland.Active {
						backend.Restore()
						ok = backend.State() == wayland.Unavailable
						fmt.Println("active, restored", ok)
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
	if backend != nil {
		backend.Close()
	}
	if !ok {
		fmt.Println("no active notification")
		os.Exit(1)
	}
}
