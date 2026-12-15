# KVM-Hub 架构与部署边界

[运行入口](README.md#quickstart) · [MCP 权限与调用](MCP.md) · [识别与布局实测](VISION.md) · [性能对照](DESKTOP_PERFORMANCE.md) · [路线图](ROADMAP.md)

现有进程均运行在控制机上，目标机只接收 USB 键鼠报告并输出 HDMI 视频，无需部署代理。`internal/backend` 定义硬件持有者与客户端之间的强类型能力边界，当前进程内实现为 `internal/backend/local`。

## 进程与设备归属

| 运行方式 | 持有设备的进程 | MCP 与视觉模型所在位置 |
| --- | --- | --- |
| 桌面控制台与 `kvm-mcp -connect` | `kvm-hub` | GUI 进程提供服务，按需管理 OCR / 布局子进程；桥接进程只在 stdio 与本机 Unix 套接字之间转发 |
| 独立 `kvm-mcp` | `kvm-mcp`，默认仅打开视频 | 同一进程提供 stdio 服务，按需拉起并随退出回收本地 OCR / 布局子进程 |
| `kvm-mcp -image …` | 无 | 独立进程使用离线图片，禁用键鼠 |
| `kvmctl` | 单次诊断直接访问所选设备 | 无 MCP 或视觉模型 |

`-port off` 可禁用串口。共享 GUI 采集时，服务权限和模型参数在 GUI 端统一管理；独立模式与 GUI 不应争用同一硬件。

```text
控制机
  V4L2 → capture.Feed ┬─ Video.Latest → MyGo / Wayland EGL
                      └─ Frames.Sample → vision.Engine
                                           ├─ ocr 通道 (NPU PP-OCRv5 / Tesseract) → 文字观察、缓存与差分
                                           ├─ layout 通道 (4信号灰度门控 → GPU VLM 子进程 + 通用精修 / 几何回退)
                                           └─ MCP 观察、动作复核与变化证据

  GUI 物理键鼠 → Manual ──────────────────┐
  MCP 完整动作 → Actions.Perform → 分步展开 ┴─ kvm.Session → 串口或 BLE GATT → ESP32-S3
```

[控制机蓝牙接入](esp32-s3/BLE.md)复用 `hid.Device` 接口，串口与蓝牙在固件侧按会话互斥。

## 接口、契约与所有权

| 接口 | 调用者 | 实现约定 |
| --- | --- | --- |
| [`backend.HardwareAdmin`](internal/backend/backend.go) | 本机 GUI 设置、CLI | 枚举本机采集卡、模式与端口；远程客户端和网页端不依赖此接口 |
| `backend.Provider` | 本机命令入口 | 组合 `HardwareAdmin` 与视频/控制会话创建，替换设备时关闭旧连接 |
| `backend.Video` | 预览与采集管理 | `Run` 随上下文结束；`Latest` 零拷贝借出最新帧引用，用完 `Release` |
| `backend.Frames` / `RegionFrames` | [视觉引擎](internal/vision/observe.go) | `Status` 读缓存不阻塞；`Sample` / `SampleRegion(SampleSpec)` 交付脱离驱动缓冲的整帧或局部 ROI 像素 |
| `backend.Manual` | [GUI 输入](internal/gui/input.go) | 共享单持有者租约与合并队列，不阻塞 UI 线程 |
| `backend.Actions` | [MCP](internal/mcp/actions.go) | 接收强类型 `ActionKind`、`Principal`、会话级 `Session` 与单调 `Seq`、`Stamp` 与相对 `MaxAge`；执行失败返回结构化 `backend.ErrorCode` |
| [`layout.Provider`](internal/layout/desktop.go) / `ColorProvider` | [布局跟踪器](internal/vision/desktop.go) | 无状态单帧检测，与 OCR 通道解耦；仅门控未命中时按需取同帧 RGB，失败经熔断退避自动回退 `layout.Windows` |
| `vision.PerceptionProvider` | 视觉引擎 | 无状态选区 OCR，可选 `BlockProvider`；进程外协议见 [VISION.md](VISION.md#进程外工作协议-v1) |

### 预览、取帧与缓存

- **零拷贝预览**：紧密排列的 YUYV 帧直接借给 [Packed 位图](internal/gui/preview.go)或 Wayland EGL 子表面，下一次更新后归还驱动缓冲；有行填充时逐行整理。
- **优先亮度、按需彩色**：`Frames.Sample` 在同一次加锁中读取帧引用、版本和采集时间，锁外提取像素。常规差分、布局门控和 OCR 均走亮度图；仅截图、定格或布局门控未命中且接入 `ColorProvider` 时才取彩色图。
- **布局与 OCR 并发隔离**：`vision.Engine` 内置独立 `layoutTracker` 与 `ocr` 通道，GPU 布局推理期间不阻塞 NPU OCR 读取。`kvm_read(window_id)` 仅运行 `< 0.4 ms`、零分配的四信号灰度门控（任务栏应用区、窗口标题栏/边框、非正文区、正文内弹窗签名），永不隐式触发慢速 VLM；布局一旦失效立即返回 `stale window layout`。

| 标识 | 变化时机 | 用途与边界 |
| --- | --- | --- |
| `Generation` | 视频源成功重开时递增 | 识别重连，旧观察与布局全部失效 |
| `Version` | 发布新帧时递增 | 同代同版本复用亮度图 |
| `layout_revision` | 窗口几何或标题更新时递增 | 仅用于 `kvm_read`/`kvm_code` 定位，不能授权输入 |
| `revision` | 同一 ROI 文字表更新时递增 | 用于 `kvm_changes` 增量同步 |
| `frame_id` | 每次发布观察时签发 | 一次性输入令牌，受权限与执行前画面复核约束 |

### 输入、错误分类与中断

1. MCP 校验权限、消费一次性 `frame_id`、复核目标与画面，随后构造含 `ActionKind`、`Principal`、本次服务实例随机 `Session` 和单调 `Seq` 的完整 `backend.Action` 提交给 `Actions.Perform`。
2. [本地动作执行器](internal/backend/local/action.go)完全按**设备侧自身单调时钟**校验 `Stamp` 与相对 `MaxAge`（不依赖调用方墙钟），在成功获取单持有者租约（1.2 s 有效期，按住期间每 500 ms 续期，固件另有 ~2 s 看门狗）后才按 `(Principal, Session)` 校验并推进 `Seq` 高水位，确保预检或 `ControlBusy` 失败不消耗序号，也避免服务重启后被旧序号阻塞。
3. `backend.ErrorCode` 已定义 `InvalidInput`、`StaleFrame`、`ControlBusy`、`Canceled`、`DuplicateSeq`、`LeaseRevoked`、`DeliveryUncertain` 与预留给未来网络节点鉴权的 `Unauthorized`。当前本地 `Perform` 路径均返回结构化 `backend.Error`：触碰 HID 前的 `InvalidInput` / `StaleFrame` / `ControlBusy` / `Canceled` 可安全重试；`DuplicateSeq` 及执行中途断流、取消、租约撤销或串口异常导致的 `LeaseRevoked` / `DeliveryUncertain` 均满足 `SafeToRetry == false`，严禁自动重放（`ErrUnauthorized` 尚未由本地执行器返回，设备打开与配对错误仍保持底层传输错误）。

## 未来网络化与双形态客户端边界

当前仅实现进程内 `internal/backend/local`，本地 MCP 使用当前用户私有 Unix 套接字（`0700` 目录、`0600` 套接字与 UID 校验）。进入 Phase 2.5 网络化后，拆分为三类职责清晰的部署角色：

```text
kvm-node（无头硬件节点，CGO_ENABLED=0）
  ├─ 独占 V4L2、硬件 H.264 编码、ESP32-S3 HID 与单持有者租约仲裁
  ├─ 节点单调时钟签发 FrameStamp，提供 WebRTC 视频/键鼠通道与按需高清 ROI 接口
  └─ 负责按角色/作用域鉴权（viewer / controller / ai_gateway）与控制审计日志
       │
       ├──→ 重型桌面端（kvm-hub + kvm-mcp）：MyGo 预览与远控 + 本地 GPU VLM 布局 + NPU OCR + MCP
       └──→ 轻量网页端（Browser SPA）：以 WebRTC 远程预览与键鼠控制为主，仅保留极轻量可选 ROI 抓图/小字 OCR
```

`internal/backend` 已提前剥离 `HardwareAdmin` 并固定 `ActionKind`、`ErrorCode`、`Principal`/`Seq`、节点侧相对 `MaxAge` 与 `SampleSpec`（局部 ROI），后续接入网络适配器时，桌面端的 `vision.Engine`、`layout` 门控与 `mcp.Gateway` 无需重写核心逻辑。

## 验证边界

```bash
go test -race ./...
go test -bench=BenchmarkStable -benchmem ./internal/layout
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build ./internal/backend/local ./cmd/kvmctl
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go list -deps ./internal/backend/local | grep '^kvm-hub/'
```

`internal/backend/local` 的项目内依赖严格限于 `capture`、`hid`、`kvm`、`backend` 与 `backend/local`，不引入 GUI、MCP、OCR 或布局模型运行时。
