# ESP32-S3 双 USB 键鼠桥 · 串口协议与使用指南

适用于本项目的 `s3_hid` 固件、[hidctl.py](hidctl.py) 和 [KVM-Hub Go 驱动](../internal/hid/)。需要从源码编译或给板子写入固件时，请看[固件构建与刷写指南](BUILD_FLASH.md)。

控制端也可选择 [BLE 接入](BLE.md)。`BT` 管理命令限串口使用，具体大小写、配对时限、会话帧格式与错误码见该指南。目标侧 USB HID 报告不变。

**先用 `PING` 测串口，再用 `STATUS` 看目标 USB。** 已知目标桌面分辨率时用 `SIZE` 和 `MOVE`，直接发送归一化坐标时用 `ABS`。所有键鼠示例都会作用于原生 USB 所接的目标电脑，操作前请把焦点切到合适的测试窗口。

[1 接线与首次运行](#connect) · [2 命令行与批量输入](#cli) · [3 串口线协议](#serial)

[4 命令速查](#commands) · [5 STATUS、持有与故障恢复](#status) · [6 绝对定位、按钮与滚轮](#pointer)

[7 键盘名称和 HID 键码](#keyboard) · [8 Python 接入](#python) · [9 错误码与定位顺序](#errors)

<a id="connect"></a>

## 1. 接线与首次运行

```text
控制电脑 ── USB 数据线 ── CH340 串口桥 ── UART0 ── ESP32-S3
                                                     │
目标电脑 ◀── USB 数据线 ── 原生 USB / OTG ◀─────────────┘
```

| 接口 | 本机观察值 | 用途 |
| --- | --- | --- |
| 板上 UART / COM 口 | CH340，`1a86:7523`，`/dev/ttyUSB0` | 控制端收发命令，也用于刷写 |
| 板上原生 USB 口 | `303a:4004`，`S3 Keyboard + Absolute Mouse` | 目标系统接收键盘和绝对鼠标输入 |
| 原生口处于本板下载模式时 | `303a:1001`，曾显示为 `/dev/ttyACM0` | 固件正常运行后该串口消失，改为 HID |

两个口可以接同一电脑。分接两台电脑前，应按具体开发板的供电设计确认两路 USB 5 V 可以同时接入。串口号可能变化，优先按设备标识及物理接口确认。只接 CH340 时也可以查询协议状态。

### 本机快速检查

下文的 `./hidctl` 和 Python 命令均在固件工程根目录执行。从 KVM-Hub 仓库根目录先运行 `cd esp32-s3`。若使用 Go 而非 Python 工具，见[仓库根目录的查询命令](README.md#使用)。同一时刻只让一个进程持有 CH340。此组命令只查询状态。

```bash
lsusb
ls -l /dev/serial/by-id/
./hidctl PING
./hidctl STATUS
```

未设置尺寸、尚未移动、USB 已就绪时，典型输出如下。

```text
OK PONG
OK USB=1 SIZE=0,0 POS=-1,-1 BUTTONS=0 MODS=0 KEYS=0 PENDING=0
```

下面的例子会移动光标。以本机 1366 × 768 单屏为例。

```bash
./hidctl --size 1366 768 MOVE 683 384
./hidctl STATUS
```

预期看到 `SIZE=1366,768 POS=16396,16405`。若只想移动到归一化范围的中间附近，可直接执行 `./hidctl ABS 16384 16384`。

<a id="python-env"></a>

### 换一台控制电脑

使用 Python 参考客户端需要 Python 3 和 pyserial。Go 驱动无需这些依赖。本项目的 Python 示例使用 Python 3.8 或更新版本。Linux 下可用独立虚拟环境。

```bash
python3 -m venv "$HOME/.venvs/kvm-hid"
. "$HOME/.venvs/kvm-hid/bin/activate"
python -m pip install pyserial==3.5
export IDF_PYTHON_ENV_PATH="$VIRTUAL_ENV"
python tests/serial_test.py     # 只使用伪终端
```

`IDF_PYTHON_ENV_PATH` 指向虚拟环境根目录。此设置只用于让 `hidctl` 选择同一个解释器。建议在单独终端运行，避免覆盖 ESP-IDF 构建环境。需要查询真实设备时，确认端口空闲后再运行以下命令。

```bash
python hidctl.py -p /dev/ttyUSB0 STATUS
```

Windows 控制端可在已装 pyserial 的 Python 环境中使用 `python hidctl.py -p COM5 STATUS`。请把 COM5 换成本机 CH340 的端口。当前实机测试环境是 Linux。

<a id="cli"></a>

## 2. 命令行与批量输入

```text
./hidctl [-p PORT] [--size WIDTH HEIGHT] [COMMAND ARG ...]
```

- `-p` 或 `--port` 优先，其次为环境变量 `S3_PORT`，最后使用 `/dev/ttyUSB0`。所有选项放在命令名之前。
- `--size` 先发送一条 `SIZE`。成功时只打印后续命令的回复。若只设置尺寸并退出，执行 `./hidctl SIZE 1366 768`。
- 不给命令时从标准输入逐行读取，忽略空白行。遇到错误打印到标准错误、以状态码 1 退出，后续行不会执行。
- [hidctl](hidctl) 是 Bash 启动脚本。它先查找 `IDF_PYTHON_ENV_PATH` 指向的解释器。该变量未设置时查找本机 EIM v6.1.1 解释器，找不到可执行文件时使用 `python3`。需要固定解释器时直接运行 `python hidctl.py`。
- 同一时刻只使用一个串口客户端。连续动作优先使用一条管道或一个 `Bridge` 实例。逐次启动进程会增加开销，某些串口工具还会触发自动复位。

**同一连接执行多条命令**。这里每一行都会获得独立回复。

```bash
./hidctl <<'END'
SIZE 1366 768
MOVE 300 200
MOVE 683 384
STATUS
END
```

**拖动示例**。先把目标桌面切换到允许拖动的区域。下列动作按顺序执行，不自动插入延时或补间轨迹。

```text
SIZE 1366 768
MOVE 300 200
DOWN LEFT
MOVE 350 230
MOVE 400 260
UP LEFT
```

在终端逐条手输时，两条命令间的停顿可能超过 2 秒。需要慢速拖动、指定按住时长或确保异常退出时释放，使用第 8 节的 Python 示例。

<a id="serial"></a>

## 3. 串口线协议

| 项目 | 约定 |
| --- | --- |
| UART | 115200 波特，8 数据位，无校验，1 停止位，无硬件流控 |
| 字符 | ASCII 可打印字符和 TAB。命令、键名、按钮名忽略大小写 |
| 分隔 | 一个或多个空格或 TAB。首尾空白允许。没有引号、转义或注释语法 |
| 行结束 | 推荐 LF，也接受 CR、CRLF。空行无回复，仅含空白的非空行返回 `ERR SYNTAX` |
| 上限 | 正文最多 96 字节，包含分隔空白，不含行终止符。最多 15 个字段，含命令名 |
| 数字 | 十进制整数。前导零仍按十进制解析。无小数、百分号或十六进制写法 |
| 坏帧 | 超长、非法字符，或非空半行停顿超过 500 ms，丢弃到下一个行结束符，再回复一次 `ERR FRAME` |
| 响应 | 每条有效非空行对应一行，以 LF 结束。形式为 `OK`、`OK ...` 或 `ERR ...` |
| 顺序 | 发一行、收一行，再发下一行。协议没有请求编号、重放保护或异步事件通知 |

字节示例中 `\n` 代表一个字节 `0x0A`，不发送反斜杠和字母 n。

```text
控制端 → PING\n
设备   → OK PONG\n
控制端 → ABS 16384 16384\n
设备   → OK\n
控制端 → ABS 32768 0\n
设备   → ERR RANGE\n
```

**确认范围。** 固件在每个需要发出的 HID 输入报告完成后才确认该动作。每份报告最多等待约 100 ms，`KEY` 或 `CLICK` 含按下和恢复两份报告。协议回复无法证明某个应用收到了字符、窗口获得了焦点或桌面光标发生了移动。配置、查询和续期可以完全不产生 HID 输入报告。

**自定义客户端。** 本板 DTR/RTS 连到自动下载电路。参考 [Bridge 初始化代码](hidctl.py)，先让两条线同时处于有效状态，再打开端口，POSIX 下关闭 HUPCL。打开后清除旧输入，发送空行和 `PING`，等到 `OK PONG` 再发送实际动作。这样可以排除复位时的 ROM 日志。不要在连接过程中单独切换一根控制线。若控制端使用其他硬件，先核对其自动复位电路。

<a id="commands"></a>

## 4. 命令速查

下表的尖括号表示必填参数，方括号表示可选部分。实际发送时省略这些语法标记。除查询外，执行成功都回复单独一行 `OK`。

| 指令 | 参数与效果 | 示例 |
| --- | --- | --- |
| `PING` | 串口握手，返回 `OK PONG` | `PING` |
| `STATUS` | 返回当前固件状态，详见第 5 节 | `STATUS` |
| `SIZE <宽> <高>` | 各 2–32768，设置后续像素坐标范围 | `SIZE 1920 1080` |
| `MOVE <x> <y>` | 像素绝对定位，需要先设置尺寸 | `MOVE 960 540` |
| `ABS <x> <y>` | 两轴分别为 0–32767，直接指定 HID 逻辑坐标 | `ABS 16384 16384` |
| `DOWN <按钮>` | 在最近位置按住指定鼠标按钮 | `DOWN LEFT` |
| `UP <按钮>` | 释放指定鼠标按钮，保留其他按钮 | `UP LEFT` |
| `CLICK <按钮>` | 按下该按钮，再恢复先前按钮状态 | `CLICK RIGHT` |
| `WHEEL <垂直> [水平]` | 各 −127 至 127，水平缺省为 0，滚动量只在本次有效 | `WHEEL -3 1` |
| `KEY <键> [键 ...]` | 将指定键加入当前按键集合，再恢复原集合 | `KEY CTRL C` |
| `KEYDOWN <键> [键 ...]` | 保持指定键按下，直到释放或超时 | `KEYDOWN SHIFT A` |
| `KEYUP <键> [键 ...]` | 只释放列出的键 | `KEYUP A SHIFT` |
| `KEEP` | 将整组按住状态的截止时间延后到当前时刻起 2 秒 | `KEEP` |
| `RELEASE` | 释放全部键盘按键、修饰键和鼠标按钮。已全释放时也可调用 | `RELEASE` |

`PING`、`STATUS`、`SIZE` 可以在目标 USB 尚未就绪时使用。其他指令要求 USB 就绪。设备启动时不会自行发送按键或移动报告。

<a id="status"></a>

## 5. STATUS、持有与故障恢复

```text
OK USB=1 SIZE=1366,768 POS=16396,16405 BUTTONS=1 MODS=2 KEYS=0 PENDING=0
```

示例中左键和左 Shift 正被按住，普通键为空。各字段按空格分隔，建议按字段名解析。

| 字段 | 含义 |
| --- | --- |
| `USB` | 1 表示 TinyUSB 就绪。0 可能是未连接、枚举中或挂起。单次报告仍可能因端点忙而失败 |
| `SIZE` | 当前设置的宽、高。初始值 `0,0`。只保存在内存中，复位后需重设 |
| `POS` | 设备记录的 X、Y 逻辑坐标。首次定位前或检测到 USB 不就绪后为 `-1,-1`。无法查询系统真实光标 |
| `BUTTONS` | 鼠标按钮的十进制位掩码。左 1、右 2、中 4、后退 8、前进 16，可相加 |
| `MODS` | 修饰键的十进制位掩码，见第 7 节。例如 3 表示左 Ctrl 和左 Shift |
| `KEYS` | 是否有普通键按住，取 0 或 1。即使按住三个普通键也只返回 1 |
| `PENDING` | 1 表示可能还有未释放的输入，固件会在 USB 可用时尝试清理。0 表示无待处理释放 |

**KVM-Hub 的控制权与固件看门狗**

[Go 会话](../internal/kvm/session.go)在控制机管理持有者。租约有效期 1.2 秒，受控长按期间约每 500 ms 发送一次 `KEEP`。人工退出、动作取消和设备中断时会停止旧租约的续期并请求释放。单条 `kvmctl hid` 或 `hidctl` 命令没有这种持续续期。`kvm_release_all` 仅取消当前 MCP 服务的动作，串口的 `RELEASE` 则作用于板子上的所有按键和按钮。

**固件计时规则**

- 普通键、修饰键和鼠标按钮共享一个约 2000 ms 的计时器。成功的键鼠输入和 `KEEP` 都会续期，包括移动、滚动以及重复的 `ABS`。
- `PING`、`STATUS`、`SIZE` 不续期。停止控制时请显式 `RELEASE`。关闭串口或退出 Python 上下文只关闭连接，板子仍供电时由超时机制兜底。
- 有未释放输入且发生 USB 传输故障时，部分报告可能已经送达。等待 `USB=1`，检查 `PENDING`，需要时执行 `RELEASE`。确认 `BUTTONS=0 MODS=0 KEYS=0 PENDING=0` 后再继续。
- USB 恢复后先重新定位再点按。仅 USB 重连且 MCU 未复位时，已设置的尺寸通常仍在。可查询后按需重设。

<a id="pointer"></a>

## 6. 绝对定位、按钮与滚轮

### 像素和逻辑坐标

KVM-Hub 的桌面和 MCP 先将采集帧的有效区域映射到 0–32767，再发送 `ABS`。`SIZE=0,0` 不影响该路径。`-active` 使用 `x,y,width,height`，MCP 的 `roi` 使用 `[左,上,右,下]`，右、下边界不包含。原生桌面为 4K 而采集为 1080p 时，MCP 坐标仍取自 1080p 画面。

原点为左上角，X 向右，Y 向下。对宽 W、高 H 的单屏，`MOVE` 要求 `0 ≤ x < W` 且 `0 ≤ y < H`。越界整条拒绝，不会截断到边缘。固件使用以下等价的整数换算。

```python
def hid_axis(pixel, size):
    if not (2 <= size <= 32768 and 0 <= pixel < size):
        raise ValueError("coordinate out of range")
    return (pixel * 32767 + (size - 1) // 2) // (size - 1)
```

| 设置 | 像素请求 | 等效逻辑坐标 |
| --- | --- | --- |
| `SIZE 1920 1080` | `MOVE 0 0` | `ABS 0 0` |
| `SIZE 1920 1080` | `MOVE 960 540` | `ABS 16392 16399` |
| `SIZE 1920 1080` | `MOVE 1919 1079` | `ABS 32767 32767` |
| `SIZE 1366 768` | `MOVE 683 384` | `ABS 16396 16405` |

`SIZE` 不移动指针，也不重算已有的 `POS`。它不会改变目标主机的分辨率。缩放、旋转及多屏映射取决于目标系统。使用截图坐标时，先确认截图和目标桌面用的是同一坐标系。命令里没有显示器编号。

### 为什么重复 ABS 返回 OK，光标却没有回来

固件为按钮和拖动记录最近坐标，每次有效的 `ABS` 或 `MOVE` 仍会调用发送函数。实板重复发送 10 次 `ABS 2 2`，10 次均回复 `OK`，本机原生 USB 设备的请求计数从 78 逐次增加到 88。对照的 `PING` 和 `STATUS` 未改变该计数。这个计数反映传输活动，不记录屏幕落点。

[Linux 输入子系统](https://docs.kernel.org/input/event-codes.html)会保存各输入设备的轴状态，[绝对轴处理代码](https://github.com/torvalds/linux/blob/master/drivers/input/input.c#L145-L184)会忽略与旧值相同的轴值。触摸板能改变桌面光标，但不会改写这块板子的轴状态。因此用触摸板移开光标，再发相同的 `ABS`，桌面可能没有新移动事件。

排查时先确认没有按住鼠标按钮，再依次发送两个**不同且相距明显**的位置，最后回到目标点。例如在空白测试窗口内发送 `ABS 16000 16000`、`ABS 17000 17000`、`ABS 16000 16000`。这会产生真实的中间移动，拖动时不要这样测试。当前固件不会自动插入偏移。

### 鼠标按钮和滚轮

串口 `WHEEL` 的第一个参数始终是垂直量。纯水平滚动需要显式传入 0，例如 `WHEEL 0 8`。上层 [MCP 横向滚动](../MCP.md#横向滚动)允许省略 `vertical`，由 Go 后端补零。可选的 Shift 加滚轮模式使用现有键盘和垂直滚轮命令，无需更新固件。该组合可能切换输入法，MCP 调用需显式传入 `allow_ime_switch:true`。

| 名称 | 功能 | 位值 |
| --- | --- | --- |
| `LEFT` | 左键 | 1 |
| `RIGHT` | 右键 | 2 |
| `MIDDLE` | 中键 | 4 |
| `BACK` | 后退 | 8 |
| `FORWARD` | 前进 | 16 |

首次使用 `DOWN`、`UP`、`CLICK` 或 `WHEEL` 前，先执行 `MOVE` 或 `ABS`。这些报告都带有板子最近记录的坐标。其他鼠标移动后，点击前应确认目标位置。移动会保留已按下的按钮。滚轮使用相对增量，垂直正值通常向上，水平正值通常向右，系统的自然滚动设置可能改变显示方向。

<a id="keyboard"></a>

## 7. 键盘名称和 HID 键码

键名表示键盘上的物理键位。每条 `KEY` 是一次同时按下的组合键。要依次输入 A 键和 B 键，分两行发 `KEY A`、`KEY B`。输入大写字母可用 `KEY SHIFT A`，实际字符受键盘布局、大小写锁定和输入法影响。

| 类别 | 可用名称 |
| --- | --- |
| 字母、数字、功能键 | `A`–`Z`、`0`–`9`、`F1`–`F24` |
| 编辑 | `ENTER ESC BACKSPACE TAB SPACE INSERT DELETE` |
| 导航 | `HOME END PAGEUP PAGEDOWN LEFT RIGHT UP DOWN` |
| 其他 | `CAPSLOCK PRINTSCREEN SCROLLLOCK PAUSE NUMLOCK` |
| 标点 | 减号、等号、左右方括号、反斜杠、分号、单引号、反引号、逗号、句点、斜杠。均使用对应的单个 ASCII 字符 |
| 数值键码 | `#4`–`#231`，十进制 HID Keyboard/Keypad Usage ID。数值范围内的保留码也可能被主机忽略 |

| 修饰键 | 左侧名称与位值 | 右侧名称与位值 |
| --- | --- | --- |
| Ctrl | `CTRL` / `LCTRL` = 1 | `RCTRL` = 16 |
| Shift | `SHIFT` / `LSHIFT` = 2 | `RSHIFT` = 32 |
| Alt | `ALT` / `LALT` = 4 | `RALT` = 64 |
| 系统键 | `GUI` / `WIN` / `LGUI` = 8 | `RGUI` = 128 |

- `KEY 4` 发数字 4 键，`KEY #4` 发 A 键。Bash 中请写 `./hidctl KEY '#4'`，防止井号被解释成注释。协议本身不传引号。
- 每份报告最多包含 6 个不同普通键及 8 个修饰键。键码 224–231 映射到修饰位。多键请求先整体校验，键名或容量错误不会先按下一部分。
- `KEYDOWN CTRL` 后执行 `KEY C` 会保留 Ctrl，最后用 `KEYUP CTRL` 释放。直接执行 `KEY CTRL C` 会一次性完成整组动作。
- `KEYDOWN` 已按住的键通常仍保持按下。对已按住的键再执行 `KEY`，或对已按住的按钮执行 `CLICK`，会返回 `ERR HELD`。组合键用空格分隔，不能写成 `CTRL+C`。

<a id="python"></a>

## 8. Python 接入

把脚本放在 [hidctl.py](hidctl.py) 同目录，使用安装了 pyserial 的解释器。示例会实际拖动，请先打开可供测试的空白区域。

```python
from hidctl import Bridge

with Bridge("/dev/ttyUSB0", timeout=1.0) as board:
    status = board.command("STATUS")
    fields = dict(item.split("=", 1) for item in status.split()[1:])
    if fields["USB"] != "1" or fields["PENDING"] != "0":
        raise RuntimeError(status)
    board.command("SIZE 1366 768")
    board.command("MOVE 300 200")
    try:
        board.command("DOWN LEFT")
        board.command("MOVE 350 230")
        board.hold(2.5)
        board.command("MOVE 400 260")
    finally:
        if board.uart.is_open:
            board.command("RELEASE")
```

| 接口 | 约定 |
| --- | --- |
| `Bridge(port, timeout=1.0)` | 打开端口并握手。初始化在约 3 秒内重试 PING。POSIX 下请求独占端口 |
| `command(line)` | 参数不含换行。返回完整成功行，如 `OK PONG`。同一实例串行使用 |
| `hold(seconds)` | 通过阻塞等待和每约 0.5 秒发送 KEEP 来保持已有按住状态。它不会发起按键，也不会在结束时释放 |
| `close()` 或退出 `with` | 关闭串口。需立即释放时，在关闭前调用 `command("RELEASE")` |

设备回复 `ERR` 时抛出 `RuntimeError`，本地格式错误抛出 `ValueError` 或其子类。串口异常或响应超时可能关闭连接。超时意味着执行结果未知。重新打开后先查状态，再决定如何恢复。不要盲目重试单击、按键或滚轮。

<a id="errors"></a>

## 9. 错误码与定位顺序

| 回复或现象 | 原因与处理 |
| --- | --- |
| `ERR FRAME` | 检查 96 字节上限、字符集、字节间隔和终止符。发送 LF 清掉残帧，重新 PING |
| `ERR SYNTAX` | 未知命令、字段数不符、纯空白行，或字段超过 15 个。检查是否误发注释 |
| `ERR RANGE` | 数字格式、尺寸、坐标或滚轮值不合法。注意像素最大值为尺寸减一 |
| `ERR SIZE` | 尚未设置像素范围。发送 SIZE，或改用 ABS |
| `ERR POSITION` | 鼠标尚未定位，或 USB 曾中断。先 MOVE / ABS |
| `ERR BUTTON` | 鼠标按钮名无效。使用 LEFT、RIGHT、MIDDLE、BACK 或 FORWARD |
| `ERR KEY` | 键名或数值键码无效，检查第 7 节 |
| `ERR HELD` | 单击对象已按住、组合中重复指定同一键或别名。先释放或删除重复参数 |
| `ERR ROLLOVER` | 当前普通键加请求的新键超过 6 个。先释放部分普通键 |
| `ERR USB` | USB 未就绪、端点忙、报告失败/超时或存在待释放状态。检查原生口及 STATUS，按第 5 节恢复 |
| `No PONG` 或串口被占用 | 核对 CH340、115200 8N1、端口权限和固件运行模式。关闭监视器及其他控制进程 |
| PING 成功但无输入 | 查 USB=1、目标机焦点、当前尺寸、POS 和 PENDING。重复定位见第 6 节 |
| 每次启动工具 SIZE 都归零 | 排查板子重启、供电或 DTR/RTS 复位。采用长连接并在启动时重设尺寸 |

**实测边界。** 本机 GNOME Wayland 单屏 1366 × 768 的四个近角点和中心点均命中目标像素，左 Shift 超时约 2 秒释放。点击、滚轮和拖动经过协议层测试，未在用户桌面实际点按。其他主机、多屏和缩放配置应单独验收。
