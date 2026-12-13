# KVM-Hub

KVM-Hub 通过 USB 采集卡查看目标机的 HDMI 画面，通过 ESP32-S3 模拟 USB 键盘和绝对坐标鼠标。目标机无需安装软件。项目先实现本地窗口控制，再将同一套设备和会话能力提供给局域网客户端与 AI Agent。

**当前可用的是 [ESP32-S3 键鼠桥](esp32-s3/README.md) 和 [MyGo 视频预览原型](poc/mygo-video/)。** 两者可独立运行。统一的 Go 会话、窗口内键鼠透传、网络服务和 MCP 仍在规划中。

[快速验证](#quickstart) · [视频性能报告](MYGO_VIDEO_POC.md) · [开发路线图](ROADMAP.md) · [串口协议](esp32-s3/PROTOCOL.md)

## 硬件连接

```text
目标机 HDMI 输出 ──→ USB 视频采集卡 ──→ 控制机 USB 3.x
目标机 USB 接口  ←── ESP32-S3 原生 USB HID ←── CH340 串口 ←── 控制机 USB
```

| 所在端 | 本机验证配置 | 用途 |
| --- | --- | --- |
| 控制机 | MS2131 USB3.0 UHD，`345f:2131` | `/dev/video4` 输出 YUYV 4:2:2，`/dev/video5` 仅提供元数据 |
| 控制机 | CH340，`1a86:7523` | `/dev/ttyUSB0`，115200 8N1，收发 ASCII 命令 |
| 目标机 | ESP32-S3 原生 USB，`303a:4004` | 接收键盘与绝对鼠标报告 |

设备编号可能随插拔变化。分接两台电脑前，按开发板的[接线说明](esp32-s3/PROTOCOL.md#connect)确认双 USB 供电方式。固件构建和刷写见[操作指南](esp32-s3/BUILD_FLASH.md)。

本次目标桌面为 4K，采集画面为 1920×1080。单屏完整画面可按有效区域的相对位置映射到 HID 的 0–32767 范围。`SIZE` 只定义 `MOVE` 使用的坐标范围。黑边、裁剪、旋转和多屏布局需要单独标定。

<a id="quickstart"></a>

## 快速验证

以下命令均从仓库根目录执行。视频和串口可分别测试，默认命令不会向目标机发送键鼠动作。

### 查看已有结果

只需 Python 3，无需硬件或图形桌面。

```bash
python3 poc/mygo-video/summary.py poc/mygo-video/results/live/metrics.jsonl
```

### 运行 MyGo 视频预览

需要 Linux amd64 图形桌面、Go 1.27.3 或更新版本、Bash、Python 3，以及可读写的 V4L2 视频节点。首次构建需要能下载 Go 模块或已有依赖缓存。用 `v4l2-ctl` 确认节点支持逐行扫描的 1920×1080 YUYV，按实际编号调整命令。

```bash
v4l2-ctl --list-devices
v4l2-ctl -d /dev/video4 --list-formats-ext
DEVICE=/dev/video4 ./poc/mygo-video/run.sh
```

脚本依次打开 RGBA、NV12、Packed 三个预览窗口。每组默认预热 3 秒、计时 30 秒，请保持窗口可见。报告、JSON 和渲染日志写入 `poc/mygo-video/results-*/`，脚本不保存桌面图像。设置 `HEADLESS=1` 可只测采集和预处理。离线回放及测试命令见[性能报告](MYGO_VIDEO_POC.md)。

### 检查 ESP32-S3

需要有串口读写权限，以及装有 pyserial 的 Python 3 环境。安装方法见[串口使用指南](esp32-s3/PROTOCOL.md#connect)。

```bash
./esp32-s3/hidctl -p /dev/ttyUSB0 PING
./esp32-s3/hidctl -p /dev/ttyUSB0 STATUS
```

`OK PONG` 表示串口握手成功。`USB=1` 表示目标侧 USB 已就绪。开始控制前应确认 `BUTTONS=0 MODS=0 KEYS=0 PENDING=0`。固件记录的 `POS` 无法反映其他鼠标移动后的真实光标位置。

## 视频选型

在 Intel Core Ultra X7 358H、Arc B390、Wayland、MyGo v0.11.1 上，三条路径都使用了 GPU 渲染器。采集卡协商为 1080p60 YUYV，每条路径实测一次，每次计时 30 秒。

| 路径 | 出队到位图更新 P95 | 进程 CPU | 峰值 RSS | 计划用途 |
| --- | ---: | ---: | ---: | --- |
| Packed YUYV + Shader | **4.89 ms** | **26.2%** | 226.4 MiB | 本地 YUYV 预览首选，保留 4:2:2 |
| NV12 + `UpdateYUV` | 6.32 ms | 33.1% | **203.5 MiB** | 兼容路径，便于复用 4:2:0 视频帧 |
| CPU 转 RGBA | 9.97 ms | 54.5% | 253.4 MiB | 颜色对照与回退 |

CPU 100% 对应一个逻辑核。取帧计时截止到 MyGo 更新位图，未覆盖显示器出光和键鼠反馈。Packed 仍需一次 CPU 复制。部分窗口更新计数略超 60 次/秒，驱动声明的 BT.601 与原型固定使用的 BT.709 也有差异。下一步将复核时钟、色彩和长时间稳定性。详见[实机数据与限制](MYGO_VIDEO_POC.md)。

## 目标架构

| 组件 | 职责 | 部署方式 |
| --- | --- | --- |
| **KVM Node** | 独占采集卡与串口，分发原始帧，管理控制权、输入释放及可选硬件编码 | 控制机内嵌或独立无头 Linux 节点 |
| **KVM Client** | MyGo 预览、键鼠透传、设备管理、人工接管 | 本地直接读取原始帧，远程通过 WebRTC 接收视频 |
| **AI Gateway** | 本地 OCR、轻量视觉模型、动作验证和 MCP Server | 可与桌面端同机，嵌入式部署时优先放在工作站 |

本地模式下，三个组件可以共享进程内会话，预览无需编解码。远程模式下，节点负责采集、硬件编码和 HID 仲裁，计划用 Pion WebRTC 传输视频与输入。嵌入式选型先核实 USB 带宽和编码器输入格式。当前 1080p60 YUYV 的有效数据约为 **248.8 MB/s**，USB 2.0 无法承载这一模式。

同一时刻只有一个控制者能发送输入。节点只为有效控制者续期，失焦、断线或接管时停止续期并释放按键。AI 默认接收带帧编号的窗口、文字和控件坐标摘要，必要时再取局部图或全图。执行点击前要复核目标区域。

Go 核心与桌面端优先保持 `CGO_ENABLED=0` 构建。图形驱动、厂商编码库及推理服务的运行时依赖分别管理。当前 Go 模块位于 [poc/mygo-video/](poc/mygo-video/go.mod)，正式应用目录将在 Phase 1 建立。

## 开发进度

| 阶段 | 交付内容 | 状态 |
| --- | --- | --- |
| 0 | ESP32-S3 固件、串口协议和参考客户端 | 已完成 |
| 0.5 | MyGo 三种预览路径对比 | 已完成短时验证 |
| 1 | Go 采集、HID、会话与 `kvmctl` | 下一步 |
| 2 | MyGo 窗口内近程控制 | 计划中 |
| 2.5 | 局域网 WebRTC 和硬件编码原型 | 计划中 |
| 3 | MCP、视觉感知与人工接管 | 计划中 |
| 4+ | 嵌入式适配、多节点和跨平台扩展 | 计划中 |

各阶段的交付物、依赖关系和验收方法见 [ROADMAP.md](ROADMAP.md)。
