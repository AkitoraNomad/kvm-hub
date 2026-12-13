# KVM-Hub · MyGo 视频采集与渲染性能评估

2026-12-13 · Linux amd64 · MyGo v0.11.1 · MS2131 · 1920×1080 YUYV

**建议继续使用 Go + MyGo，把 Packed YUYV + Shader 作为本地预览的首选候选，保留 NV12 作为兼容路径。** 三条路径在本机都接近 60 帧/秒。Packed 的窗口取帧延迟 P95 为 4.89 ms，较 RGBA 低 51%，进程 CPU 消耗低 52%。NV12 的峰值常驻内存最低，比 Packed 少约 23 MiB。

本次验证了单路采集和 GPU 窗口预览的短时可行性。每条路径实机运行一次，计时 30 秒。尚未测量显示器实际出光、键鼠闭环延迟、GPU 利用率或嵌入式平台表现。

## 1. 实机对比

设备为 Intel Core Ultra X7 358H、Arc B390（xe 驱动），Arch Linux 7.3.8、Wayland、Go 1.27.5，构建设置为 `CGO_ENABLED=0`。采集卡 USB ID 为 `345f:2131`，sysfs 报告链路速率为 5000 Mb/s。目标桌面按项目背景为 4K，实际测试输入为采集卡输出的 1080p 帧。

宿主机终端运行 [run.sh](poc/mygo-video/run.sh)，按 RGBA → NV12 → Packed 顺序分别启动独立进程。每次预热 3 秒，采集节点为 `/dev/video4`，三次协商均返回 YUYV、1920×1080、60/1 fps、每行 3840 字节。请求窗口为 1920×1080 逻辑单位，实际窗口物理尺寸和桌面缩放未记录。

| 路径 | 有效采集帧 | 窗口取帧数 | 窗口取帧/s | 进程 CPU | 峰值 RSS | 30 秒 Go 累计分配 |
|---|---:|---:|---:|---:|---:|---:|
| Go 转 RGBA | 1,776 | 1,774 | 59.13 | 54.5% | 253.4 MiB | 11.27 MiB |
| Go 转 NV12 + UpdateYUV | 1,838 | 1,838 | 61.27 | 33.1% | **203.5 MiB** | 12.19 MiB |
| Packed YUYV + Shader | 1,826 | 1,826 | 60.87 | **26.2%** | 226.4 MiB | 13.35 MiB |

CPU 100% 对应一个逻辑核，使用进程用户态与内核态 CPU 时间之和除以经过时间。RSS 为进程启动以来的峰值，包含窗口系统、驱动映射等开销。Go 累计分配量与常驻内存含义不同。

| 路径 | 预处理 P50 / P95 | 窗口取帧 P50 / P95 / P99 | 取帧间隔 P95 / 最大 | MyGo present P95 |
|---|---:|---:|---:|---:|
| RGBA | 5.43 / 5.96 | 7.96 / 9.97 / 16.01 | 18.54 / 40.29 | 1.1 |
| NV12 | 1.38 / 2.73 | 4.11 / 6.32 / 7.90 | **17.82** / 26.91 | 0.9 |
| Packed | **0.58 / 1.04** | **3.29 / 4.89 / 5.89** | 18.00 / **26.61** | **0.7** |

所有时间单位为 ms。预处理只计帧复制或格式转换。窗口取帧从 V4L2 的 `DQBUF` 返回开始，经过预处理、等待 UI 调度，到主线程完成 `Bitmap.Update` 或 `UpdateYUV` 为止。取帧间隔衡量相邻两次更新的时间差。

**对结果的解读**

