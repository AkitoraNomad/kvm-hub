# Radxa ROCK 3C (`RK3566`) KVM-Node 硬件适配文档

本文档记录 **Radxa ROCK 3C** 作为 KVM-Hub 无头节点（`cmd/kvm-node`）的实机适配方案、关键驱动避坑、性能/温控基准，以及基于本机 USB OTG Gadget 替代 ESP32-S3 的 HID 实施方案。

---

## 1. 硬件与系统基线

| 项目 | 实机规格 / 状态 |
| --- | --- |
| 开发板 / SoC | Radxa ROCK3 Model C（Rockchip RK3566，4×Cortex-A55 @ 1.8 GHz，2 GB RAM） |
| 系统 / 内核 | Debian GNU/Linux 12 (bookworm)，`6.1.84-10-rk2410-nocsf` (`aarch64`) |
| 存储 / 启动模式 | 64 GB eMMC/TF（`/` 57 GB），`multi-user.target` 无头模式（常驻内存 ~186 MiB） |
| 供电口 | 独立 USB Type-C（**纯 5V 供电口，无 OTG 数据线**） |
| 视频采集口 | 蓝色 USB 3.0 Host（`fd000000.usb` / `usbhost`，5000M）→ 接 `MS2131 USB3.0 UHD` (`345f:2131`) |
| HID 输出口 | 中间上层 USB 2.0 OTG（`fcc00000.usb` / `usbdrd`，480M）→ 独立控制器，**与 USB 3.0 采集卡零冲突** |
| 网络接口 | `end1`（千兆有线，正式远控推荐）、`wlan0`（Wi-Fi，实测 RTT 均值 `6.59 ms`） |
| 用户权限组 | `radxa` 已加入 `video`、`render`、`plugdev`（读写 `/dev/hidg*`）、`dialout`（备用串口） |

---

## 2. 视频采集与 RK3566 硬件编码适配

### 2.1 MS2131 采集卡
- 识别为 `MACROSILICON USB3.0 UHD`（`345f:2131`），协商在 USB 3.0 `5000M`，稳定路径：
  `/dev/v4l/by-id/usb-MACROSILICON_USB3.0_UHD_20210623-video-index0`
- 支持 `YUYV 4:2:2` `1920×1080 @ 60/50/30/20/10 fps`，推荐默认 **`1080p30 YUYV`**（横向文字细节优于 60 fps，参见 `README.md`）。

### 2.2 关键驱动避坑（必读）
1. **严禁将 `YUY2/YUYV` 直接送入 `gst-rockchip` 的 `mpph265enc`**：
   - 虽然 `gst-inspect-1.0 mpph265enc` 声称支持 `YUY2`，但在 `6.1.84-10-rk2410-nocsf` + `gstreamer1.0-rockchip1 1.14-4` 下会触发内核 RGA 报错 `rga: Unsuport format [0xffffff]` 并引发 `__mmdrop` 内核空指针崩溃重启。
   - **正确做法**：必须先将 `YUYV` 转为 `NV12`（`MPP_FMT_YUV420SP`，高度 16 字节对齐至 `1088`）再送入 MPP 编码器。
2. **GStreamer `queue` 阻塞避坑**：不要在 `mpph265enc` 前直接串联默认参数的 `queue`（易触发缓冲池阻塞）。

### 2.3 P0 + P1 实测性能与延迟（`V4L2 DQBUF → HEVC NAL 就绪`）

- **P0（色彩转换与零拷贝路径）**：使用 ARM64 NEON (`vld2q_u8` + `vrhaddq_u8`) 直接将 V4L2 mmap 的 `YUYV` 帧写入 `librockchip_mpp` 分配的 16-行对齐（`1920×1088`）`MppBuffer` DMA 缓冲，替代 GStreamer `videoconvert`，同时消除 MPP 内部的非对齐内存拷贝。
- **P1（官方 OPP 满频配置，非超频）**：通过 `kvm-node-perf.service` 持久化：
  - `/sys/class/devfreq/fdf40000.rkvenc/min_freq`：`297000000` → **`400000000`**（官方 OPP 最高标称档 `400 MHz`）
  - `/sys/devices/system/cpu/cpu*/cpufreq/scaling_governor`：生产常驻推荐 **`ondemand`**（按需调频降低待机温度；极限低延迟压测时可临时设 `performance` 锁 `1.8 GHz`）
  - 内核三级温控（`60°C / 85°C passive`，`115°C critical`）保持不变。

