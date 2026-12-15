# 本地屏幕识别与离线测量

[运行入口](README.md#quickstart) · [取帧与缓存](ARCHITECTURE.md#预览与取帧) · [MCP 代码阅读](MCP.md#在-ide-中阅读代码)

## 使用方式

| 入口 | 取样来源 | 选区或识别模式 |
| --- | --- | --- |
| GUI 区域 OCR | 打开时定格的彩色画面，点击「更新画面」才重新采集 | 拖选或识别全图，单栏代码可选「密集文本」 |
| MCP 实时观察 | 最新亮度图，YUYV 直接抽取 Y 分量 | `roi` 使用整帧像素。多栏先用默认模式，单栏代码可试 `mode:"block"` |
| 独立 MCP 离线图片 | `-image` 加载的 PNG 或 JPEG | 可重复比较同一张图中的区域和识别模式，输入始终关闭 |

GUI 定格先生成彩色图，再从这张图计算灰度。实时 MCP 的 YUYV 路径直接提取亮度。即使使用相同模型和坐标，画面时刻、色彩转换和亮度范围也可能导致结果不同。排查时先固定同一张离线图，再比对模型、模式和实际送入的选区。

独立 MCP 默认使用 Tesseract。`-connect` 与 GUI 区域 OCR 共用识别后端，缓存和输入授权相互隔离。默认启动时，GUI 会查找 `KVM_OCR_MODELS` 或相对于 `bin/kvm-hub` 的 `../.cache/ocr`。模型齐全时，首次识别用 `python3 -I` 运行内嵌适配器。请把依赖安装在系统或当前虚拟环境中。模型缺失时使用 Tesseract，自动选择的适配器运行失败时结果栏会标明回退。

桌面程序和独立 MCP 均接受 `-ocr-worker`。显式指定工作进程或具体的 Tesseract 语言（如 `-ocr chi_sim`）会覆盖 GUI 自动选择。显式工作进程异常时返回错误，下次观察重新启动。

PP-OCRv5 Mobile 适配器需要 Python 3、NumPy、OpenCV、OpenVINO 及所选设备驱动。Go 构建无需链接这些库。默认设备是 CPU。用 `KVM_OCR_DEVICE=NPU` 或 `GPU` 显式选择设备。模型默认位于仓库的 `.cache/ocr`，可由 `KVM_OCR_MODELS` 指向已校验模型的目录。

在[仓库根目录](README.md#build)运行以下命令。如果当前在 `cmd/`，先执行 `cd ..`。以下命令只用合成数据。测量脚本另需 ImageMagick、Noto Sans CJK 和 Tesseract。按本机情况设置 `KVM_BENCH_FONT`。

```bash
CGO_ENABLED=0 go build -o bin/ ./cmd/kvm-mcp
# 仅首次下载需要联网。可省略 --tessdata，跳过双语基线配置
python3 scripts/fetch_ocr_models.py --tessdata /usr/share/tessdata
TESSDATA_PREFIX="$PWD/.cache/ocr/tessdata" python3 scripts/bench_vision.py --runs 5
TESSDATA_PREFIX="$PWD/.cache/ocr/tessdata" python3 scripts/bench_vision.py --size 14
KVM_TEST_PPOCR=1 KVM_OCR_DEVICE=NPU go test -count=1 -v -run TestModelDelta ./internal/ocr
# fixture.png 为自行准备的离线图
KVM_OCR_DEVICE=NPU python3 scripts/mcp_smoke.py -image fixture.png -ocr-worker ./scripts/ppocr_worker.py
```

[下载脚本](scripts/fetch_ocr_models.py)固定 [RapidOCR 模型目录](https://www.modelscope.cn/models/RapidAI/RapidOCR/files) v3.10.0 的移动端 ONNX 检测、识别和字典，以及可选的 [Tesseract 英文数据](https://github.com/tesseract-ocr/tessdata_fast)。下载后以 SHA-256 校验。模型不入 Git。工作进程从本地读取模型，关闭 OpenVINO 遥测，不做在线推理。

<a id="desktop"></a>

## 桌面布局与窗口 OCR

[`kvm_desktop`](MCP.md#desktop) 按需分析工作站上的亮度图。独立的 Go 检测器利用关闭和最小化按钮、边框及滚动条推断窗口范围。视觉引擎对候选标题小区域做 OCR，按窗口读取时在同一帧复核布局并裁剪正文。相同帧复用布局，新帧重新检查几何，标题像素和位置未变时可复用标题 OCR。只保留最近一个布局及其取样，最后一个客户端断开后清空。直接按坐标读图不运行窗口检测。

PP-OCR 的模型适配器负责文本框检测和文字行推理。`TextPipeline` 在 worker 入口组合可选的 `console_ocr.read_console` 与通用处理。点阵匹配和等宽行列分割仅通过回调请求文字行识别，不依赖 OpenVINO。GUI 内嵌模块使用独立的 Python 命名空间。标题字符串不控制识别器选择。

### 离线窗口复测

以下两张本地截图用于开发和校准。分别启动两个独立的 `-image` 会话，对照按窗口读取和手选正文 `block` 读取。脚本检查窗口边界、正文一致性、重复读取缓存及部分可见窗口的正文拒绝行为，只输出统计。将环境变量指向本地图片，截图不随仓库分发。

```bash
python3 scripts/bench_desktop.py "$MAXIMIZED_PNG" --title 'Windows PowerShell' --roi 0 23 1903 1040
python3 scripts/bench_desktop.py "$OVERLAP_PNG" --title 'Windows PowerShell' --roi 139 170 1099 953
```

| 画面 | 窗口或片段数 | PowerShell 正文边界 | 文字行数 | 与手选区域比较 |
| --- | ---: | --- | ---: | --- |
| 最大化 | 1 | `[0,23,1903,1040]` | 48 | 逐字一致 |
| 浮动与遮挡 | 4 | `[139,170,1099,953]` | 42 | 逐字一致 |

两次读取均排除了任务栏和滚动条。第二张图中两个标题无法可靠提取，两个非重叠的前景窗口无法判定相互层级。输出一致仅验证区域选择及调用链，不能代替独立的字符正确率、窗口检出率或实机噪声测试。

<a id="pwsh"></a>

## PowerShell 小字与分行

优先使用 [1080p30 采集](DESKTOP_PERFORMANCE.md#detail)，在终端字体较小时适当放大字号。选取文字正文，避开标题、任务栏和滚动条。使用 PP-OCR worker 时，`block` 会先检查能否定位经典 Windows 控制台的 8×16 点阵字格。它按亮度区分笔画与背景，使用每格的行列笔画计数匹配 74 种 ASCII 字形，按格距恢复行内空格和相对缩进。中文和未匹配的连续片段交给 PP-OCR 识别。字形匹配给出的 0.95 是启发式评分。像素缩放、字体变化、抗锯齿或采集模糊都可能使匹配失效。

无法确认字格、匹配太少或陌生片段过多时，仍走通用 `block` 行投影。遇到粘行时，检查重复的行距和行间低亮度差位置。有可靠等宽列间距时，按字符格切分长行。仅当识别出的非空白 ASCII 字符数和有笔画的格数相符时按格子恢复空格。仍可能丢失缩进、混淆相近字符或切断选区边缘的文字。

2026-12-15 黑底白字全屏 PowerShell，亮度选区 `[4,44,1860,968]`，使用旧版 PP-OCR 固定识别算法，仅切换采集帧率。60 fps 的偶数列、奇数列平均亮度偏差为 3.542 和 0.460，30 fps 时为 5.543 和 5.577。按返回字符数加权的模型置信度从 84.1% 升到 90.3%。在 30 fps 同一帧用新版分行，返回框由 79 个变为 48 个。该实机样本没有人工标注，框数和置信度均不代表字符正确率。

在一张 1920×1080 黑底白字 PowerShell 截图上，离线 `kvm_read` 读取 `[0,23,1120,791]`，含空格和换行，48 行中完全符合核对稿的行数从 10 行增至 48 行。全屏读取也返回相同的 48 行。字形统计和核对稿来自同一张图，这项校准结果不能推算其他画面或采集卡的准确率。仓库不保存该截图或正文。

`test_console_ocr.py` 使用合成字形测试字格偏移、缩进、反色、陌生字符与回退。通用路径的离线回归使用 3 种等宽字体、3 档字号、9 张各 11 行的黑底白字合成图。安装 Hack、Liberation Mono、Noto Sans Mono 及前述依赖后运行。`--interpolate` 仅模拟奇数列亮度取相邻均值的情况，不能当作采集卡实测。

```bash
python3 -m unittest scripts.test_console_ocr
python3 scripts/bench_pwsh.py --max-cer 0.08
python3 scripts/bench_pwsh.py --interpolate
```

| CPU 上的 PP-OCRv5 | 原文编辑距离，含空格与换行 | NFKC 归一化并去空白后 |
| --- | ---: | ---: |
| 原分行 | 662 / 5076（13.04%） | 352 / 4356（8.08%） |
| 新分行 | 351 / 5076（6.91%） | 62 / 4356（1.42%） |

新版在 9 组中均识别出独立的数字结束标记。改善集中在原先严重粘行的样例，个别字体的空格错误有所增加。实机字号、字符渲染、文字颜色和缩放都会影响结果。

## 结构和替换后端

[设备后端](internal/backend/backend.go)的 `Frames` 提供图像，识别器仅负责将像素转换成元素。替换采集来源无需改动模型协议，替换模型也无需触碰 V4L2 或 HID。

- `internal/vision` 定义 `PerceptionProvider`，接收亮度图和识别区域，返回采集坐标下的文字、边界和置信度。`BlockProvider` 是可选的密集文本接口。区域缓存、变化合并、稳定 ID 和版本历史由 Go 维护。
- `internal/ocr` 提供 Tesseract 和通用工作进程适配器。命令入口创建提供方，GUI、MCP 和采集模块均不解析模型权重或选择加速设备。
- [PP-OCR 适配器](scripts/ppocr_worker.py)负责模型编译、归一化、水平文本框提取和 CTC 解码。固定检测输入 960×544。短行使用 320×48，长行按需编译 960×48 识别图，超长行优先在空白处切分并拼回同一文字框。密集文本模式在选区原始分辨率上按明暗差分行，适合背景均匀的单栏内容。分行失败时使用普通检测。多栏菜单或复杂界面建议使用普通模式。
- 按需识别，无任务时不持续推理。独立进程在主程序退出时关闭。它与本机用户具有相同的文件访问权限，请仅使用受信任的程序。工作进程接收请求范围内的像素，未开启截图工具时同样如此。

### 取样、缓存和资源占用

1. `Frames.Status` 读取最近的元数据。取样时带上已有的采集代次和内容版本。若画面未变且信号仍新鲜，`Sample` 仅更新时间，视觉引擎复用已有的亮度图。
2. 出现新画面时，设备侧复制出独立样本，取样后归还帧引用。单帧最多 `4096 × 2304` 个像素。当前实现按整帧取样，1080p 灰度像素约 1.98 MiB。缩小 ROI 主要减少识别、进程间传输和返回内容。
3. 视觉引擎在同一采集代次、布局、模式和 ROI 内比较灰度像素。区域外变化不一定触发重新识别。即使复用文字，新的观察仍有独立编号。GUI 定格与 MCP 各自保存观察历史。
4. 通用工作进程只接收本次识别区域内的灰度字节，可能是局部刷新带。`-allow-images` 控制 MCP 客户端能否请求 PNG，不会关闭本地 OCR 的像素输入。

重构后使用合成图在 `KVM_OCR_DEVICE=NPU` 配置下验证了 GUI 框选与模拟采集流的增量识别。以下测试需要模型和前述绘图依赖。`bench_vision.py` 默认在临时目录生成图片，下例单独调用其绘图函数，保留样本供 GUI 测试和 MCP 离线回归复用。

```bash
fixture_dir=$(mktemp -d)
PYTHONPATH=scripts python3 -B -c 'import bench_vision, sys; bench_vision.draw(sys.argv[1])' "$fixture_dir/test.png"
KVM_TEST_OCR_IMAGE="$fixture_dir/test.png" KVM_OCR_DEVICE=NPU \
  go test -count=1 -v -run '^TestRegionModel$' ./internal/gui
KVM_TEST_PPOCR=1 KVM_OCR_DEVICE=NPU \
  go test -count=1 -v -run '^TestModelDelta$' ./internal/ocr
python3 scripts/mcp_smoke.py -image "$fixture_dir/test.png" -ocr-worker ./scripts/ppocr_worker.py
```

### 自定义工作进程协议 v1

每次通过 stdin 读一行 UTF-8 JSON，再精确读取 `width × height` 字节的灰度像素，逐行紧密排列，无额外换行。一次只处理一个请求。进程可连续接收请求。

```json
{"version":1,"width":600,"height":270,"mode":"sparse"}
```

stdout 每次只写一行 JSON 数组并立即刷新。没有结果返回 `[]`。诊断写 stderr，避免记录屏幕文字和图像。`bounds` 相对输入区域，右下角不含，Go 负责恢复整帧坐标。`mode` 为 `sparse` 或 `block`。

```json
[{"text":"Open","bounds":[8,10,55,32],"confidence":0.94}]
```

单次调用最长 15 秒，受上层上下文进一步限制。响应行须小于 1 MiB，最多 257 项，保留 256 项并用第 257 项指示截断。无效框、非法置信度、超时或进程退出会丢弃当前管道，避免错配下一次响应。

## 区域小字和长行回归测试

使用 ImageMagick、Noto Sans CJK 和 Noto Sans Mono 生成深浅背景的菜单、中英混排、终端、长句和小字。两倍尺寸绘制后缩小一半，通过离线 MCP 读取，按 NFKC 归一化并去除空白，保留大小写，以编辑距离除以参考字符数。该指标不衡量缩进、空格或换行的准确性。

```bash
python3 scripts/bench_region.py --worker ./scripts/ppocr_worker.py --max-cer 0.05 -v
KVM_OCR_DEVICE=NPU python3 scripts/bench_region.py --worker ./scripts/ppocr_worker.py --block --max-cer 0.05
```

本机五组合成样例共 413 字符。原默认 Tesseract（仅 chi_sim）错 60 个，原固定宽度 PP-OCR 错 303 个，包含两行完全漏识别的长句。改动后 CPU、NPU 分别运行普通与密集模式，四次均错 3 个（0.7%）。剩余错误集中在终端小字的数字 0 和字母 e、大小写混淆。样例不包含真实采集卡画面。

### 代码与紧贴选区边缘的文字

```bash
python3 scripts/bench_region.py --code --block -v
TESSDATA_PREFIX="$PWD/.cache/ocr/tessdata" python3 scripts/bench_region.py --code --block --lang eng+chi_sim -v
KVM_OCR_DEVICE=NPU python3 scripts/bench_region.py --worker ./scripts/ppocr_worker.py --code --block --max-cer 0.05 -v
```

同一组浅色、深色合成代码包含注解、单行右花括号和紧贴边缘的 `ConfirmFlowServiceImpl`、`@Autowired`、`List<Item> id1`。总计 264 字符，统计方式同上。

| 后端 | 修改前错误数 | 修改后错误数 |
| --- | ---: | ---: |
| Tesseract chi_sim，block | 106 | 50 |
| Tesseract eng+chi_sim，block | 43 | 10 |
| PP-OCRv5 CPU，block | 4 | 2 |

Tesseract 按选区亮度中位数生成 10 像素边距，返回坐标时去掉边距。PP-OCR 密集分行保留只有一列前景像素的笔画。NPU 上普通、密集模式均为 2 处错误，两次均将 `@Override` 的大写 O 读成小写。没有对代码做猜测性替换。测试只覆盖合成输入，不能预测具体 IDE 字体、采集噪声或实际主题的识别率。

### 低对比度注解与代码摘要

```bash
python3 scripts/bench_region.py --contrast --block --worker ./scripts/ppocr_worker.py --max-cer 0.05
python3 scripts/bench_code.py
# 可选的 token 统计需要 tiktoken，首次加载 o200k_base 时需要下载分词表
KVM_OCR_DEVICE=NPU python3 scripts/bench_code.py --tokens
```

低对比度样例在深浅两种背景上混排正常亮度的类声明、较淡的注解和含 `m/n` 的标识符，每种背景各测 10、12、14 号字。原分行阈值由深色或亮色主行主导，CPU 旧版漏掉全部淡色行，错误 648/804。现在背景均匀时限制每行的分割阈值，再拉伸低对比度行的亮度范围。CPU 和 NPU 分别测得 2/804 个字符错误，保留全部 24 个 `@` 前缀。注解完整匹配 22/24，标识符完整匹配 30/30。两处错误都是 10 号字的 `@Service` 被读成 `@service`。未按词典修改代码拼写。

另一组测试通过离线 stdio MCP 读取相同的 23 行合成 Java 代码。以下是 NPU 单次调用的 `structuredContent`，按紧凑 JSON、UTF-8 和 `o200k_base` 统计，不计工具定义、协议封装和其他客户端开销。随机观察编号会影响分词。

| 工具及范围 | 字节 | token |
| --- | ---: | ---: |
| `kvm_read` 密集模式 | 528 | 162 |
| `kvm_code` 全部声明 | 275 | 72 |
| `kvm_code` 仅方法 | 135 | 42 |
| `kvm_code` 导入与字段 | 142 | 43 |

样例提取了 1 个类、2 个方法、2 个导入和 1 个字段。字段类型 `BookStore` 被识别为 `Bookstore`，计数正确仍可能有拼写错误。上述结果只覆盖合成图。跳转验证使用模拟采集流，未在生产机上重复操作。

### 带噪声的浅色注解

测试者反馈在 Windows 浅色编辑器中，浅黄色注解前缀仍可能被读成 `g`、`β` 或漏掉。实时 YUYV 观察直接读取亮度字节，现有证据不足以将错误归因于色度抽样。新的离线测试单独考察模糊和亮度噪声。

```bash
python3 scripts/bench_annotations.py --max-cer 0.06
KVM_OCR_DEVICE=NPU python3 scripts/bench_annotations.py --max-cer 0.06
```

脚本另需 Hack Regular 字体。它以 Noto Sans Mono 和 Hack 两种字体、9–12 四档字号绘制浅色代码，缩小后加入轻微高斯模糊、有限亮度范围映射和固定随机种子的噪声。通过离线 `kvm_read` 的密集模式和行中心坐标对齐 64 条注解及 24 条不带注解的对照行。完整匹配保留大小写，字符错误率统计全部行。

| 指标 | 旧版 CPU | 新版 CPU | 新版 NPU |
| --- | ---: | ---: | ---: |
| 正确读出 `@` 前缀 | 42/64 | 60/64 | 60/64 |
| 完整注解匹配 | 25/64 | 36/64 | 36/64 |
| 对照行误加 `@` | 0/24 | 0/24 | 0/24 |
| 字符错误率 | 81/1032（7.8%） | 50/1032（4.8%） | 50/1032（4.8%） |

对有噪声的低对比度行，适配器以背景亮度中位数和笔画对比度的第 99 百分位估计拉伸范围，先轻微平滑再去除噪声底。它不按词典改写注解。完整拼写仍会出现字母与数字混淆，尤其是小字号的 `@Slf4j`。这组结果不能替代 Windows ClearType 和 HDMI 采集链路的实机复测。

## 2026-12-14 离线结果（原固定宽度版本）

控制机为 Core Ultra X7 358H、Arc B390、Intel AI Boost。OpenVINO 2026.5.0，OpenCV 5.1.0。使用独立 stdio MCP 和同一张合成深色背景图，24 号字，整幅 1920×1080 有 12 个中英文标签，局部 600×270 有 4 个。单位均为毫秒。

| 后端 | 进程内首次整屏请求 | 整屏热态中位 | 局部热态中位 | 整屏无变化查询中位 |
| --- | ---: | ---: | ---: | ---: |
| Tesseract chi_sim+eng | 466.6 | 442.5 | 338.3 | 0.16 |
| PP-OCR CPU | 921.9 | 56.6 | 28.4 | 0.16 |
| PP-OCR GPU | 979.6 | 17.6 | 8.4 | 0.17 |
| PP-OCR NPU | 411.0 | 28.3 | 12.8 | 0.21 |

每组先请求一次，再做 5 次识别，左边界每次右移 1 像素以避免缓存。无变化查询用相同区域连续调用 10 次 `kvm_changes`。计时从客户端发起工具调用到拿到结构化响应，包括进程通信。首次请求包含工作进程启动、模型读取和编译，系统或驱动缓存可能已热。最初一轮 NPU 首次请求为 1098.3 ms。Tesseract 每次实际识别都会新建进程。

24 号字下各后端每次均匹配 12/12 和 4/4。改为 14 号字后，Tesseract 整屏匹配 8/12，三种 PP-OCR 设备均为 12/12，局部均为 4/4。计数依据为 Unicode NFKC、忽略空白和大小写后的完整标签相等，未统计误报。此小样例无法推算自然桌面、复杂代码、长文本或密集菜单的准确率。

动态模拟流中，仅中间一行由 Open Project 变成 Close Project。NPU 首次 OCR 386 ms，第二次只刷新 1920×112 的横带，OCR 11 ms，增量返回一项新增和一项移除。该时间不含等待轮询间隔。过程中出现过单词内部多余空白，因此 `kvm_wait_for` 提供可选空白容错。真实采集、渲染并发、持续负载功耗、峰值内存及生产机画面均未纳入本次实验。
