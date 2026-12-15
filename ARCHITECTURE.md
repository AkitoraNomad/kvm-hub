# KVM-Hub 架构与部署边界

[运行入口](README.md#quickstart) · [MCP 权限与调用](MCP.md) · [识别器接入](VISION.md) · [性能对照](DESKTOP_PERFORMANCE.md) · [路线图](ROADMAP.md)

现有进程都运行在控制机上。目标机只接收 USB 键鼠报告并输出 HDMI 视频，无需部署代理。`backend` 描述进程内 Go 接口，当前实现为 `local.Provider`。

## 进程与设备归属

| 运行方式 | 持有设备的进程 | MCP 和识别器所在位置 |
| --- | --- | --- |
| 桌面控制台与 `kvm-mcp -connect` | `kvm-hub` | GUI 进程提供服务。桥接进程只在 stdio 和本机 Unix 套接字之间转发消息 |
| 独立 `kvm-mcp` | `kvm-mcp`，默认仅打开视频 | 同一进程提供 stdio 服务，按需调用外部识别器 |
| `kvm-mcp -image …` | 无 | 独立进程使用指定图片，禁用键鼠 |
| `kvmctl` | 单次诊断由 CLI 直接访问所选设备 | 无 MCP 或识别器 |

`-port off` 可让 GUI 完全不打开串口。MCP 只读权限仅约束 MCP 工具，GUI 自己仍可连接键鼠桥。独立模式与 GUI 不应争用同一设备。共享 GUI 采集时，服务和模型参数都在 GUI 端设置。

```text
控制机
  V4L2 → capture.Feed ┬─ Video.Latest → MyGo / Wayland EGL
                      └─ Frames.Sample → vision.Engine → OCR 提供方
                                           ├─ layout.Provider → 窗口区域与标题候选
                                           ├─ GUI 区域 OCR（定格）
                                           └─ MCP 观察、复核和变化证据

  GUI 物理键鼠 → Manual ──────────────────┐
  MCP 单次动作 → Actions.Perform → 动作分步 ┴─ kvm.Session → 串口或 BLE GATT → ESP32-S3
```

[控制机蓝牙接入](esp32-s3/BLE.md)复用 `hid.Device` 接口。GUI 通过可选的 `backend.BLEPairer` 调用已打开的串口，成功后将新地址放入设置草稿。固件仅在 USB 工作任务执行键鼠命令，串口和蓝牙按会话互斥。

## 接口与所有权

| 接口 | 调用者 | 实现约定 |
| --- | --- | --- |
| [`backend.Provider`](internal/backend/backend.go) | GUI、命令入口 | 枚举设备、模式和端口，创建视频源和控制连接。替换设备时关闭旧连接 |
| `backend.Video` | 预览与采集生命周期管理 | `Run` 随上下文结束，通知回调不阻塞。`Latest` 返回最新变化帧的一份只读引用，使用完调用 `Release` |
| `backend.Frames` | [视觉引擎](internal/vision/observe.go) | `Status` 读取本地缓存，`Sample` 按需交付独立像素及其时间和版本。识别器不持有驱动缓冲区 |
| `backend.Manual` | [GUI 输入](internal/gui/input.go) | 使用控制租约和原有事件队列。只合并相邻移动，按下、松开和滚轮保持顺序 |
| `backend.Actions` | [MCP](internal/mcp/actions.go) | 一次提交一个动作，设备侧分步执行并释放本次租约。结果不确定时不重发 |
| [`layout.Provider`](internal/layout/windows.go) | [视觉引擎](internal/vision/desktop.go) | 接收只读亮度图和有效区域，返回几何候选。可用 `vision.NewWithLayout` 注入检测器，无需依赖 OCR、MCP 或采集设备 |
| `vision.PerceptionProvider` | 视觉引擎 | 按选区识别并返回整帧坐标。可选 `BlockProvider` 处理密集文本。进程外协议见 [VISION.md](VISION.md#自定义工作进程协议-v1) |

### 预览与取帧

[采集循环](internal/capture/feed.go)只保留最新画面。最后一个引用释放后，驱动才能复用缓冲区。紧密排列的 YUYV 帧可直接借给 [Packed 位图](internal/gui/preview.go)，下一次位图更新后归还上一帧。带行填充的帧需要逐行整理。GPU 仍需上传纹理。预览限帧独立于采集帧率。

[视觉取样](internal/capture/sample.go)在同一次加锁中读取帧、版本和采集时间，随后在锁外提取像素。YUYV 直接取 Y，MJPEG 先解码。截图和 GUI 定格按需取彩色图。当前后端提取整帧，视觉层再选择识别区域。缩小 ROI 可减少识别和返回内容，不能降低 USB 的采集带宽。

| 标识 | 什么时候变化 | 能否用于输入 |
| --- | --- | --- |
| `Generation` | 同一视频源成功重开时递增 | 用于识别重连，单独使用无效 |
| `Version` | 发布新帧时递增。启用去重时，格式和字节相同只刷新采集时间 | 同代同版本可复用亮度图，单独使用无效 |
| `revision` | 同一范围内的文字表更新时 | 用于 `kvm_changes` |
| 观察结果顶层的 `frame_id` | 每次发布观察时，包括缓存命中 | 最新有效观察可消费一次，另受权限和复核限制 |

版本仅在所属视频源内有意义。更换视频源时重建观察引擎。`-continuous` 会让相同画面也产生新帧版本，区域文字缓存仍可按像素复用。

### 输入与中断

1. MCP 检查权限，消费最新观察，验证目标与 ROI，再复核画面。复核确认版本未变时复用上次亮度图。
2. [本地动作执行器](internal/backend/local/action.go)接收采集坐标、有效区域、尺寸和帧标识。它将拖动、双击或整段文字展开为有序键鼠命令。手动操作直接走 `Manual`。
3. 两条路径共用 [`kvm.Session`](internal/kvm/session.go) 的单持有者租约。租约有效期 1.2 秒，按住期间约每 500 ms 给固件续期。固件另有约 2 秒的释放看门狗。
4. 动作执行时逐步检查视频状态。断流、采集重开、取消或输入失败会终止剩余操作，撤销相应租约并请求释放。已经发出的报告可能已经生效。恢复后重新观察，不能自动重放。
5. 普通动作默认等待画面变化，可由客户端选择 `skip_wait` 并单独核验。授权和复核仍在 MCP 层完成。[悬停扫描](internal/mcp/hover.go)共享同一取消入口，逐点向后端提交移动。停留和 OCR 期间不持有控制租约。`vision.Engine.Probe` 只识别已取样的提示区域，不发布观察，不产生新输入权限。

## 将来拆出嵌入式节点

当前可以交叉编译 Linux ARM64 设备后端和诊断工具。独立 `kvm-node`、节点认证、网络协议、硬件编码和远程 ROI 尚未实现。`-connect` 只支持本机 GUI。

计划让节点持有 V4L2、编码器、串口和租约，工作站保留 GUI、MCP、识别器及观察历史。工作站适配器需要缓存视频和状态，保证预览与状态轮询不会等待网络往返。传输协议要单独定义会话标识、帧序号、时效、坐标空间及断线撤销，不能直接传递内存指针或比较两台机器的单调时钟。具体任务见[网络阶段](ROADMAP.md#network)。

## 验证边界

以下命令在[仓库根目录](README.md#build)运行，测试使用合成帧与模拟串口。完整 MCP 测试需要允许在临时目录创建 Unix 套接字。

```bash
go test ./internal/backend/... ./internal/capture ./internal/kvm ./internal/vision ./internal/gui ./internal/mcp
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build ./internal/backend/local ./cmd/kvmctl
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go list -deps ./internal/backend/local | grep '^kvm-hub/'
```

预期项目内依赖限于 `capture`、`hid`、`kvm`、`backend` 和 `backend/local`。上述多包构建只检查编译。要输出可部署的 ARM64 诊断程序，运行 `CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o bin/linux-arm64/kvmctl ./cmd/kvmctl`。板上 USB 带宽、时延和内存占用仍需实测。