- Packed 消耗最少的 CPU，取帧延迟最低。NV12 的取帧间隔 P95 低 0.18 ms，单次测量不足以判定两者在流畅度上有显著差异。三种路径的取帧间隔 P95 都超过 60 Hz 的 16.67 ms 周期。
- 三组计时区间内无效帧和 V4L2 序号缺口均为 0。RGBA 记录到 1 帧被新帧替换，另有 1 帧的计数差额。采集和窗口在不同时间点计数，区间边界可能造成差额。其余两组均未记录替换。
- NV12、Packed 分别计到 61.27 和 60.87 次窗口更新/秒。该值为计数除以 30 秒，超过 60 的原因目前未确定。首轮未记录驱动时间戳、重复序号或内容去重信息，不能据此断言输入源超过 60 Hz，也不能承诺每秒呈现 60 张不同画面。已在 [timing.go](poc/mygo-video/timing.go) 增加驱动时钟与出队时钟对照、重复及回退序号统计，供复测使用。
- 逐帧日志确认三组都使用了 MyGo GPU 渲染器。表中 `present` 来自 `MYGO_FRAME_STATS=all`，包含预热和同步等待。启动前几帧的最大值分别达 250.4、42.8、93.0 ms。持续采样和写日志也有开销。各段分位数无法直接相加得到端到端延迟。
- 首次实机测试与部分离线回放、编译和测试任务有时间重叠，各组负载可能不同。结果适合筛选路线。正式验收应在相同电源和桌面设置下，空闲环境轮换顺序重复多轮，并对首选路径连续运行 30 分钟。

## 2. 三条路径的实现及取舍

[采集端](poc/mygo-video/capture_linux_amd64.go) 使用 Linux 单平面 V4L2，申请 4 个 MMAP 缓冲区，检查错误标志和最后一行有效数据的边界。处理完立即归还采集缓冲区。[分发逻辑](poc/mygo-video/main.go) 使用 3 个独立的输出缓冲区，分别供准备、待显示和当前显示使用。窗口只保留最新的待显示帧，旧位图在下次更新后才能复用。

| 路径 | 每帧纹理数据 | 60 fps 理论上传量 | 关键取舍 |
|---|---:|---:|---|
| RGBA | 8,294,400 B | 497.7 MB/s | 单线程定点转换，便于做参考和回退 |
| NV12 | 3,110,400 B | 186.6 MB/s | 保留亮度，色度按相邻两行平均，4:2:2 变为 4:2:0 |
| Packed | 4,147,200 B | 248.8 MB/s | 保留 4:2:2，逐行复制到可复用缓冲区，由 Shader 选取奇偶亮度 |

理论上传量按有效像素计算，未测物理总线流量。Packed 将每对像素的 `[Y0, Cb, Y1, Cr]` 装进 960×1080 的四通道纹理，使用 `image0At` 逐点读取。仍有一次 CPU 复制，避免驱动在 GPU 上传完成之前覆盖帧。该路径采用最近点取样，缩小窗口时需另验文字边缘和细线闪烁。NV12 更适合已有 4:2:0 输入的场景。

### 颜色精度和兼容性

三组为便于比较，统一采用 **BT.709 有限范围**。实机返回 `colorspace=8, ycbcr_enc=1, quantization=0`，按本机 Linux 头文件分别为 sRGB、BT.601 和默认量化。**当前色彩矩阵与驱动声明有差异。** 上线前应以标准色条确认实际色彩范围，并按协商结果选矩阵，允许设备覆盖。性能测试没有验证目标桌面的绝对色准。

Packed 复用了通常带 Alpha 语义的第四通道。为检查色度是否被改写，[离屏测试](poc/mygo-video/window_test.go) 用 MyGo 的 OpenGL 渲染器、Mesa llvmpipe 软件执行实际 Shader，在 1:1 下逐像素比对 Go 的 BT.709 转换。每张图比较 6,220,800 个 RGB 通道值，数值范围为 0–255。

| 输入 | 平均绝对误差 | 最大绝对误差 | 误差超过 2 的通道数 |
|---|---:|---:|---:|
| 合成亮度与色度变化图 | 0.05319 | 1 | 0 |
| 先前实拍桌面 PNG 转 YUYV | 0.03704 | 1 | 0 |

