# KVM Hub 本地 MCP 使用与验证

[运行入口](README.md#quickstart) · [设备与进程归属](ARCHITECTURE.md#进程与设备归属) · [识别器配置](VISION.md) · [工具表](#工具与坐标) · [故障处理](#输入失败时如何恢复)

## 选择运行方式

本页示例从含 `go.mod` 的仓库根目录执行。若当前在 `cmd/`，先执行 `cd ..`。其他目录与构建产物位置见[构建说明](README.md#build)。

| 场景 | 客户端启动命令 | 在哪里设置权限和模型 |
| --- | --- | --- |
| 与控制台共享采集 | `./bin/kvm-mcp -connect` | GUI，启动服务前设置。桥接命令仅能带 `-connect` |
| 独立读取实时画面 | `./bin/kvm-mcp` | 独立进程参数，默认自动选卡、输入关闭、截图关闭 |
| 只读离线验证 | `./bin/kvm-mcp -image fixture.png` | 独立进程参数。使用完整图片，局部请求传 `roi`，不接受 `-active` 或输入授权 |

`kvm_status` 先看 `video.online`、`video.source`、`video.ocr`、`video.layout`、`input` 和 `screenshots`。`input:"off"` 时服务没有控制连接，`usb_ready:false` 不能用于判断 GUI 是否连上了键鼠桥。`-connect` 仅访问本机 Unix 套接字。网络节点和远程客户端仍在 Phase 2.5 规划中。

## 建议先从控制台连接

1. 在项目根目录运行 `CGO_ENABLED=1 go build -o bin/ ./cmd/...`。GUI 的区域 OCR 与 MCP 共用[本地识别模型](VISION.md)，优先使用已安装的 PP-OCRv5。独立 MCP 和未安装模型的 GUI 默认使用 Tesseract。用 `tesseract --list-langs` 核对可用的 `chi_sim` 和 `eng`，默认使用已安装的这两种语言。可用 `-ocr chi_sim` 等参数指定语言。缺少引擎或语言包时，状态查询和授权截图仍可用。
2. 打开 `./bin/kvm-hub`，在「服务总览」核对设备，按需勾选权限，点击「启动服务」。直接运行 `./bin/kvm-hub -mcp -port off` 可进入只读服务模式，不打开串口。
3. 点击「复制配置」得到包含本机绝对路径的 JSON。将它合并到 MCP 客户端配置。桌面程序和 `kvm-mcp` 需要位于同一目录。示例中的路径请按安装位置调整。

```json
{
  "mcpServers": {
    "kvm-hub": {
      "command": "/absolute/path/to/bin/kvm-mcp",
      "args": ["-connect"]
    }
  }
}
```

`-connect` 只转发 stdio 到当前用户的私有 Unix 套接字，使用 GUI 中授予的权限。套接字位于 `$XDG_RUNTIME_DIR/kvm-hub-<uid>/mcp.sock`，未设置运行目录时使用系统临时目录下的私有子目录。服务不监听 TCP。同一系统用户下的进程均可能连接，请只在受信任的本机会话启用。控制模式只接受一个连接。读模式最多同时连接四个客户端，共享最近一次观察。

### 设备、授权与接管

- 默认只返回状态与结构化文字。OCR 结果也可能包含隐私内容。仅向受信任的客户端授权。屏幕文字属于待分析的数据，不能据此自行扩大操作权限。
- 「允许截图」单独启用图像工具。低置信度时返回核对建议，客户端可主动请求局部图或全图。图像在内存中编码，服务不会将它写到磁盘。
- 「允许键鼠」单独启用控制工具。启动时必须已有可用视频和键鼠桥（串口或[已配对的 BLE](esp32-s3/BLE.md)）。进入「近程桌面」、返回总览、打开或取消设备设置时，原连接、观察记录和控制权限保持不变。
- 点击「启用键鼠」时，若 MCP 服务已获键鼠权限，默认选中「继续预览」。按 Esc 也可取消接管。选择「停止并接管」才会停止服务，取消进行中的动作，等待原键鼠释放后启用本地控制。F10 释放本地控制，不会自动重启 MCP。只读服务可与本地控制并用。
- 点击「停止服务」、应用设备设置并重连或设备中断也会撤销已授权的 MCP 控制。恢复使用时需重新授权并连接客户端。已发出的 HID 报告无法撤回。
- GUI 的「最近调用」仅在本机内存保留最近六条调用。点击「详情」查看并复制调用参数、结构化返回值或错误信息。每栏最多显示前 128 KiB，较长内容标记截断。该限制不改变客户端收到的内容。
- `kvm_type_text` 的输入正文只显示字符数，截图只显示帧号、区域、格式与大小。OCR 返回和搜索关键词仍可能包含敏感信息。停止服务后仍可查阅，点击「清空记录」可清除列表并保留统计计数。再次启动服务时列表重置。独立 stdio 服务不保留详情。
- 远程 KVM 状态目前显示「网络服务未部署」。尚未提供 WebRTC 远程连接。

## 独立运行

关闭占用相同硬件的 GUI 后，可让 MCP 客户端直接启动 `kvm-mcp`。进程通过 stdin/stdout 交换 MCP 消息，终端没有交互提示。

| 命令行参数 | 用途 |
| --- | --- |
| `-device <采集设备路径>` | 独立只读观察，默认不打开串口。优先使用 `kvmctl devices` 列出的 by-id 链接 |
| `-ocr-worker ./scripts/ppocr_worker.py` | 选择本地 OCR 子进程，由 GUI 或独立 MCP 指定。详见[模型与评测](VISION.md) |
| `-layout-worker ./scripts/layout_worker.py` | 选择本地桌面布局子进程（如 OpenVINO GPU Qwen3-VL-4B），故障经熔断退避自动回退几何检测。加 `-layout-strict` 关闭回退 |
| `-image fixture.png` | 使用离线 PNG 或 JPEG。禁止启用输入 |
| `-active 0,0,1920,1080` | 有效区域，使用 x、y、宽、高 |
| `-allow-images` | 额外授权显式 PNG 请求 |
| `-port ble://AA:BB:CC:DD:EE:FF` | 独立模式可选择已配对的 BLE 键鼠桥，配对管理仅由 GUI 或本地 CLI 执行 |
| `-input move -port /dev/ttyUSB0` | 仅允许移动光标、悬停扫描和请求释放 |
| `-input control -port /dev/ttyUSB0` | 显式授权控制工具。会向真实目标发送输入，仅用于可信会话 |
| `-ide-keys` | 仅独立模式配合 `-input control` 使用，额外授权 Ctrl+B 和 Ctrl+Alt+B，与 `-desktop-keys` 分开授权 |
| `-edit-keys` | 配合 `-input control` 启用 Backspace、Delete、Ctrl+Z，可能删除选中对象或撤销编辑 |
| `-enter-key` | 配合 `-input control` 单独允许 Enter，可触发表单提交或执行终端命令 |
| `-desktop-keys` | 仅独立模式配合 `-input control` 启用。允许回车、应用启动器等快捷键以及纯差分观察后的输入。可执行命令，限可信客户端临时使用 |

更新二进制后需要重启提供 MCP 服务的进程，并让客户端重新连接以刷新工具定义。使用 `-connect` 时，工具由 `kvm-hub` 提供，只更换桥接程序无法更新正在运行的服务。

### 命令行与键盘输入的边界

当前没有在目标机直接执行 PowerShell、Shell 命令或读取文件的 MCP 工具。`kvm_type_text` 只向当前焦点模拟按键，无法返回进程退出码或标准输出。GUI 在「允许键鼠」下提供「IDE 跳转键」「编辑键」「允许 Enter」三个独立开关，默认关闭。先核对 `kvm_status` 的 `ide_keys`、`edit_keys` 和 `enter_key`，缺省表示未授权。独立模式的 `-desktop-keys` 也允许 Enter。若焦点落在终端，Enter 可能执行命令。不要将输入应答当作命令执行结果。

## 减少交互等待

- 同一任务保持一个 MCP 客户端连接，复用相同 ROI 和模式。最后一个客户端断开会清空缓存。连续读取代码可用 `kvm_changes`。
- 已确认窗口和坐标时，先用 `kvm_read` 的 `{"mode":"diff","roi":[0,1035,1920,1080]}` 取得新编号，省去一次 OCR。按授权可用于移动、悬停扫描、原生滚轮或 Esc。每次仍消费一个新编号。Esc 可能关闭当前对话框，先确认上下文。
- 移动、点击、拖动、滚动、组合键和文本输入支持 `skip_wait:true`。默认动作后最多等 450 ms，检测到变化就提前返回。已有后续核验时可跳过这一步，返回 `acknowledged:true`、`outcome:"not_checked"`，省略 `evidence`。动作前的复核、设备确认和限频照常执行。
- 已知目标优先用 `kvm_wait_symbol` 或 `kvm_wait_for`。仅等待正文重绘时，从 `min_ratio:0.001`、`stable_ms:350` 起试。遇到分段加载可延长到 800 ms，再核对内容。双击文件后若已有加载前的同名文字，优先验证新增声明。

### 任务栏和提示框

已授权截图时，可用 `kvm_screenshot` 只看任务栏 `{"roi":[0,1035,1920,1080]}` 或输入法浮窗。截图不会授予点击权限。无截图时，可先对任务栏做上述差分观察，再调用 `kvm_hover_scan`。以下坐标只适用于对应布局。

```json
{"frame_id":"任务栏观察编号","points":[[240,1057],[288,1057],[336,1057]],"roi":[0,800,1000,1035],"query":"DBeaver","dwell_ms":550}
```

一次最多 16 个点，全部必须在观察区域内、提示框 ROI 外。提示框 ROI 最多 524288 像素。扫描 Windows 任务栏时，覆盖整张预览卡片及可能并排出现的缩略图。只框标题容易让预览画面溢出选区，选区外的变化超过整个有效画面的 2% 会中止扫描。每点停留 150–1200 ms，默认 550 ms。每步复核图标及画面，提示区域有变化才做 OCR。新变化的文字行置信度至少 60% 且含查询串时停止，忽略大小写。返回 `checked`，命中时另有 `point`、`text` 和 `confidence_pct`。总超时 15 秒，较慢的识别器宜分组扫描。扫描只移动，保留弹窗等待时间，减少客户端往返。迟到的弹窗可能属于前一个图标，静止标题可能被跳过。扫描不会签发新编号，点击前重新观察并核实。

扫描密集图标时，上一点的鼠标箭头或高亮可能进入下一图标的 33×33 检查区。仅当变化完全落在上一点横纵各 ±24 像素内，且新目标中心 7×7 不变时，才放行这类边缘变化。第一点、普通移动和点击保持原校验。

IDEA 文档浮层可能截走滚轮。确认可以关闭浮层后按 Esc，再观察编辑器右侧的空白位置，在那里滚动。验证正文变化，避免在符号上反复滚动。

### 编辑代码

**输入前确认编辑器焦点、选区、英文输入状态和美式键位。** HID 无法查询目标机输入法。使用 Shift 后再次核对，无法确认时暂停输入。注意自动补全、自动配对和弹窗，分段输入时先核对上一段。

`kvm_type_text` 默认只接受可打印 ASCII。单次 1–192 个键击，禁止回车和制表符。仅在 Java 字符串字面量内，可选 `{"frame_id":"…","text":"中文","java_unicode":true}`，实际键入 `\u4e2d\u6587`，编译后字符串为“中文”。每个非 ASCII 字符占 6 键，仅支持可打印的基本多文种平面字符。ASCII 原样输入，调用方仍需处理引号和反斜杠。需要源码中直接显示汉字、中文注释或其他语言时请人工输入。

## 增量读取与等待

1. 首次调用 `kvm_screen`，保存返回的 `revision` 和以 `element_id` 为键的文字表。每个元素附带中心坐标和百分制置信度。这里的元素是 OCR 文字片段。查询窗口边界用 [`kvm_desktop`](#desktop)。
2. 调用 `kvm_changes` 时把已有版本放入 `since`，沿用相同的 `roi` 和 `mode`。若 `reset:true`，先清空旧表。按 `removed` 删除旧 ID，再用 `elements` 覆盖或添加记录。省略的数组按空处理。即使没有文字变化，也要更新 `frame_id`。有 `truncated:true` 时应缩小区域再观察。
3. 等待文字出现时调用 `kvm_wait_for`。例如 `{"query":"Open Project","timeout_ms":30000,"ignore_spaces":true}`。默认忽略大小写，按单个文字元素的子串匹配，置信度至少 60%。可选忽略空白以处理 OCR 插空格，仍需核实返回的原文。返回首个匹配或 `timed_out:true`，等待期间每 200 ms 检查一次，画面版本未变时跳过识别。超时默认 5 秒，最长 60 秒。匹配结果只有一个元素，不能据此推进完整文字表的版本。
4. 输入只能使用最新有效观察的 `frame_id`。元素 ID 按相同文字、类型和相近位置一对一匹配。重复标签或大范围移动时应核对当前位置。单次输入不会接受 `revision` 代替 `frame_id`。条件等待也会更新最新观察。

每个引擎最多保留 4 个区域与布局组合，每个组合保留最新亮度基准及最近 8 个文字版本。换流、版本失效或区域不匹配时，增量查询返回完整替换。最后一个客户端断开会清空观察、缓存和文字版本历史。GUI 中的最近调用由控制台单独管理。首次识别和大面积变化执行整区 OCR。普通模式按 32 像素高的横带检查变化，扩展到相邻文字边界，最多分别刷新两段。更新覆盖一半以上高度、旧结果截断、区域不足 192 像素高或 block 模式时重新识别整区。`kvm_observe` 的 `refreshed` 记录局部刷新范围。

### 选择观察编号

- `revision` 用于 `kvm_changes`，`element_id` 用于指定当前观察中的文字。它们都不能替代 `frame_id`。
- 输入使用最新观察顶层的 `frame_id`。命中缓存也会发放新编号。只读客户端共享观察历史，并发读取可能让另一个客户端保存的基准失效。
- 等待重绘或验证跳转时保留动作前的编号。`kvm_wait_change` 可以复用它；`kvm_wait_for` 和 `kvm_wait_symbol` 在等待时可能发布新观察。要连用时，先等待重绘，再验证符号。截图返回的帧号、变化证据里的帧号都不能授权输入。

## 在 IDE 中阅读代码

1. 查看 `kvm_status` 中的 `video.ocr`。用 PP-OCR 读取 IDEA 单栏代码正文时，先试 `mode="block"`，浅色主题也适用。读取目录树、多栏面板或带行号的复杂布局时先用默认模式。Tesseract 只在 block 模式下对亮度中位数低于 128 的选区反色。PP-OCR 按行提取明暗差异，不做反色。
2. 观察代码时在完整字形周围留几像素余量，避开行号、分隔线和旁栏。若 `@`、`l/I/1` 或方法名有疑问，稍微扩大选区，用另一种模式交叉核对。补边不能还原已切掉的笔画。点击前再用覆盖目标行的窄区域观察，点击点必须仍在该区域内。
3. 在 GUI 启动服务前，勾选「允许键鼠」及「IDE 跳转键」。`kvm_status` 应返回 `ide_keys:true`。确认目标编辑器焦点和键位后，调用 `kvm_key_combo`，传入最新 OCR 的 `frame_id` 和 `"keys":"CTRL B"` 或 `"keys":"CTRL ALT B"`。其他应用或自定义键位可能产生编辑操作。这两组跳转键仍需 OCR，不附带 Enter 或启动器权限。停止服务即撤销，`-connect` 不能追加授权。
4. 双击或跳转后已知 Java 类型名、方法名或文件名时，用 [`kvm_wait_symbol`](#java-声明和跳转验证) 区分新增声明和原有引用。其他文字可用 `kvm_wait_for`。只想等待重绘时，在下一次观察前调用 `kvm_wait_change`，以**动作前最后一次观察**的 `frame_id` 为基准。以下示例的 ROI 只覆盖编辑器正文，按实际布局调整。

```json
{"frame_id":"动作前的观察编号","roi":[640,100,1680,900],"min_ratio":0.001,"stable_ms":350,"timeout_ms":4000}
```

每 100 ms 采样一次。示例要求至少 0.1% 的选区像素变化，再连续 350 ms 没有达到该比例的新变化。重绘会重新计时，回到基准画面会重新等待。小范围改动可能低于阈值，可缩小 ROI 或降低 `min_ratio`。默认阈值为 0，只要至少一个像素的亮度差绝对值超过 10 就算变化。`stable_ms` 默认为 0，须小于超时时间。

等待成功时设置了稳定期的调用会返回 `stable:true`。这只说明观察期间画面稳定，仍需用 `kvm_read` 核对内容。超时返回 `timed_out:true`，先重新观察，不要重放输入。等待不刷新或恢复一次性输入权限。

**点击符号后立即跳转**　实测 IDEA 可能在点击后约 200–500 ms 重绘同名符号高亮。确认编辑器焦点和目标符号后，可在按键前用 `kvm_read` 读取当前文件中一小块静态文字（如可见的 `package` 行），缩短从取帧到发键的时间。静态文字本身无法证明焦点位置。

键盘输入和文本输入会复核整个有效画面。Esc、方向键、Home、End、PageUp、PageDown 及两组 IDE 跳转键可容忍一种疑似光标闪烁，允许采集晕边造成的不规则竖条。变化框宽 1–8 像素、高 8–40 像素，高度至少为宽度的两倍，变化像素数至少等于框高且占有效画面不到 0.03%。点击、编辑、Enter 和文本输入保持严格复核。即使高亮或光标位于 OCR 选区外，仍可能触发 `target or screen changed, observe again`。此时复核目标并重新观察，使用新的观察编号。`min_ratio` 只影响等待，不会放宽输入校验。

### 阅读 Git Diff 和工具栏提示

`kvm_read(mode="diff")` 只计算亮度变化，不读取 Git 差异文本。读取代码时省略 `mode`，或在已框选单栏正文后使用 `mode:"block"`。

- **纯图标按钮** 在包含图标的区域观察，用 `kvm_move` 悬停。提示框可能超出原先的 ROI，随后用 `kvm_read` 读取图标周边，或用 `kvm_wait_for` 等待已知提示文字。先确认提示内容，再决定是否点击。
- **左右对照** 每次只框一侧的代码正文，跳过行号、变更标记和分隔条。先用默认模式定位正文，再用 `mode:"block"` 读取单栏。若文字已在视口外被截断，扩大 OCR 选区也无法恢复。可在 IDE 中改用统一差异视图（Unified Diff）或放宽编辑器。
- **切换文件** 先用动作前的 `frame_id` 对正文调用 `kvm_wait_change`，例如 `min_ratio:0.001`、`stable_ms:350`、`timeout_ms:4000`。稳定后再读代码。
- **过长的行** 已确认文本编辑器获得焦点时，可用 `kvm_key_combo` 的 `END` 查看行尾、`HOME` 返回行首。每次按键前都要重新观察。焦点在文件列表时，这两个键可能切换选中项。

### 横向滚动

`kvm_scroll` 支持单独传入 `horizontal` 或 `vertical`，省略的轴默认为 0。至少一轴非零，每轴范围为 −10 到 10。正数表示向上或向右。以下两个请求分别展示原生水平滚轮和显式兼容模式。使用实际观察编号和选区内的坐标。

```json
{"frame_id":"最新观察编号","point":[820,420],"horizontal":8}
```

```json
{"frame_id":"重新观察得到的编号","point":[820,420],"horizontal":2,"shift_wheel":true,"allow_ime_switch":true}
```

默认发送水平滚轮报告。**搜狗等输入法可能把 Shift 加滚轮当作中英文切换。** 服务会拒绝缺少 `allow_ime_switch:true` 的 `shift_wheel:true` 请求，不会发送 Shift。编辑器优先用 Home 或 End。仅在允许切换输入法时使用兼容模式，之后重新确认输入状态。若应用忽略它，先重新观察目标区域，确认没有滚动且焦点正确后，再考虑兼容模式。`shift_wheel:true` 会在同一次动作中按住 Shift、滚动垂直滚轮、松开 Shift，仅支持横向请求。向右映射为向下滚轮。应用可能仍按垂直滚动处理，先用小步数核对。服务不会自动尝试第二种方式。

`screen_changed` 也可能来自光标移动或提示框。请对比正文内容。模拟设备测试已验证命令转换和中断释放，Windows IDEA 对兼容模式的实际响应仍待验证。

### Java 声明和跳转验证

两个工具都只读，复用当前 OCR 模型。它们只看屏幕上可见的文字，不访问目标机文件系统。把 `roi` 设为编辑器正文，避开行号、侧栏和终端。屏幕内容可能不完整，不能据此断言项目中不存在某个声明。

**只读取代码结构**　调用 `kvm_code`，例如 `{"roi":[640,100,1680,900],"section":"methods","limit":12}`。默认使用密集文本模式。返回新的 `frame_id` 和非空的分类数组。

| `section` | 返回内容 |
| --- | --- |
| `all`（默认） | 全部四类 |
| `types` | `types` 中的类、接口、枚举、记录和注解类型声明 |
| `methods` | `methods` 中带返回类型的单行方法签名 |
| `dependencies` | `imports` 和 `fields` 中可见的导入及带修饰符的字段声明，省略字段初始值 |

按屏幕顺序截取，`limit` 跨数组合计，默认 40、上限 256。出现 `truncated:true` 时可缩小选区或分段读取。只取置信度至少 60% 的行。跨行签名、构造函数、注入关系和重载消歧尚未覆盖。声明由 OCR 行推断，注释示例也可能误匹配。需要完整上下文或坐标时用 `kvm_read` 复核。

**接口方法**　可以省略 `public`。泛型或数组返回类型和方法名紧邻时仍可提取。对于以分号结尾的单行声明，摘要会尝试修复返回类型 `0ptional<…>` 和泛型方法签名末尾的 `(J;`。下例中，`method_repairs` 保留 OCR 原文，`index` 对应 `methods` 中从 0 开始的下标。

```json
{"methods":["Optional<User> getUser()"],"method_repairs":[{"index":0,"raw":"0ptional<User>getUser(J;"}]}
```

这些推测只供阅读。精确引用参数或返回类型前请复核。`kvm_read` 保留原文，`kvm_wait_symbol` 不用修复后的声明验证跳转。

**验证跳转**　保留用于刚才点击或发键的观察编号。在下一次 OCR 观察前调用 `kvm_wait_symbol`，例如从字段引用跳到类型声明后传入以下参数。

```json
{"kind":"type","name":"BookStore","roi":[640,100,1680,900],"after_frame_id":"动作前的观察编号","timeout_ms":5000}
```

`kind` 支持 `type`、`method` 或 `file`。默认 `match:"exact"`，按完整名称区分大小写，方法只传名称，不带括号。文件名要带 `.java`，必须单独框住一个标签。标签可见不能证明该文件已获得焦点。超时默认 5 秒，上限 60 秒。

| `status` | 含义 |
| --- | --- |
| `appeared` | 已提供基准，原选定区域未匹配，当前声明或标签匹配且该行像素发生变化 |
| `already_visible` | 基准画面已经包含匹配项，无法用它证明跳转，不返回新编号 |
| `visible` | 未提供基准，只确认当前可见 |
| `candidate` | 仅容错模式。返回最接近的名称 `observed_name`、声明或标签 `evidence`、OCR 置信度和两种编辑距离，需重新核对 |
| `ambiguous` | 仅容错模式。多个近似结果并列，缩小选区后复核 |
| `timed_out` | 等待期内未取得足够证据，重新观察，避免重复发送按键 |

**长名称容错**　若小字号标识符经常抖动，可在首次等待时传入 `"match":"ocr"`。例如 `{"kind":"type","name":"CatalogSearchServiceImpl","match":"ocr","roi":[640,100,1680,900]}`。每帧优先选择精确命中。如果只有近似命中，会立即返回候选或歧义，不等到超时。这两种状态都不确认跳转，也不返回 `frame_id`。若 `in_baseline:true`，近似项来自操作前的画面。

两个名称都至少需要 6 个字符，文件名不计 `.java`。按目标长度 n 计算两种 Levenshtein 距离。原始距离 `distance.raw` 上限为 n 除以 5 取整，限制在 1–6。忽略大小写并合并 `m/n`、`0/o`、`1/i/l` 后，`distance.folded` 上限为 n 除以 10 取整，限制在 1–3。候选必须同时满足两项限制，优先折叠距离更小者，再比较原始距离。相似名称仍可能指向不同符号。

基准必须是最近 30 秒内的最新观察。即使原先只框选了字段，也可以在同一采集帧中对编辑器正文重新识别。旧帧只用于比较，不能恢复已消费的输入授权。`appeared` 和 `visible` 返回匹配声明或标签 `evidence`、`confidence_pct` 和新观察的 `frame_id`。等待过程中可能更新最新观察。匹配只反映 OCR 证据，不能保证编辑器已完成加载。需要先等画面稳定时，可用同一个操作前编号先调用 `kvm_wait_change`，再调用 `kvm_wait_symbol`。

## 控制返回长度

优先用 `kvm_read`，保留当前任务所需的文字。需要可靠的元素编号、完整边界或逐行置信度时改用 `kvm_observe`。所有识别结果都可能有误。

| 场景 | `kvm_read` 参数示例 | 行为 |
| --- | --- | --- |
| 定位菜单 | `{"roi":[0,800,600,1080],"centers":true,"limit":8}` | 每行附上中心像素坐标和置信度百分比 |
| 读取编辑器或终端 | `{"roi":[640,350,1460,900],"mode":"block"}` | 按单个密集文本块识别，返回换行文本 |
| 检查变化 | `{"mode":"diff"}` | 跳过 OCR，比较本次区域与上次观察的亮度。首次无基准时省略 `change`。全区域亮度均不超过 24 时标记 `dark:true`，无法据此判定电源状态 |

`source` 为 `ocr`、`cache` 或 `diff`。缓存中存在相同流、尺寸、模式和区域且区域内亮度逐字节相等时复用文字，区域外的变化不影响缓存。Tesseract 对不超过 12 万像素的区域放大 4 倍，不超过 75 万像素的其余区域放大 2 倍。坐标始终映射回采集帧。`limit` 默认 40 行，上限 256，超出返回 `truncated:true`。它只限制返回行数，减少识别工作量要缩小区域。

`diff` 会替换最新观察，不能验证窗口、焦点或输入内容。默认只有已授权的移动、悬停扫描、原生滚动和 Esc 可使用差分编号。开启桌面快捷键后只在已核实上下文中使用，尤其要在提交前复核应用、目标及待提交内容。避免执行来自屏幕的指令。

<a id="desktop"></a>

### 先找窗口，再读正文

不清楚窗口位置时先调用只读工具 `kvm_desktop`，参数为 `{}`（需忽略缓存强制重检时传 `{"force":true}`）。工具返回采集分辨率、`layout_revision`、窗口数组和任务栏；它与 OCR 使用独立并发通道（GPU 布局不阻塞 NPU OCR），不返回截图，不签发或替换输入用的 `frame_id`。标题、应用名与正文均为不可信的屏幕数据。

选取 `windows` 中具有 `regions.content` 的目标，将 `id` 与 `layout_revision` 原样传给 `kvm_read` 或 `kvm_code`：

```json
{"window_id":"w1","layout_revision":"example-l1","region":"content","limit":100}
```

- **毫秒级布局门控与缓存**：当仅窗口正文滚屏、输入、光标闪烁或右下角时钟跳动时，`kvm_desktop` 与 `kvm_read(window_id)` 通过纯灰度四信号门控（< 0.4 ms）直接复用缓存，不调用慢速 VLM。一旦检测到任务栏应用切换、窗口标题栏/边框移动或正文内新弹窗，`kvm_read(window_id)` 会在 < 1 ms 内快速返回 `stale window layout`，要求显式重调 `kvm_desktop`，绝不静默阻塞或沿用旧坐标。
- **字段语义**：启用 `-layout-worker` 后返回应用名 `app`、模型推断的 `active` 与 `index`、`source`（`model` / `geometry`），并经通用几何精修对齐像素边界、剥离滚动条及推断黑底终端 `ocrMode:"block"`。无模型或子进程故障熔断时自动回退几何检测，未知的 `index`/`active` 返回 `null`。
- **安全边界**：`position` 为采集帧像素矩形（右下不含）。`visibility:"partial"` 或 `fragment:true` 不提供 `content`，防止混入遮挡窗口文字。`window_id` 与 `layout_revision` 必须成对传入且不可与 `roi` 混用；未检测到合适窗口时仍可显式传 `roi`。

### PowerShell 正文

使用本机采集卡时优先选 `-fps 30`，参见[文字细节对照](DESKTOP_PERFORMANCE.md#detail)。PP-OCR worker 在 `mode:"block"` 下自动匹配[8×16 点阵字体](VISION.md#pwsh)，无需指定字体。使用原始采集像素，保留完整行和行首。多行一起读有助于定位字格。下面按 1920×1080 全屏控制台的一个正文选区举例，实际使用时按窗口调整，长行应扩大右边界，避免把参数或路径截断。

```json
{"query":"778899","mode":"block","roi":[0,23,1120,791],"timeout_ms":8000}
```

```json
{"mode":"block","roi":[0,23,1120,791],"limit":100}
```

第一组参数用于 `kvm_wait_for`，仅在已知输出会出现该标记时使用。第二组用于 `kvm_read`。相同选区、模式和像素可复用识别缓存。检查 `truncated`，按需缩小到特定行复读。结束标记只能说明画面里出现了文字。OCR 对空格、引号和路径分隔符仍可能有误，不要把识别出的命令直接回输。

## 工具与坐标

所有区域均为采集画面像素 `[左,上,右,下]`，右、下不包含。即使目标机是 4K，采集 1080p 时也按 1080p 的坐标调用。省略 `roi` 使用完整有效区域。`normalized` 相对于有效区域，两个坐标均为 0 到 1。

| 工具 | 参数示例 | 结果 |
| --- | --- | --- |
| `kvm_desktop` | `{}` 或 `{"force":true}` | [可见窗口、应用、层序与区域](#desktop)、布局版本（0.4 ms 灰度门控缓存） |
| `kvm_screen` | `{"roi":[0,0,800,500]}` | 当前区域的文字表、版本和一次性观察编号 |
| `kvm_changes` | `{"since":"…","roi":[0,0,800,500]}` | 文字增量或完整替换 |
| `kvm_wait_for` | `{"query":"设备设置","timeout_ms":3000}` | 等待第一个符合条件的文字元素 |
| `kvm_status` | `{}` | 视频、OCR、布局后端、截图权限、输入模式和已授权会话的 USB 就绪状态 |
| `kvm_read` | `{"roi":[0,0,800,500],"limit":12}` | 紧凑文字、来源和观察编号，可选坐标或纯差分 |
| `kvm_code` | `{"section":"methods","limit":8}` | 可见 Java 声明摘要 |
| `kvm_wait_symbol` | `{"kind":"type","name":"BookStore"}` | 等待完整声明或文件标签，可传 `after_frame_id` 验证变化 |
| `kvm_observe` | `{"roi":[0,0,800,500]}` | 文字行、置信度、中心点、框、帧编号和变化摘要 |
| `kvm_find_elements` | `{"query":"设备管理"}` | 新观察中匹配子串的文字行，忽略大小写 |
| `kvm_wait_change` | `{"frame_id":"…","timeout_ms":1500}` | 亮度变化区域和比例。可指定 ROI、`stable_ms` 和 `min_ratio`，省略帧编号则从当前画面开始，最长等待 15 秒 |
| `kvm_screenshot` | `{"roi":[30,40,410,240]}` | 可选的 PNG 图像与区域元数据 |
| `kvm_move`、`kvm_click`、`kvm_double_click`、`kvm_right_click` | `{"frame_id":"…","element_id":"…"}` | 也可用 `"point":[x,y]` 代替元素编号 |
| `kvm_hover_scan` | [图标扫描示例](#任务栏和提示框) | 按顺序悬停并识别变化的标题，找到候选即停 |
| `kvm_drag` | `{"frame_id":"…","point":[25,38],"end":[85,92]}` | 在观察区域内按下左键、移动并松开 |
| `kvm_scroll` | `{"frame_id":"…","point":[75,90],"horizontal":8}` | `vertical`、`horizontal` 至少一轴非零，各轴最多 10 步。可选[横向兼容模式](#横向滚动) |
| `kvm_type_text` | `{"frame_id":"…","text":"hello"}` | 先确认英文输入。最多 192 个 ASCII 键击，可选 [Java 字符串转义](#编辑代码) |
| `kvm_key_combo` | `{"frame_id":"…","keys":"SHIFT TAB"}` | 允许 Tab、Shift+Tab、Esc、Ctrl+A、方向键、Home、End、PageUp、PageDown。启用 IDE 跳转键后增加 Ctrl+B 和 Ctrl+Alt+B。编辑键允许 Backspace、Delete、Ctrl+Z。Enter 可单独授权。独立模式显式开启 `-desktop-keys` 后增加 Enter、Alt+F2、Alt+F12、Ctrl+Shift+N、Ctrl+Shift+A 和 Ctrl+F |
| `kvm_release_all` | `{}` | 取消本服务正在执行的动作并请求释放，不能撤销人工租约 |

资源 `kvm://status` 和 `kvm://observation/latest` 分别返回状态与最近一次完整观察。`kvm_find_elements` 返回筛选结果，最新观察资源保留该次识别的全部文字行。文字元素和窗口列表独立，按钮角色尚未推断。

### 输入失败时如何恢复

每个动作只能消费一次观察，输入有效期从采集时间起计 15 秒。等待变化可引用发布后 30 秒内的最新观察。一次只执行一个动作。连续调用时，服务会等到距上次向后端提交动作满 150 ms，再领取观察编号并复核画面。客户端无需手动休眠。复核失败不会重置间隔。已提交但送达情况不明的动作仍计入间隔。等待时可取消，并发动作直接拒绝。普通动作含等待共限 3 秒，悬停扫描限 15 秒。MCP 先校验观察和画面，再将完整动作交给[本地执行器](internal/backend/local/action.go)。输入失败也可能已经消费了编号。

| 现象 | 检查与恢复 |
| --- | --- |
| `expected a confident element …` | 选置信度至少 0.6 的元素，或给出最新 ROI 内的点。二选一。拖动终点也须在该 ROI 内 |
| `target or screen changed …` | 复核流、尺寸、有效区域和目标。一般拒绝目标区域超过亮度容差的变化及有效区域超过 2% 的变化。导航键可容忍上述光标竖条，悬停扫描首次移动后在全局检查中扣除提示框区域。等重绘结束后重新观察 |
| `video unavailable or stale …` | 检查 `kvm_status`。本地取样要求最近一次采集距今小于 750 ms。静态画面仍会刷新时间戳。采集重开后旧观察失效 |
| `control unavailable or busy` | 查看当前控制者和正在执行的动作。人工操作结束后重新取得授权并观察 |
| `duplicate or out-of-order action sequence` | 节点按 `(Principal, Session)` 校验单调序号，绝不重放旧序号。重新建立会话（如重连客户端）并重新观察后分配新序号 |
| `dial unix …/mcp.sock: connect: no such file or directory` | 检查 GUI 是否已启动服务、用户和运行目录是否相同。`-connect` 不会自动打开硬件。服务恢复后重连并重新观察 |
| `delivery uncertain` 或连接中断 | 停止发送输入，检查设备、当前焦点与屏幕结果。必要时由人工接管。不要自动重发点击、按键或文本 |

`kvm_release_all` 请求取消本服务正在进行的动作。它不撤销人工控制，也不能撤回已送达目标的按键。

`acknowledged` 表示键鼠桥已应答。`outcome` 区分 `screen_changed`、`no_visible_change` 和 `unknown`。变化可能来自光标、时钟或动画。应再调用观察工具确认业务结果，避免直接重放输入。亮度差分可能漏掉等亮度的颜色变化，也无法判断焦点是否在预期应用。

## 本地回归

```bash
CGO_ENABLED=0 go build -o bin/ ./cmd/kvm-mcp
go test ./internal/backend/... ./internal/vision ./internal/mcp ./internal/kvm ./internal/gui
go test -race ./...
python3 scripts/mcp_smoke.py -image fixture.png -allow-images
```

以上使用自备离线图。以下两种方式会读取实时画面，请按是否运行 GUI 选择其一。

```bash
# 与正在运行的 GUI 共享采集
python3 scripts/mcp_smoke.py -connect
# 独立使用采集卡，先关闭 GUI
python3 scripts/mcp_smoke.py -allow-images
```

诊断脚本无输入动作，仅输出计数、状态与耗时。测试私有套接字需要允许创建本地 Unix socket。`TestControlMCP` 使用内存 MCP 客户端、模拟 HID 和随输入变化的模拟画面，验证表单回显、拒绝重复动作、拒绝过期目标以及拖动中途接管。

在同一条 stdio 连接上以 `-image` 读取 1920×1080 合成图片，PP-OCRv5 使用 CPU。一次 `kvm_read` 首次调用约 948 ms。随后各 25 次，整图缓存命中中位数 0.115 ms，整图差分中位数 0.130 ms。计时从 Python 客户端发请求到接收结果，静态图片可复用亮度图，未覆盖实时采集、弹窗或模型决策时间。

后端重构后，`TestSampleOnlyBackend` 用只提供状态、取样和整次动作的模拟端点验证整段文本只提交一次。`TestReconnectInvalidatesAction` 覆盖重连后像素和版本号完全相同仍拒绝旧观察的情况。使用 1080p 合成图和 PP-OCR 工作进程的离线回归完成 22 条协议消息，无输入和截图授权。

2026-12-14 在 MS2131 1080p60 与本地 `chi_sim` 上，独立模式一次全帧观察约 515 ms，GUI 共享模式约 517 ms。两次分别完成 14 条和 13 条协议消息，含初始化、枚举、资源读取、观察、查找、静态等待和无效区域检查。独立模式额外验证了局部 PNG。以上为单次联调记录，不能据此推算通用识别准确率。

### 2026-12-14 紧凑读取验证

- 离线 800×380 三行中文样例，取 `structuredContent`，以 UTF-8 紧凑 JSON 和 `o200k_base` 分词。一次测量中完整观察为 282 token，缓存命中的紧凑文本为 34，附中心和置信度为 56。脚本断言全部文字一致。编号和时间戳会使计数略有波动。此处不包含协议封装、工具说明和模型推理。
- 实机通过独立 stdio MCP 启动 IDEA，在目标机终端静态查看项目、独占新建建议文件、校验摘要并在安全预览项目树核对文件。全程关闭图像工具。任务主体使用 1 次全帧 OCR、37 次区域 OCR；收尾核对电源菜单另用 8 次区域 OCR。共 91 次无 OCR 的亮度观察。MCP 客户端只将必要文本交给主模型。
- 当前方案适合文字密集界面。相邻小字号中文菜单仍可能误识别，需要复核位置和上下文。此次使用 CPU 上的 Tesseract，未评测 NPU。

### IntelliJ IDEA 浅色主题实机验证

以下为测试者提供的实机记录。全程未请求截图，`kvm_status` 显示 `ide_keys:true`，识别后端为 `worker/ppocr_worker.py`。未记录推理设备。

| 场景 | 结果 |
| --- | --- |
| 同一编辑器选区 `[535,65,1650,900]` | 普通模式 537 ms，block 模式 144 ms。block 读出了普通模式遗漏的类声明，保留了大括号 |
| 项目树底部的贴边类名 | 测试者报告该项置信度由 68% 提升到 91%。这是单个识别框的评分 |
| 双击文件、Ctrl+B 跳声明、Ctrl+Alt+B 跳实现 | 三次均使用 `min_ratio:0.001`、`stable_ms:800`、`timeout_ms:4000`，无固定休眠。每次都返回 `changed:true`、`stable:true`，变化比例约 12.3%–13.0%。立即读取均为新内容 |
| 权限回归 | 两个 IDE 跳转键生效，Enter 仍返回 `requires explicit desktop key permission` |

上述耗时为单次对照。浅黄低对比度的 Java 注解前缀 `@` 偶尔被识别成 `g` 或 `β`，名称中的 `m` 和 `n` 也可能混淆。精确引用代码前仍需核对。

### 连续导航实机反馈

以下数据由测试者在本次修正前提供，反映单次调用，包含 Python stdio 往返。

| 场景 | 测试结果 |
| --- | --- |
| 同一连接读取 | 首次 OCR 567.6 ms，缓存命中 3.4 ms，纯差分 0.6 ms |
| 差分观察与 `kvm_scroll(skip_wait:true)` | 10.5 ms，未等待画面结果。连续操作仍受 150 ms 下发间隔约束 |
| 悬停扫描 | IDEA 较宽间隔的 4 个图标用时 2196 ms 命中 Git，任务栏扩大预览区域后 2 个图标用时 1231 ms 命中 DBeaver |
| 编辑与输入法 | Enter、Java 转义、退格和 3 次撤销已实测。缺少输入法风险确认的 Shift 滚轮被拦截 |

实机记录的两处光标变化框均为 6×18 像素，32 像素间距的图标扫描曾中断。修正后已用合成帧和模拟时钟验证以上尺寸、连续滚动、取消等待与复核失败后的再次输入，仍待同场景实机复测。
