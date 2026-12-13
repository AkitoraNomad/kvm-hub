# KVM Hub 本地 MCP 使用与验证

## 建议先从控制台连接

1. 在项目根目录运行 `CGO_ENABLED=1 go build -o bin/ ./cmd/...`。OCR 调用本地 Tesseract。用 `tesseract --list-langs` 核对可用的 `chi_sim` 和 `eng`，默认使用已安装的这两种语言。可用 `-ocr chi_sim` 等参数指定语言。缺少引擎或语言包时，状态查询和授权截图仍可用。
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
- 「允许键鼠」单独启用控制工具。启动时必须已有可用视频和串口。点击「停止服务」、进入「近程桌面」或打开设备设置均会撤销已授权的 MCP 控制。进入桌面后点击「启用键鼠」获取本地控制，F10 退出。断线后需重新授权。已发出的 HID 报告无法撤回。
- 仪表盘展示客户端数、调用次数、耗时和结果，只保留最近六条工具记录，不记录输入正文、图像和识别文字。客户端可能另行保存工具返回值。
- 远程 KVM 状态目前显示「网络服务未部署」。尚未提供 WebRTC 远程连接。

## 独立运行

关闭占用相同硬件的 GUI 后，可让 MCP 客户端直接启动 `kvm-mcp`。进程通过 stdin/stdout 交换 MCP 消息，终端没有交互提示。

| 命令行参数 | 用途 |
| --- | --- |
| `-device /dev/video4` | 独立只读观察，默认不打开串口 |
| `-image fixture.png` | 使用离线 PNG 或 JPEG。禁止启用输入 |
| `-active 0,0,1920,1080` | 有效区域，使用 x、y、宽、高 |
| `-allow-images` | 额外授权显式 PNG 请求 |
| `-input move -port /dev/ttyUSB0` | 仅允许移动光标和请求释放 |
| `-input control -port /dev/ttyUSB0` | 显式授权控制工具。会向真实目标发送输入，仅用于可信会话 |

## 工具与坐标

所有区域均为采集画面像素 `[左,上,右,下]`，右、下不包含。即使目标机是 4K，采集 1080p 时也按 1080p 的坐标调用。省略 `roi` 使用完整有效区域。`normalized` 相对于有效区域，两个坐标均为 0 到 1。

| 工具 | 参数示例 | 结果 |
| --- | --- | --- |
| `kvm_status` | `{}` | 视频、OCR、截图权限、输入模式和已授权会话的 USB 就绪状态 |
| `kvm_observe` | `{"roi":[0,0,800,500]}` | 文字行、置信度、中心点、框、帧编号和变化摘要 |
| `kvm_find_elements` | `{"query":"设备管理"}` | 新观察中匹配子串的文字行，忽略大小写 |
| `kvm_wait_change` | `{"frame_id":"…","timeout_ms":1500}` | 亮度变化区域和比例。可指定 ROI，省略帧编号则从当前画面开始，最长等待 15 秒 |
| `kvm_screenshot` | `{"roi":[30,40,410,240]}` | 可选的 PNG 图像与区域元数据 |
| `kvm_move`、`kvm_click`、`kvm_double_click`、`kvm_right_click` | `{"frame_id":"…","element_id":"…"}` | 也可用 `"point":[x,y]` 代替元素编号 |
| `kvm_drag` | `{"frame_id":"…","point":[25,38],"end":[85,92]}` | 在观察区域内按下左键、移动并松开 |
| `kvm_scroll` | `{"frame_id":"…","point":[75,90],"vertical":-1}` | 各轴最多 10 步，可选 `horizontal` |
| `kvm_type_text` | `{"frame_id":"…","text":"hello"}` | 根据美式物理键盘输入 1 至 96 个可打印 ASCII 字符，不接受回车或制表符 |
| `kvm_key_combo` | `{"frame_id":"…","keys":"SHIFT TAB"}` | 允许 Tab、Shift+Tab、Esc、Ctrl+A、方向键、Home、End、PageUp、PageDown，其他快捷键留给人工 |
| `kvm_release_all` | `{}` | 取消本服务正在执行的动作并请求释放，不能撤销人工租约 |

资源 `kvm://status` 和 `kvm://observation/latest` 分别返回状态与最近一次完整观察。`kvm_find_elements` 返回筛选结果，最新观察资源保留该次识别的全部文字行。当前元素来自 OCR，没有推断窗口层级或按钮语义。

**动作流程**　先观察或查找，从最新返回值取 `frame_id`。每次观察产生独立编号，输入只能消费一次，有效期 15 秒，等待变化可引用最近 30 秒的观察。截图或差分返回的采集帧编号不能用于授权操作。目标需要位于观察区域内，元素置信度至少 0.6。执行前复核流代次、目标区域亮度和全局变化比例。过期、目标变化或范围不符时，应重新观察。服务一次只执行一个动作，起始间隔至少 150 ms，超时 3 秒。

`acknowledged` 表示串口命令应答。`outcome` 区分 `screen_changed`、`no_visible_change` 和 `unknown`。变化可能来自光标、时钟或动画。应再调用观察工具确认业务结果，避免直接重放输入。亮度差分可能漏掉等亮度的颜色变化，也无法判断焦点是否在预期应用。

## 本地回归

```bash
go test ./internal/vision ./internal/mcp ./internal/kvm ./internal/gui
go test -race ./...
python3 scripts/mcp_smoke.py -image fixture.png -allow-images
# 与正在运行的 GUI 共享采集
python3 scripts/mcp_smoke.py -connect
# 独立使用采集卡，先关闭 GUI
python3 scripts/mcp_smoke.py -device /dev/video4 -allow-images
```

诊断脚本无输入动作，仅输出计数、状态与耗时。测试私有套接字需要允许创建本地 Unix socket。`TestControlMCP` 使用内存 MCP 客户端、模拟 HID 和随输入变化的模拟画面，验证表单回显、拒绝重复动作、拒绝过期目标以及拖动中途接管。

2026-12-14 在 MS2131 1080p60 与本地 `chi_sim` 上，独立模式一次全帧观察约 515 ms，GUI 共享模式约 517 ms。两次分别完成 14 条和 13 条协议消息，含初始化、枚举、资源读取、观察、查找、静态等待和无效区域检查。独立模式额外验证了局部 PNG。以上为单次联调记录，不能据此推算通用识别准确率。
