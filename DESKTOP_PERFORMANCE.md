# Linux 桌面端性能记录

## 2026-12-14 · Wayland EGL 与 MyGo 全速预览对照

**保持 59.97 次更新/秒，应用进程 CPU 下降 69.5%。** 本轮用同一份开启 cgo 的程序切换渲染路径。Intel Core Ultra X7 358H、Arc B390、KDE Wayland、2 倍缩放、MyGo v0.11.1。MS2131 输出 1920×1080 YUYV，协商 60 fps。请求窗口 1920×1080，实际视口 1920×986 逻辑像素。每组预热 3 秒，连续更新，不去重、不限帧，不连接串口。

| 本轮实测 | 秒 | 采集帧/s | 更新/s | 进程 CPU | 更新 P95 | 更新 P99 | 峰值 RSS |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| MyGo Packed | 30.25 | 59.97 | 59.97 | 23.04% | 4.641 ms | 6.897 ms | 167.8 MiB |
| Wayland EGL | 30.25 | 59.97 | 59.97 | 7.02% | 0.996 ms | 1.160 ms | 167.9 MiB |

两组均无采集序号缺口。100% CPU 对应一个逻辑核。只统计本应用的 CPU 时间，未统计 KWin、GPU 和整机功耗。每组各一轮，实时输入内容和后台负载可能变化。另测默认去重模式 20.25 秒，采集 59.80 fps、更新 52.99 次/秒、CPU 7.13%、峰值 RSS 284.0 MiB。该组结果与画面变化程度相关，峰值内存波动仍需长测。

**计时边界**　两条路径都从采集帧出队后开始计时。MyGo 计到位图更新，独立视频层稳定运行时计到 EGL 交换缓冲调用返回。后者包含纹理上传与绘制提交。两种截止点不同，都不能代表显示器出光时间、不同画面数量或键鼠闭环延迟。

### 优化原理与回退

