# 本地屏幕识别、桌面布局与离线测量

[运行入口](README.md#quickstart) · [架构与接口边界](ARCHITECTURE.md) · [MCP 调用与代码阅读](MCP.md)

## 运行方式与后端选择

| 入口 | 取样来源 | OCR 后端 | 桌面布局后端 |
| --- | --- | --- | --- |
| GUI 区域 OCR | 定格彩色画面转灰度 | 自动优先内嵌 PP-OCRv5（缺失时回退 Tesseract） | 不调用 |
| GUI 共享 MCP（`-connect`） | 最新亮度图（布局未命中时按需取同帧 RGB） | 与 GUI 共用，观察缓存独立 | `-layout-worker` 指定子进程（故障熔断回退 `layout.Windows`） |
| 独立实时 / 离线 MCP | 亮度图或 `-image` 离线图 | 默认 Tesseract，`-ocr-worker` 切换 PP-OCRv5 | 默认 `layout.Windows`，`-layout-worker` 切换本地 VLM 子进程 |

PP-OCRv5 与 OpenVINO GenAI 布局工作进程均运行在独立 Python 子进程中，Go 构建保持 `CGO_ENABLED=0`。推荐在 Core Ultra 358H 上按硬件分工并行：**NPU 跑 PP-OCRv5（`KVM_OCR_DEVICE=NPU`）、Arc B390 GPU 跑 Qwen3-VL-4B 布局（`KVM_LAYOUT_DEVICE=GPU`）**，两者在 `vision.Engine` 中使用独立并发通道，互不阻塞。

```bash
CGO_ENABLED=0 go build -o bin/ ./cmd/kvm-mcp
# 仅首次下载 OCR 模型需联网，下载后按 SHA-256 校验，推理期全程离线
python3 scripts/fetch_ocr_models.py --tessdata /usr/share/tessdata
KVM_OCR_DEVICE=NPU go test -count=1 -v -run TestModelDelta ./internal/ocr
# 离线联调双模型（GPU 布局 + NPU OCR）
KVM_OCR_DEVICE=NPU KVM_LAYOUT_WIDTH=1280 ./bin/kvm-mcp \
  -image fixture.png -ocr-worker ./scripts/ppocr_worker.py -layout-worker ./scripts/layout_worker.py
```

<a id="desktop"></a>

## 桌面布局与四层架构

生产机多窗实测暴露了纯几何窗口检测的泛化瓶颈：水印打断最小化按钮导致漏检、浏览器标签分隔线和 IDE 工具栏图标被误判为分屏左边界、背景网页线条混入浮动窗口边界。现已重构为四层架构：

1. **本地视觉模型子进程**（[layout_worker.py](scripts/layout_worker.py) + [worker.go](internal/layout/worker.go)）：按需懒启动，生命周期随客户端退出回收；启动时先发就绪握手，在 Arc B390 GPU 上用 OpenVINO GenAI 运行 `Qwen3-VL-4B-Instruct-int4-ov`，输出窗口粗框、应用名（`app`）、最大化标记、叠放层序（`z_index`）与活动窗（`active`）。
2. **通用几何精修与熔断回退**（[refine.go](internal/layout/refine.go)、[windows.go](internal/layout/windows.go)）：对模型粗框做无应用特化的像素级边缘梯度吸边、任务栏检测、标题栏高度与滚动条剥离、黑底终端 `dense` 判定；模型异常或超时时按 `30s → 2m → 5m` 指数冷却熔断并自动回退至 `layout.Windows`，避免重复等待超时。
3. **四信号快速门控缓存**（[gate.go](internal/layout/gate.go)）：全程在灰度图上零分配运行，按任务栏应用区（排除右侧时钟/托盘）、窗口标题栏与浮动外框、非正文区、以及正文内弹窗签名（闭合矩形框 / 模态变暗 / 新关闭 `×`）判定布局是否变化。仅正文滚屏、打字、光标闪烁或时钟跳动时 0 VLM 直接复用缓存；`kvm_read(window_id)` 仅执行该门控，失效即快速报错，不阻塞调用 VLM。
4. **标题与正文 OCR**（[desktop.go](internal/vision/desktop.go)）：仅对变化窗口的精修标题小区域做 OCR，正文按需在 NPU 上读取。

### 358H 离线多模型对比（5 张 1920×1080 实采样本，10 个窗口）

测试机为 Core Ultra X7 358H、Arc B390（Vulkan0 / OpenVINO GPU）、Intel AI Boost NPU、30 GiB RAM，OpenVINO 2026.5.0 + OpenVINO GenAI 2026.5.0.0、`llama.cpp b13304`。样本涵盖最大化 PowerShell / Chrome / IDEA、多窗堆叠、屏幕边缘裁切与对角水印，截图不随仓库分发。

| 方案（统一结构化 JSON Schema） | 缓存加载 | TTFT | 热态中位耗时 | 检出 (IoU≥0.75) | 误报 | 精修平均 IoU / 4 边均误差 | 应用 / 活动窗 | 峰值 Host RSS |
| --- | :---: | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| 几何基线 `layout.Windows` | — | — | ~20 ms | 4/10 | 5 | 仅命中窗 1.000 / 0 px | — / 0/5 | ~0 MiB |
| `llama.cpp` Vulkan `Qwen3-VL-2B` 720p | 1.36 s | 3.84 s | 8.95 s | 5/10 | 11 | 0.790 / 80.9 px | 6/10 / 3/5 | 1,174 MiB |
| `llama.cpp` Vulkan `Qwen3-VL-4B` 720p | 1.21 s | 4.26 s | 7.38 s | 8/10 | **0** | 0.976 / 5.2 px | 8/10 / **5/5** | 480 MiB* |
| OpenVINO `NPU` `Qwen3-VL-4B int4-gq-ov` 720p | 1.90 s | 7.98 s | 13.14 s | 3/10 | 3 | 0.751 / 66.5 px | 5/10 / 2/5 | 4,977 MiB |
| OpenVINO `GPU` `Qwen3-VL-4B int4-ov` 720p | **0.97 s** | **0.83 s** | **3.69 s** | 7/10 | 1 | **0.984 / 3.6 px** | 6/10 / **5/5** | 1,395 MiB |
| OpenVINO `GPU` `Qwen3-VL-4B int4-ov` 1080p ★ | **0.97 s** | 3.16 s | 6.08 s | **8/10** | **0** | **0.978 / 4.5 px** | **8/10 / 5/5** | 1,422 MiB |

> `*` `llama.cpp` 另占 Vulkan0 显存约 3.46 GiB；NPU 静态编译在 2D 空间坐标注意力上存在明显精度退化且首次编译需 57.4 s，因此明确 **GPU 跑布局、NPU 跑 OCR**。默认 `layout_worker.py` 为 1080p，可通过 `KVM_LAYOUT_WIDTH=1280` 切至 720p（中位 3.69 s）。  
> 当前 4B 模型的共性边界是对被前景遮挡过半的中间层白底浮窗仍可能漏检，后续结合跨帧历史窗记忆补齐。

**门控与端到端实测**：1080p 灰度门控基准（`go test -bench=BenchmarkStable -benchmem ./internal/layout`）中，静态帧 `47.0 µs/op`、40 行终端滚屏加时钟跳动 **`357.0 µs/op`**，均为 **`0 B/op, 0 allocs/op`**。端到端离线 MCP 二次 `kvm_desktop` 缓存命中 **`0.27–0.60 ms`**，`kvm_read(window_id)` 在 NPU 上约 **`23 ms`**。原两张校准图回归（`scripts/bench_desktop.py`）与手选正文 ROI 保持逐字一致。

<a id="pwsh"></a>

## PowerShell 终端与小字分行

优先使用 [1080p30 采集](DESKTOP_PERFORMANCE.md#detail)。PP-OCR worker 在 `mode:"block"` 下优先检测经典 8×16 点阵字格，按行列笔画匹配 74 种 ASCII 字形并恢复空格缩进，中文和陌生片段交由 PP-OCR 识别；无法定位字格时回退行投影与等宽切分。

```bash
python3 -m unittest scripts.test_console_ocr
python3 scripts/bench_pwsh.py --max-cer 0.08
```

9 组等宽字体合成回归（5076 字符）中，新版分行将原文编辑距离从 13.04% 降至 **6.91%**（去空白归一化后从 8.08% 降至 **1.42%**）。在 1080p30 实采黑底 PowerShell 截图中，整区 `kvm_read` 与手选正文逐字一致（48 行）。

## 进程外工作协议 v1

### OCR Worker（[worker.go](internal/ocr/worker.go) / [ppocr_worker.py](scripts/ppocr_worker.py)）

每次经 stdin 发送一行 JSON 头加紧排列 `width × height` 字节灰度像素，stdout 返回单行 JSON 数组（最多 257 项，超时 15 s 强杀销毁管道）：

```json
{"version":1,"width":600,"height":270,"mode":"sparse"}
[{"text":"Open","bounds":[8,10,55,32],"confidence":0.94}]
```

### Layout Worker（[worker.go](internal/layout/worker.go) / [layout_worker.py](scripts/layout_worker.py)）

子进程初始化完成后必须先输出就绪握手 `{"version":1,"ready":true}`（启动超时 20 s），随后每帧经 stdin 接收 JSON 头与紧排列 `rgb24`（`width × height × 3`）或 `gray8` 字节，stdout 返回单行 JSON 对象（单次超时 45 s，Go 侧统一做边界校验与通用几何精修）：

```json
{"version":1,"width":1920,"height":1080,"format":"rgb24"}
{"windows":[{"app":"Windows PowerShell","maximized":false,"bbox":[138,139,1117,971],"z_index":0,"active":true}]}
```

## OCR 离线基准汇总

所有 OCR 回归均在 Core Ultra X7 358H（OpenVINO 2026.5.0）上以合成数据复测：

| 评测集 | 命令 | 关键结果 |
| --- | --- | --- |
| 整屏 / 局部延迟（24 号字） | `scripts/bench_vision.py --runs 5` | PP-OCRv5 热态中位：CPU 56.6/28.4 ms、GPU 17.6/8.4 ms、**NPU 28.3/12.8 ms**；无变化缓存命中 0.16–0.21 ms |
| 菜单 / 终端 / 长行（413 字） | `scripts/bench_region.py --worker ./scripts/ppocr_worker.py --max-cer 0.05` | CPU / NPU 普通与密集模式均仅错 3 字（0.7%），原 Tesseract 错 60 字 |
| 贴边代码（264 字） | `scripts/bench_region.py --code --block --worker ./scripts/ppocr_worker.py` | PP-OCRv5 CPU/NPU 错 2 字（Tesseract 双语错 10 字） |
| 低对比度注解（804 字） | `scripts/bench_region.py --contrast --block --worker ./scripts/ppocr_worker.py` | 错 2/804，24/24 保留 `@` 前缀，标识符匹配 30/30 |
| 带噪声浅色注解（1032 字） | `scripts/bench_annotations.py --max-cer 0.06` | `@` 检出由 42/64 升至 60/64，CER 由 7.8% 降至 4.8%，对照行 0 误加 |
| Java 摘要 token（23 行代码） | `scripts/bench_code.py --tokens` | `kvm_read` 162 token → `kvm_code(all)` 72 token → `methods` 42 token |