这项校验覆盖 MyGo 打包、取样与解包逻辑。实际 Arc B390 窗口未做像素回读，跨后端升级时应复跑。参考 [MyGo v0.11.1 位图接口](https://pkg.go.dev/github.com/egoist/mygo@v0.11.1/ui#Bitmap.UpdateYUV) 和 [Linux V4L2 行跨度说明](https://docs.kernel.org/userspace-api/media/v4l/pixfmt-v4l2.html)。

## 3. 离线预处理对照

将之前实拍的桌面 PNG 在项目外转为 YUYV，用同一张图以 60 Hz 回放。每种模式独立运行 3 轮，每轮预热 2 秒、计时 15 秒，共处理 8,100 帧。下表为各轮对应统计量的中位数。该实验不打开采集卡或窗口，重复读取同一张图可能受缓存影响。

| 路径 | P50 | P95 | P99 | 进程 CPU | 峰值 RSS |
|---|---:|---:|---:|---:|---:|
| RGBA | 5.304 ms | 5.894 ms | 6.025 ms | 29.47% | 34.58 MiB |
| NV12 | 1.549 ms | 3.316 ms | 3.491 ms | 12.41% | 18.65 MiB |
| Packed 复制 | 0.572 ms | 1.165 ms | 1.285 ms | 4.52% | 22.63 MiB |

三组预处理函数在预分配后的 Go 分配测试均为 0 次/帧。窗口和整个进程仍会分配内存。独立回放与实机数据中的预处理耗时排序一致。

## 4. 复现与原始记录

在 Linux amd64 桌面终端、项目根目录运行。需要 Go 1.27.3 或更高版本、Python 3、可访问的模块缓存或网络、可读写的采集节点。保持三个窗口可见。脚本不会打开 HID 串口或保存采集画面。

```bash
./poc/mygo-video/run.sh
# 设备编号变化时按实际视频节点指定
DEVICE=/dev/video4 WARMUP=5s DURATION=60s ./poc/mygo-video/run.sh
```

每次生成独立的 `poc/mygo-video/results-*/`，包含报告、每组 JSON、构建信息和逐帧日志。以下命令可在无显示器环境验证代码并重新汇总数据。

```bash
cd poc/mygo-video
CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 LIBGL_ALWAYS_SOFTWARE=true go test -tags mygo -v ./...
CGO_ENABLED=0 go vet -tags mygo ./...
python3 summary.py results/live/metrics.jsonl
python3 summary.py results/replay.jsonl
```

需要替换回放样本时，使用一张 1920×1080 的 PNG，在当前目录执行以下命令。离屏渲染测试需要 EGL 和 Mesa 软件渲染支持。

```bash
ffmpeg -i desktop.png -vf scale=out_color_matrix=bt709:out_range=tv \
  -pix_fmt yuyv422 -f rawvideo /tmp/desktop.yuyv
HEADLESS=1 REPLAY=/tmp/desktop.yuyv WARMUP=2s DURATION=15s ./run.sh
CGO_ENABLED=0 LIBGL_ALWAYS_SOFTWARE=true CHECK_YUYV=/tmp/desktop.yuyv \
  go test -tags mygo -count=1 -run TestPackedShader -v
```

- [实机原始数据](poc/mygo-video/results/live/metrics.jsonl) · [自动摘要](poc/mygo-video/results/live/report.md) · [构建信息](poc/mygo-video/results/live/build.txt)
- [RGBA 日志](poc/mygo-video/results/live/rgba.log.gz) · [NV12 日志](poc/mygo-video/results/live/nv12.log.gz) · [Packed 日志](poc/mygo-video/results/live/packed.log.gz)
- [离线回放原始数据](poc/mygo-video/results/replay.jsonl) · [窗口与 Shader](poc/mygo-video/window.go) · [格式转换](poc/mygo-video/pixels.go)