- 视频层使用与 GTK 窗口关联的 [Wayland 子表面](https://wayland.app/protocols/wayland#wl_subsurface)，按采集分辨率上传半宽 YUYV 纹理，经 GLES 解包为 RGB 后交给 [viewporter](https://wayland.app/protocols/viewporter) 缩放。视频帧可以独立更新，避免高分屏下每帧重建整个窗口。仍需从 CPU 内存上传纹理。
- 子表面的输入区域为空，鼠标事件由下方 MyGo 视口处理。校准、打开设置或需要其他缩放时切回 MyGo。设备切换与关闭时销毁视频层。合成窗口已实测缩放、释放与重建。
- 本机 GPU 与 Mesa 软件离屏测试均通过。用 256×16 合成数据检查 BT.601、BT.709 的全范围和有限范围，覆盖行方向及同一像素对中的两个亮度值，最大通道误差为 1。采集卡色彩声明与显示器最终色彩尚需实物色条验证。

### 复现本轮测试

```bash
CGO_ENABLED=1 go build -o bin/ ./cmd/kvm-hub
for mygo_only in true false; do
  ./bin/kvm-hub -device /dev/video4 -width 1920 -height 1080 -fps 60 -format YUYV \
    -window-width 1920 -window-height 1080 -render packed -fit fit \
    -continuous -preview-fps 0 -mygo-only="$mygo_only" -bench 30s
done
```

确认首组为 `mode=packed`，第二组为 `mode=wayland-egl`。如果两组均为 `packed`，检查原生 Wayland 会话、编译选项和显示设置。以下为前一轮兼容版记录，复现实验时请区分构建方式。

## 2026-12-13 · 无 cgo 桌面端基线

2026-12-13 在 Intel Core Ultra X7 358H、Arc B390、Wayland 2 倍缩放环境实测。Go 1.27.5，MyGo v0.11.1，关闭 cgo。MS2131 在 /dev/video4 协商为 1920×1080、60 fps、YUYV 4:2:2，每行 3840 字节，驱动报告 BT.601 有限范围。

### 结果与取舍

**采集本身只占约 0.9% 的单核。后续优化应优先分析预览更新、纹理上传和窗口合成。** 保持连续预览时，无 cgo 版本占约四分之一个逻辑核。桌面变化少时建议保留默认去重。监看场景可加 `-preview-fps 30` 降低更新频率，交互时保留不限帧。

请求窗口 1920×1080，应用内视频视口 1920×986 逻辑像素。各组预热 3 秒，计时约 30 秒，使用 Packed 路径。

| 程序与策略 | 采集帧/s | 位图更新/s | 进程 CPU | P95 | P99 | 峰值 RSS |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 原型复测，连续 | 61.23 | 61.23 | 25.16% | 4.77 ms | 5.45 ms | 209.8 MiB |
| 桌面端，连续 | 61.27 | 61.27 | 23.74% | 4.19 ms | 6.11 ms | 198.9 MiB |
| 桌面端，默认去重 | 61.26 | 43.73 | 18.95% | 4.63 ms | 7.67 ms | 280.7 MiB |
| 桌面端，连续且预览限 30 | 61.29 | 30.02 | 12.48% | 15.54 ms | 16.12 ms | 230.9 MiB |

- 100% CPU 对应一个逻辑核，按进程用户态和内核态 CPU 时间之和除以墙钟时间。峰值 RSS 为进程启动后的高水位。去重组 RSS 较高，单次观察无法判断原因。
- P95、P99 从有效帧出队后创建帧对象计到更新 MyGo 位图。未计入后续 GPU 绘制、合成、显示扫描或键鼠输入反馈。限帧会增加等待下一次取帧的时间。
- 四组均未出现序号缺口。默认组累计跳过 559 张相同帧。跳过数和缺口数包含预热期，更新率和分位数只取计时段。去重逐字节比较，保留细小的指针变化。持续运动时可能几乎没有收益。
- 默认窗口 1280×824 另做两组 20 秒短测。连续模式每秒更新 61.28 次，CPU 17.88%，P95 3.18 ms。默认去重每秒更新 24.30 次，CPU 10.63%，P95 3.29 ms。
- [原型历史记录](MYGO_VIDEO_POC.md)的 26.2% 与本次复测分开记录。各策略只跑一轮，窗口装饰、有效视口、后台负载和源画面存在差异。不能把小幅差值全部归因于减少复制，也不能据此推算嵌入式平台的占用。

### 核心与输入

无窗口连续取流 30 秒得到 1838 张有效帧，过滤 1 张无效帧，序号缺口、重复和倒退均为 0。按本机出队时间和驱动时间戳分别计算，均为 61.290 fps，CPU 0.89%。超过协商值的计数在进入 GUI 前就已出现。独立画面数量和显示刷新率仍需用带帧编号的信号源测量。

CH340 在 /dev/ttyUSB0 上重复打开并读取状态，USB 就绪且没有残留输入。50 次 PING 的 RTT 中位数为 3.50 ms，P95 为 3.58 ms。没有向真实桌面发送键鼠操作。模拟窗口覆盖启用控制、拖动、松开和 F10 释放。Mesa 软件离屏测试覆盖 Packed 的 BT.601、BT.709 及两种量化范围。真实 GPU 的最终画面、真机失焦释放和长时间运行待验收。

### 复现

从仓库根目录构建。确保窗口始终可见，依次运行各组。`-bench` 自动禁用串口，不写入桌面图像。若有已保存的配置，请先核对视频格式和分辨率。

```bash
CGO_ENABLED=0 go build -o bin/ ./cmd/...
./bin/kvmctl probe -device /dev/video4 -duration 30s
./bin/kvmctl hid -port /dev/ttyUSB0 -count 50 PING
(cd poc/mygo-video && CGO_ENABLED=0 go build -tags mygo -o ../../bin/preview .)
./bin/preview -device /dev/video4 -mode packed -duration 30s

run_preview() {
  ./bin/kvm-hub -device /dev/video4 -window-width 1920 -window-height 1080 \
    -format YUYV -width 1920 -height 1080 -fps 60 -render packed -bench 30s "$@"
}
run_preview -continuous -preview-fps 0
run_preview -continuous=false -preview-fps 0
run_preview -continuous -preview-fps 30
```

### 原定优化顺序

1. 固定输入内容，分别用静态桌面、移动指针和持续滚屏复测，记录相同视口下的帧龄、CPU、RSS 和 GPU 时间，优先看连续 60 fps 的成本。
2. 分开测量 MyGo 布局重建、纹理上传、着色及高分屏合成。当前紧密排列 YUYV 通过持有驱动缓冲区省去应用层整帧复制，仍需上传纹理。再根据热点判断是否需要局部更新或平台专用的缓冲区共享。
3. 长测检查 V4L2 缓冲区归还、窗口反复缩放时的显存与 RSS，实测输入到可见反馈的延迟。优先在不降低交互帧率的条件下减少 CPU。