| 方案（1920×1080） | 色彩转换 | HEVC 硬编 | 同步/解析/排队 | **板端总延迟（avg / p99 / max）** | CPU（4 核=400%） |
| --- | --- | --- | --- | --- | --- |
| 优化前 GStreamer 1080p30 | 10.50 ms (`videoconvert`) | 12.91 ms (297 MHz) | 1.36 ms | **24.77** / 26.39 / 26.50 ms | 85.6%（整机 21%） |
| 仅 P1 调频 GStreamer 1080p30 | 10.14 ms | **9.91 ms** (400 MHz) | 1.37 ms | **21.42** / 24.18 / 24.51 ms | — |
| **P0 + P1 1080p30（NEON 4 线程）** | **3.63 ms** | **9.40 ms** | 0.21 ms | **13.24** / 14.51 / 14.57 ms | **48.9%**（整机 12.2%） |
| **P0 + P1 1080p30（NEON 2 线程，日常推荐）** | **4.21 ms** | **9.47 ms** | 0.20 ms | **13.89** / 15.58 / 15.89 ms | **30.1%**（整机 7.5%） |
| **P0 + P1 1080p60（NEON 4 线程）** | **4.65 ms** | **9.55 ms** | 0.25 ms | **14.46** / 15.63 / 15.69 ms | **106.3%**（整机 26.6%） |

> 注：RK3566 的 `librockchip_mpp` 对 H.264 与 HEVC 编码速度基本一致（差值 < 0.5 ms）。双入口场景下，WebRTC 轻量网页端可优先协商 H.264 保证全浏览器兼容，重型桌面端可按需使用 HEVC 或 H.264。

### 2.4 裸板 10 分钟高码率温控压测
- **条件**：裸板无散热片，1080p30 实采，4 线程 NEON，`20 Mbps CBR`（`gop=10`，`qpmin=5`，实测均码率 `17.40 Mbps`），连续运行 `599.81s`（18,000 帧）。
- **结果**：
  - 帧率恒定 **`30.01 fps`**，零丢帧；板端总延迟 **`avg 13.63 ms` / `p50 13.31 ms` / `p99 17.15 ms`**；
  - 温度从 `38.3°C` 升至第 7–10 分钟稳定在 **`49.4–50.0°C`** 热平衡（GPU 峰值 `47.8°C`），距 `60°C` 一级降频线仍有 `10°C` 余量；
  - 全程 CPU 锁定 `1800 MHz`、VPU 锁定 `400 MHz`，**零降频、零延迟漂移**。

---

## 3. USB OTG 模拟 HID 适配（去 ESP32-S3 方案）

### 3.1 内核模块审计结论（免重编内核）
- 虽然 `/proc/config.gz` 中显示 `# CONFIG_USB_CONFIGFS_F_HID is not set`，但原厂内核已开启 `CONFIG_USB_F_HID=m`（`CONFIG_USB_G_HID=m` 联动编译），自带 `libcomposite.ko.xz` 与 `usb_f_hid.ko.xz`。
- 在 Linux 6.1 中 `usb_f_hid.ko` 加载时无条件向 `configfs` 注册 `hid` 函数，**直接 `modprobe libcomposite && modprobe usb_f_hid` 即可在 `configfs` 中动态创建多接口自定义 HID 设备**，无需重编内核，且兼容后续 `apt upgrade`。

### 3.2 设备树叠加层（DTBO）
- 原厂 `rk3566-rock-3c.dtb` 将 `usbdrd_dwc3`（`/usbdrd/usb@fcc00000`）写死为 `dr_mode = "host"`。
- 通过自定义 overlay `/boot/dtbo/rock-3c-usbdrd-peripheral.dtbo`（经 `u-boot-update` 写入 `/boot/extlinux/extlinux.conf` 默认项 `l0`，保留 `l0r` 救援项干净）将其切换为 `dr_mode = "peripheral"`：
  - 重启后自动暴露 UDC：`/sys/class/udc/fcc00000.usb`；
  - OTG 电源开关 `/sys/class/regulator/regulator.4/state`（`vcc5v0_otg`）自动变为 **`disabled`**（板端不再对外输出 5V）。

