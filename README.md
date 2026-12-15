# KVM-Hub

KVM-Hub 通过 USB 采集卡查看目标机的 HDMI 画面，通过 ESP32-S3 模拟 USB 键盘和绝对坐标鼠标。目标机无需安装软件。本地窗口和 MCP 客户端可以共享同一台采集卡和键鼠桥。

**默认打开服务总览。** 在控制台启动或停止本地 MCP，查看客户端、工具调用、采集帧率、串口和远程 KVM 状态。「近程桌面」打开视频与键鼠控制页，调试时可用 `-desktop` 直达。网络 KVM 仍在规划中。

**[Phase 3 本地 MCP](MCP.md) 已有可运行版本。** 可先用 [`kvm_desktop`](MCP.md#desktop) 定位 Windows 可见窗口，再按窗口读取正文或 Java 摘要。支持结构化 OCR、文字查找与画面变化检测。用 [`kvm_read`](MCP.md#控制返回长度) 读取紧凑文字、局部坐标或纯差分，按需获取完整元素信息。截图和键鼠操作分别授权，服务仅通过本地 stdio 或 Unix 套接字接入。GUI 服务在本机已有模型时优先使用 [PP-OCRv5 和 OpenVINO](VISION.md)，独立 MCP 默认使用 Tesseract。后续继续验证视觉识别、人工接管与长时间稳定性。

[架构与部署边界](ARCHITECTURE.md) · [增量查询和条件等待](MCP.md#增量读取与等待) · [离线推理实测](VISION.md) · [快速运行](#quickstart) · [桌面性能实测](DESKTOP_PERFORMANCE.md) · [开发路线图](ROADMAP.md) · [串口协议](esp32-s3/PROTOCOL.md)

## 硬件连接

```text
目标机 HDMI 输出 ──→ USB 视频采集卡 ──→ 控制机 USB 3.x
目标机 USB 接口  ←── ESP32-S3 原生 USB HID ←── CH340 串口或 BLE ←── 控制机
```

| 所在端 | 本机验证配置 | 用途 |
| --- | --- | --- |
| 控制机 | MS2131 USB3.0 UHD，`345f:2131` | 视频节点输出 YUYV 4:2:2，另一个节点仅提供元数据 |
| 控制机 | CH340，`1a86:7523` | `/dev/ttyUSB0`，115200 8N1，收发 ASCII 命令 |
| 目标机 | ESP32-S3 原生 USB，`303a:4004` | 接收键盘与绝对鼠标报告 |

控制侧支持[串口配对与 BLE 连接](esp32-s3/BLE.md)。原串口板仍可照常使用。启用蓝牙需刷写新版固件，控制机使用 Linux BlueZ。重复点击「通过串口配对蓝牙」会检查并复用已有配对，点击「应用并重连」才切换连接。也可以传 `-port ble://AA:BB:CC:DD:EE:FF`。

设备编号可能随插拔变化。分接两台电脑前，按开发板的[接线说明](esp32-s3/PROTOCOL.md#connect)确认双 USB 供电方式。固件构建和刷写见[操作指南](esp32-s3/BUILD_FLASH.md)。

早期实测使用 4K 目标桌面和 1920×1080 采集画面。更换目标机后以实际协商尺寸为准。单屏完整画面可按有效区域的相对位置映射到 HID 的 0–32767 范围。`SIZE` 只定义 `MOVE` 使用的坐标范围。黑边、裁剪、旋转和多屏布局需要单独标定。

<a id="quickstart"></a>

## 快速运行

| 目标 | 入口 | 设备与授权 |
| --- | --- | --- |
| 仅查看画面或框选文字 | `./bin/kvm-hub -port off` | 只使用采集卡，区域 OCR 无需 MCP |
| 本机 Agent 观察桌面 | `./bin/kvm-hub -mcp -port off`，由客户端启动 `./bin/kvm-mcp -connect` | 共享 GUI 采集。默认关闭截图和输入 |
| 手动操作目标机 | `./bin/kvm-hub -desktop` | 连接键鼠桥后，在窗口中启用控制 |
| 无窗口运行 MCP | [独立模式](MCP.md#独立运行) | 直接持有设备。关闭占用同一设备的程序 |
| 无硬件调试 | [离线回归](MCP.md#本地回归) | 使用 PNG 或 JPEG，不打开采集卡和串口 |
| 检查已刷写的开发板 | [固件与串口诊断](esp32-s3/README.md) | 已运行 `s3_hid` 的板子无需为本次 Go 重构重新刷写 |

<a id="build"></a>

### 构建目录与命令

使用 Go 1.27.3 或更新版本。采集驱动支持 Linux amd64 和 arm64。桌面端需要 Linux 图形环境和可用的图形驱动，CLI 可在无头环境单独构建。请根据枚举结果替换设备路径，并确认当前会话对设备有读写权限。

```bash
# 在本仓库任意子目录执行，先切到含 go.mod 的仓库根目录
cd "$(git rev-parse --show-toplevel)"
# Linux Wayland 桌面版需要 C 编译器、pkg-config 和下列开发库
pkg-config --modversion gtk+-3.0 wayland-client wayland-egl egl glesv2
CGO_ENABLED=1 go build -o bin/ ./cmd/...
```

构建生成 `bin/kvm-hub`、`bin/kvm-mcp` 和 `bin/kvmctl`。如果使用无 Git 元数据的源码包，直接进入同时包含 `go.mod`、`cmd/` 和 `internal/` 的目录，跳过上面的 `cd`。

**遇到 `pattern ./cmd/...: lstat ./cmd/: no such file or directory`** 时先检查 `pwd`。若当前已经在 `kvm-hub/cmd/`，`./cmd/...` 会指向不存在的 `cmd/cmd/`。也可以留在 `cmd/` 执行 `CGO_ENABLED=1 go build -o ../bin/ ./...`，产物仍写入仓库根目录的 `bin/`。后续示例均从仓库根目录执行。

### 首次运行

```bash
./bin/kvmctl devices
./bin/kvm-hub -desktop -port off         # 首次核对画面，暂不连接键鼠桥
```

没有已保存的视频配置时，程序会自动选择唯一的支持 YUYV 的 `USB3.0 UHD` 采集卡。其他型号或多张同名采集卡需在「设备与显示」选择，或使用 `-device` 指定 `kvmctl devices` 列出的路径。GUI 显示当前节点，应用设置时优先保存 `/dev/v4l/by-id/` 下的链接。CLI 和独立 MCP 使用自动选择或显式参数，不读取 GUI 配置。

**优先看清文字**　GUI、独立 MCP 和 CLI 的默认采集模式为 1920×1080 YUYV 30 fps。已有 GUI 配置优先，在「设备与显示」中调整「采集 fps」，或用 `-fps 30` 覆盖本次启动。本机 MS2131 在 50/60 fps 下明显损失横向细节，参考[同屏对照](DESKTOP_PERFORMANCE.md#detail)。仅设置 `-preview-fps 30` 不会改变采集质量。需要更流畅的移动时仍可选 `-fps 60`。

**更换设备后出现格式错误**　例如请求 YUYV 却收到 GREY 360×360，先检查旧的 `/dev/videoN` 是否已分配给内置摄像头。运行 `./bin/kvmctl devices` 核对名称和格式，重新选择采集卡并点击「应用并重连」。无持久链接的设备仍使用节点编号，重新插拔后需核对。

确认画面后，关闭上一步的窗口，再选择需要的运行方式。以下示例分组使用，前两行用于手动控制，后两行用于共享只读服务。

```bash
./bin/kvmctl status -port /dev/ttyUSB0         # 检查视频、串口与 USB 状态
./bin/kvm-hub -desktop -port /dev/ttyUSB0      # 直接打开近程桌面

./bin/kvm-hub -mcp -port off                   # 只读服务总览，不打开串口
./bin/kvm-mcp -connect                         # MCP 客户端启动的 stdio 桥
```

### 区域 OCR 与调用详情

在控制台点击「区域 OCR」定格当前采集画面，无需启动 MCP 或启用键鼠。拖选后自动识别，或点击「识别全图」处理整个有效区域。点击文字框单独提取文字并查看置信度，黄色框表示置信度低于 60%。点击「全部结果」恢复完整文本。可选中部分文字或点击「复制文本」。

对于代码、日志等连续文字，可勾选「密集文本」后点击「重新识别」。点击「更新画面」重新取帧并清空选区。画面只保存在内存中，返回总览即关闭。本地识别和 MCP 各自管理观察缓存和编号。选区操作不会向目标机发送键鼠输入。

按[本地识别指南](VISION.md)安装模型和依赖后，直接运行 `./bin/kvm-hub` 即可在区域 OCR 中使用 PP-OCRv5。结果栏底部显示实际后端。默认在 CPU 上按需识别，使用 NPU 可运行 `KVM_OCR_DEVICE=NPU ./bin/kvm-hub`。未安装模型时使用系统 Tesseract。通过 `-connect` 接入时，MCP 与区域 OCR 共用模型，各自保留独立的观察记录。独立 MCP 可指定 `-ocr-worker ./scripts/ppocr_worker.py`。

在控制台勾选「允许键鼠」后可独立授权「IDE 跳转键」「编辑键」和「允许 Enter」。编辑键支持退格、删除和撤销，Enter 可能执行命令，均默认关闭。输入文本前确认焦点及英文输入状态。使用 [`kvm_code` 和 `kvm_wait_symbol`](MCP.md#java-声明和跳转验证) 可只读提取可见 Java 类型、方法签名、导入和字段，或核对跳转后新出现的声明。这两个读取工具无需开启键鼠或截图权限。

连续导航时保持 MCP 长连接。已知位置的移动、原生滚动、Esc 和 `kvm_hover_scan` 可用纯差分观察，已有后续条件验证的单次动作可传 `skip_wait:true`。见[减少交互等待](MCP.md#减少交互等待)。

「最近调用」中每条记录都可点击「详情」查看参数和返回值，也可复制单栏或清空列表。详见[保留范围与隐私说明](MCP.md#设备授权与接管)。

### 桌面操作

1. 从总览点击「近程桌面」，默认只预览。进入预览、返回总览或查看设备设置时，MCP 客户端保持连接，正在执行的操作继续。完全禁用串口请传 `-port off`。连接串口时程序会检查目标 USB 状态并清理残留的按键。启动后先核对设备、画面和 `USB 1`。
2. 通过「设备与显示」选择分辨率、帧率、渲染路径、颜色和缩放。「应用并重连」会保存到 `$XDG_CONFIG_HOME/kvm-hub/settings.json`，默认位于 `~/.config/kvm-hub/`。命令行可覆盖已保存的设置。
3. 用「校准」显示五个参考点。有黑边时用采集帧像素填写有效区域 `x,y,width,height`，也可传 `-active`。窗口留白和有效区域外的点击会被丢弃。截图以 PNG 保存到用户主目录。
4. 点击「启用键鼠」。若 MCP 服务已获键鼠权限，选择「停止并接管」会断开客户端并切换到本地控制。选择「继续预览」或按 Esc 保留服务。只读 MCP 可与本地控制同时使用。**按 F10 或点击「释放控制」即可退出控制。** 要向目标发送 F10 或本地桌面拦截的组合键，请用控制工具栏。失焦、隐藏、最小化、切换设备、视频中断时撤销控制。恢复连接后需重新启用。

工具栏的「1:1」按采集像素显示，视口太小时会裁切，再次点击切回缩放。YUYV 的 `packed` 路径另有「锐化」，默认关闭，在 GPU 上轻度增强亮度边缘。两个开关都可即时切换，不重连硬件，不改变截图、MCP 亮度样本或 OCR 输入。锐化不能恢复采集时丢失的笔画。

### 打字时使用触控板

如果按住字母键后触控板暂停响应，而外接鼠标正常，先检查宿主机的[打字防误触](https://wayland.freedesktop.org/libinput/doc/latest/palm-detection.html#disable-while-typing)。它可能在应用收到事件前就过滤了触控板输入。Wayland 快捷键锁定不会解除这个限制。

在 KDE 下，可在系统设置的触控板页面检查「打字时禁用触控板」。KVM Hub 不修改宿主机的触控板设置。

### Wayland 快捷键锁定

在原生 Wayland 的 GTK 3 窗口中点击「启用键鼠」，程序会为当前窗口和默认键盘请求[抑制桌面快捷键](https://wayland.app/protocols/keyboard-shortcuts-inhibit-unstable-v1)。看到 **「快捷键已锁定」** 后再使用 Super、Alt+Tab 等组合键。只有窗口获得焦点且持有控制权时才会申请。预览和后台窗口不监听全局键盘。

- **F10** 始终用于本地退出控制。失焦、最小化、打开设置、设备断连或桌面撤销授权时释放控制。重新聚焦后需要再次点击「启用键鼠」。
- 「等待桌面确认」和「快捷键未锁定」表示宿主仍可能响应组合键。桌面可以保留紧急退出等特定快捷键，必要时使用工具栏向目标发送。
- 在 Wayland 会话中如果程序经 XWayland 启动，可用 `GDK_BACKEND=wayland ./bin/kvm-hub` 指定原生后端。X11 和 `CGO_ENABLED=0` 构建仍可用 MyGo 预览和普通键鼠透传，不提供 Wayland 锁定或独立视频层。

### 诊断与截图

使用相同设备前请先关闭占用它的窗口。以下命令不产生键鼠动作。截图包含目标桌面内容，写入新文件。

```bash
./bin/kvmctl probe -duration 30s
./bin/kvmctl snapshot -o desktop.png
./bin/kvmctl hid -port /dev/ttyUSB0 -count 50 PING
./bin/kvmctl hid -port /dev/ttyUSB0 STATUS
```

串口可通过 `-port` 或 `S3_PORT` 指定，支持 `/dev/serial/by-id/` 下的稳定路径。`USB=1` 表示目标侧已就绪，空闲时应看到 `BUTTONS=0 MODS=0 KEYS=0 PENDING=0`。固件的 `POS` 只记录板子报告的位置。

`test-corners` 会实际移动光标到四角和中心，`type-us` 会按美式键盘布局输入 ASCII，`hid` 可发送单条[协议命令](esp32-s3/PROTOCOL.md#commands)。请在专用测试桌面执行。单条诊断命令没有桌面会话的长按续期。

## 视频性能

默认 `-render packed` 把 YUYV 两个像素装入一个四通道纹理单元，在 GPU 上解包和转换颜色。紧密排列的帧由位图直接持有 V4L2 映射，直到下一次更新。行尾有填充时逐行复制。仍有纹理上传开销。可选 `-render nv12` 和 `-render rgba`，MJPEG 使用 CPU 解码。色彩默认跟随驱动，可用 `-matrix 601|709` 和 `-range limited|full` 覆盖。

**Wayland 默认加速**　在 `packed`、`fit`、紧密排列 YUYV 下，桌面端优先将视频放在独立 EGL 子表面，顶部显示 `wayland-egl`。MyGo 仍管理窗口、键鼠和工具栏。打开设置、显示校准标记、切换到其他缩放方式或原生路径不可用时，自动使用 MyGo 绘制。勾选「仅 MyGo 渲染」或传入 `-mygo-only` 可单独关闭视频加速，快捷键锁定保持可用。

后端重构前的实机记录来自 358H + Arc B390、KDE Wayland 2 倍缩放、1080p60、连续预览不限帧，两轮各 30 秒实测更新率均为 59.97 fps。进程 CPU 从 MyGo 的 **23.04%** 降至 Wayland EGL 的 **7.02%**，100% 对应一个逻辑核。监看场景仍可传入 `-preview-fps 30` 独立限制预览刷新。详见[实机复现步骤](DESKTOP_PERFORMANCE.md#egl)。

后端重构后的[合成帧对照](DESKTOP_PERFORMANCE.md#local)中，借还最新帧仍为零分配，1080p 亮度提取中位耗时从 569 µs 降至 360 µs。这组数据并未测量 GPU 呈现和整机 CPU。

## 代码结构与测试

| 目录 | 职责 |
| --- | --- |
| [backend](internal/backend/) 和 [local](internal/backend/local/) | 定义设备、预览、视觉取帧和输入接口。进程内后端管理硬件生命周期和动作执行 |
| [capture](internal/capture/) | Linux V4L2、设备模式、帧引用计数与最新帧、截图和亮度差分 |
| [hid](internal/hid/) | CH340 串口、BlueZ 配对与 BLE GATT、协议校验、状态解析与 US 键盘映射 |
| [kvm](internal/kvm/) | 输入租约、命令排序和合并、失联释放、视口与绝对坐标变换 |
| [gui](internal/gui/) | MyGo 窗口、纹理、输入事件与性能测量 |
| [wayland](internal/wayland/) | Linux 桌面原生扩展，处理快捷键抑制和 EGL 视频子表面 |
| [vision](internal/vision/) | 感知接口、坐标映射、区域变化、版本缓存和观察时效 |
| [ocr](internal/ocr/) | Tesseract 与通用本地识别进程适配器 |
| [codeview](internal/codeview/) | 从 OCR 文字行提取 Java 声明，与模型和 MCP 传输解耦 |
| [mcp](internal/mcp/) | 工具、资源、私有套接字、输入授权和动作证据 |
| [settings](internal/settings/) | 配置校验与保存 |
| [cmd](cmd/) | 桌面和 CLI 入口。CLI 不依赖 MyGo |

```bash
CGO_ENABLED=0 go test ./...
CGO_ENABLED=1 go vet ./...
# 只用合成画面的原生着色器测试
sh internal/wayland/testdata/pixels.sh
# 可选，在 Wayland 桌面短暂申请并释放快捷键锁定，验证视频层缩放与重建
CGO_ENABLED=1 go run ./internal/wayland/testdata/probe
# 可选，使用 Mesa 软件渲染和 EGL 比对 Shader 输出
CGO_ENABLED=0 KVM_TEST_GL=1 LIBGL_ALWAYS_SOFTWARE=true go test -count=1 ./internal/gui
# 竞态检测需要支持 cgo 的测试工具链
CGO_ENABLED=1 go test -race ./...
```

## 当前实现与部署计划

`kvm-hub` 和独立 `kvm-mcp` 在启动时组装本地后端与识别器。预览、MCP 和模型可以独立测试。`kvmctl` 保留直接访问驱动的诊断能力。

- **预览与手动控制** 通过 `Video.Latest` 借用最新帧，紧凑 YUYV 直接交给原来的 MyGo 或 Wayland 路径。手动键鼠继续使用会话原有的合并队列。本地调用无需序列化、编码或进程间转发。
- **视觉识别** 只依赖 `Frames.Status/Sample`。采集端按需提供独立的亮度图或彩色图，归还设备缓冲区后再做 OCR。采集代次和内容版本均未变化时可以复用亮度图。识别器仍由 `vision.PerceptionProvider` 注入。
- **MCP 输入** 在工作站校验权限、单次观察和画面变化。`Actions.Perform` 每次接收一个完整动作。设备侧检查采集代次、尺寸和时效，持有控制权并执行整个动作，遇到取消或视频中断就释放。详见[离线性能对照](DESKTOP_PERFORMANCE.md)。

下表列出部署目标。设备持有者、帧生命周期和未来节点协议约束见[架构说明](ARCHITECTURE.md)。当前只实现进程内设备后端，`-connect` 仍使用本机 Unix 套接字。独立网络节点和视频编码留在 Phase 2.5。

| 组件 | 职责 | 部署方式 |
| --- | --- | --- |
| **KVM Node** | 独占采集卡与串口，分发原始帧，管理控制权、输入释放及可选硬件编码 | 控制机内嵌或独立无头 Linux 节点 |
| **KVM Client** | MyGo 预览、键鼠透传、设备管理、人工接管 | 本地直接读取原始帧，远程通过 WebRTC 接收视频 |
| **AI Gateway** | 本地 OCR、轻量视觉模型、动作验证和 MCP Server | 可与桌面端同机，嵌入式部署时优先放在工作站 |

本地模式下，三个组件可以共享进程内会话，预览无需编解码。远程模式下，节点负责采集、硬件编码和 HID 仲裁，计划用 Pion WebRTC 传输视频与输入。嵌入式选型先核实 USB 带宽和编码器输入格式。当前 1080p60 YUYV 的有效数据约为 **248.8 MB/s**，USB 2.0 无法承载这一模式。

同一时刻只有一个控制者能发送输入。节点只为有效控制者续期，失焦、断线或接管时停止续期并释放按键。AI 默认接收带帧编号的 OCR 文字行和坐标摘要，必要时再取局部图或全图。执行点击前要复核目标区域。

核心和无头 CLI 继续支持纯 Go 构建（`CGO_ENABLED=0 go build -o bin/ ./cmd/kvmctl`）。桌面端使用 cgo 启用 Wayland 扩展，可用 `CGO_ENABLED=0 go build -o bin/ ./cmd/kvm-hub` 构建兼容版。图形驱动、厂商编码库及推理服务的运行时依赖分别管理。桌面端、MCP 和诊断工具共用[根模块](go.mod)。

## 开发进度

| 阶段 | 交付内容 | 状态 |
| --- | --- | --- |
| 0 | ESP32-S3 固件、串口协议和参考客户端 | 已完成 |
| 1 | Go 本地设备后端、采集、HID、会话与 `kvmctl` | 已通过 ARM64 交叉构建与模拟中断测试，待板上和长时验收 |
| 2 | MyGo 窗口内近程控制 | 已实现，待闭环与稳定性验收 |
| 3 | 本地 MCP、区域 OCR、Java 摘要、跳转验证和受控输入 | 当前优先。继续验证实机识别、动作反馈和人工接管 |
| 2.5 | 局域网 WebRTC 和硬件编码 | 本地 AI 闭环之后 |
| 4+ | 嵌入式适配、多节点和跨平台扩展 | 计划中 |

各阶段的交付物、依赖关系和验收方法见 [ROADMAP.md](ROADMAP.md)。