### 3.3 复合 HID 接口与报告格式（对齐现有 `internal/hid` 能力）
开机由 `kvm-hid-gadget.service`（`/usr/local/sbin/kvm-hid-gadget.sh`）通过 `configfs` 注册并绑定到 `fcc00000.usb`，配置为自供电（`bmAttributes=0xc0`，`MaxPower=0`），并通过 `/etc/udev/rules.d/99-kvm-hidg.rules` 赋予 `plugdev` 组 `0660` 权限：

| 设备节点 | HID 接口 | 长度 | 字节布局 | 说明 |
| --- | --- | --- | --- | --- |
| `/dev/hidg0` | Boot Keyboard (`protocol=1, subclass=1`) | 8 字节 | `[mods(1), 0x00, k0..k5(6)]` | 6 键无冲标准键盘（63 字节 USB HID 1.11 Appendix B.1 描述符），含 5-bit LED 输出报告，兼容 BIOS/UEFI |
| `/dev/hidg1` | Absolute Mouse (`protocol=0, subclass=0, no_out_endpoint=1`) | 7 字节 | `[buttons(1), x_lo, x_hi, y_lo, y_hi, wheel(int8), hpan(int8)]` | 5 键位图（bit0~4）、绝对坐标 `0..32767`（小端 uint16）、垂直滚轮与水平 AC Pan（`0x0238`，78 字节描述符），与 ESP32-S3 能力完全对齐 |

> **关键避坑（`configfs` 写入 `report_desc`）**：
> 1. Debian 下 `/bin/sh` 为 `dash`，内置 `printf` 不支持 `\xHH` 转义，会写入字面 ASCII 导致目标机拒收 HID 描述符、IN 端点永不轮询；
> 2. 鼠标描述符含 AC Pan (`0x0a 0x38 0x02`)，在 `configfs` 中必须用**单次 `write(2)` 系统调用**原子写入完整二进制（例如脚本中用 `python3` `os.write`），避免分片写入被 `f_hid` 覆盖截断。

### 3.4 5V 供电与防反灌硬件接线规范
- ROCK 3C 的 OTG 口为标准 **USB-A**，板载 `SY6280AAC` 高边开关在关闭态自带防反灌保护，软件切 `peripheral` 后 `vcc5v0_otg` 处于 `disabled`。
- **绝对禁止**：在恢复 `dr_mode = "host"` 时用普通 USB-A 公对公线直连目标机（会 5V 顶牛）。
- **免焊接现成安全接线方案**：
  1. **首选轻便方案**：普通 USB-A 公对公数据线 + 市售现成 **USB-A 5V 断电数据转接头（Power Blocker / 只传数据不充电转接头）**，物理断开 5V；若实测 RK3566 驱动需要 VBUS 电平才能触发枚举，再改用方案 2。
  2. **工业级最稳妥方案**：普通 USB-A 公对公数据线 + 成品 **ADuM3160 / ADuM4160 USB 隔离器**（支持 USB 1.1 全速 12 Mbps，公头插目标机、母口接 ROCK 3C OTG 口）。既 1500V 电气隔离防 5V 反灌与地环路，又向下游提供隔离 VBUS 电平，100% 保证枚举且满足键鼠 12 Mbps / 1 ms 轮询需求。

---

## 4. 后续 `cmd/kvm-node` 对接要点
1. **HID 驱动抽象**：在 `internal/hid/` 新增 Linux `hidg` 实现（打开 `/dev/hidg0`、`/dev/hidg1`，使用 `O_RDWR | O_NONBLOCK` + `poll` 超时写入，防止目标机关机/拔线时阻塞；断线/撤销租约时发送全 0 释放报告），直接对接现有 `kvm.Session` 与 `backend.Control`。
2. **编码链路集成**：在 `internal/encoder/` 中复用已验证的 `V4L2 mmap → NEON YUYV→NV12(1088) → librockchip_mpp` 链路（可作为 `kvm-node` 管理的轻量原生编码子进程，保持 Go 主体 `CGO_ENABLED=0`），实现双入口：
   - **重型桌面端 (`kvm-hub` + `kvm-mcp`)**：接入远程视频、键鼠控制与按需无损 ROI，继续在工作站本地运行 GPU VLM 布局、NPU OCR 与 MCP；
   - **轻量网页端 (WebRTC)**：浏览器直连 `kvm-node` 实现低延迟远程桌面预览与键鼠控制。
