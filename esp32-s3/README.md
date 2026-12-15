# ESP32-S3 串口与 BLE 双通道键鼠桥

[KVM-Hub 主程序](../README.md) · [设备与控制权](../ARCHITECTURE.md#输入与中断) · [串口命令](PROTOCOL.md) · [构建与刷写](BUILD_FLASH.md)

本目录是独立的 `s3_hid` 固件工程。KVM-Hub 的设备后端重构保留了现有串口协议。已经刷入该固件且状态正常的板子可直接使用。Go 串口驱动无需 ESP-IDF、Python 或 pyserial。Python 参考工具需要 pyserial。

控制端可接 CH340（本机 `/dev/ttyUSB0`），也可[通过串口首次配对后使用蓝牙 LE](BLE.md)。蓝牙功能需要从当前源码构建并刷写新版固件。`firmware/` 下原有串口镜像保留用于回退。目标电脑始终接 ESP32-S3 原生 USB。
同一台电脑也可以同时接两个口。原生口运行后由下载模式的串口切换成
USB HID 键盘和绝对鼠标，共用一个 HID 接口，报告 ID 分别为 1、2。
板子不会在上电时自动输入。双机连接前应确认所用开发板的 USB 供电隔离设计。

## 使用

从 KVM-Hub 仓库根目录检查串口。请先关闭占用该串口的 GUI、独立控制服务或串口监视器，按枚举结果替换端口。以下命令只查询状态。

```sh
CGO_ENABLED=0 go build -o bin/ ./cmd/kvmctl
./bin/kvmctl devices
./bin/kvmctl hid -port /dev/ttyUSB0 PING
./bin/kvmctl hid -port /dev/ttyUSB0 STATUS
```

`USB=1` 代表目标侧就绪。空闲时应看到 `BUTTONS=0 MODS=0 KEYS=0 PENDING=0`。只连接 CH340 时仍可测试串口。若只需要视频和区域 OCR，主程序可用 `-port off`。

### Python 参考工具

以下示例均在固件目录运行。从仓库根目录执行一次 `cd esp32-s3`。先运行查询，后续移动和拖动示例仅在专用测试桌面执行。

```sh
./hidctl PING
./hidctl STATUS
```

以下示例会移动目标光标，坐标范围采用 1366×768 单屏。

```sh
./hidctl --size 1366 768 MOVE 683 384
./hidctl ABS 16384 16384
```

`./hidctl` 按 [解释器选择规则](PROTOCOL.md#cli) 启动 Python。缺少 `serial` 模块时按[虚拟环境步骤](PROTOCOL.md#python-env)安装 pyserial，也可以直接
用 `python3 hidctl.py -p /dev/ttyUSB0 STATUS`，Windows 可将端口换成 COM 号。
控制端选择独立串口桥，可用 `S3_PORT` 指定默认串口。只允许一个控制进程占用端口。
使用持续连接可减少打开串口的开销，并避开某些板子开关串口时的复位。

```python
from hidctl import Bridge

with Bridge("/dev/ttyUSB0") as board:
    print(board.command("STATUS"))
    board.command("SIZE 1366 768")
    board.command("MOVE 600 350")
    board.command("DOWN LEFT")
    try:
        board.command("MOVE 650 380")
        board.hold(2.5)  # 每 0.5 秒续期
    finally:
        board.command("RELEASE")
```

## 串口协议

115200 8N1，无流控。每条指令最多 96 个 ASCII 字节，用 LF 或 CRLF 结束。
大小写不敏感。每发一条等待一行 `OK`、`OK ...` 或 `ERR ...`，再发下一条。
也可将多行命令通过标准输入交给 `./hidctl`。超时后先查询状态，避免重复点击。
`OK` 对输入指令表示主机已接收 USB 报告，应用程序实际行为由目标系统决定。

| 指令 | 语义 |
| --- | --- |
| `PING`、`STATUS` | 测试串口、查询 USB 枚举和按住状态。USB=1 为设备就绪，POS 是原始逻辑坐标，-1 表示尚未定位 |
| `SIZE w h` | 设置本次通电期间的目标坐标范围，每轴 2 到 32768。重启后需重发 |
| `MOVE x y` | 以左上角为 (0,0)，右下角为 (w-1,h-1)。越界拒绝 |
| `ABS x y` | 两轴独立取 0 到 32767，直接上报，无需 SIZE |
| `DOWN LEFT`、`UP LEFT`、`CLICK LEFT` | 按下、释放、单击。支持 LEFT RIGHT MIDDLE BACK FORWARD。首次使用前先 MOVE 或 ABS |
| `WHEEL -1`、`WHEEL 1 0` | 垂直及可选水平滚动，范围 -127 到 127，使用最近坐标 |
| `KEY CTRL C` | 暂时按下这些键并恢复之前的键盘状态。参数用空格分隔 |
| `KEYDOWN SHIFT`、`KEYUP SHIFT` | 可同时指定多个按键，支持 6 个普通键和 8 个修饰键 |
| `KEEP`、`RELEASE` | 续期、释放全部按键和鼠标按钮。无键鼠输入或 KEEP 达 2 秒时自动释放。PING 和 STATUS 不续期 |

普通按键支持 A–Z、0–9、F1–F24、方向键、ENTER、ESC、SPACE、TAB、
BACKSPACE、DELETE、HOME、END、PAGEUP、PAGEDOWN 等，以及十进制 HID
键码（例如 `#4` 对应 A 键）。修饰键为 CTRL、ALT、SHIFT、GUI，可加 L/R 前缀。
键名表示物理键。大写字母用 `KEY SHIFT A`，实际字符受目标键盘布局和输入法影响。

像素换算使用 `round(p * 32767 / (size - 1))`。设备不能读取分辨率、系统缩放或
其他鼠标的位置。按钮报告会带上最近一次指定的绝对坐标。
多屏和桌面缩放由主机映射，建议先在目标桌面验证边角及中心。

常见错误包括 USB 未就绪或传输超时（USB），缺尺寸（SIZE），缺坐标（POSITION），
超界（RANGE），非法键名或按钮（KEY、BUTTON），重复点击按住的键（HELD），
超过六键（ROLLOVER），格式错误（SYNTAX），非法字节、超长或字节间隔超过 500 ms（FRAME）。
USB 中断后，固件尝试在恢复时释放遗留按键。重新连接后重新定位。

## 编译与测试

以下示例使用原验证机上的 ESP-IDF 激活脚本。其他环境请按[工具链与工作目录](BUILD_FLASH.md#environment)调整路径。仅运行[主机端测试](BUILD_FLASH.md#test)无需开发板或 ESP-IDF。

```sh
export EIM_SKIP_REGISTRY_SYNC=1
source ~/.espressif/tools/activate_idf_v6.1.1.sh
idf.py build
gcc -std=gnu17 -Wall -Wextra -Werror -Imain main/protocol.c tests/protocol_test.c -o build/protocol_test
./build/protocol_test
python tests/serial_test.py
```

本项目面向本机 16 MB Flash 的 ESP32-S3，UART0 引脚 TX=GPIO43、RX=GPIO44。
目标和 Flash 大小已配置。写入会覆盖启动程序、分区表和应用，先保存原固件。
使用板载 CH340 烧写可执行 `idf.py -p /dev/ttyUSB0 -b 460800 flash`。
自动下载失败时按住 BOOT，点按 RESET 后松开 BOOT，再执行烧写。
本工程不写 eFuse，不需要原生 USB 兼任串口。固件运行时使用 ESP-IDF 示例默认
VID/PID，量产前需配置自己的 USB 标识。

## 实机复测

先运行 `./hidctl STATUS` 检查 USB=1。若原生 USB 尚未插入、被主机挂起或
刚刚复位，先等目标主机完成枚举。可用 `lsusb` 查看本机的 `1a86:7523` 串口桥
和 `303a:4004` HID 设备。控制程序将 DTR 和 RTS 一起置为有效，避免本板在每次
打开串口时产生复位脉冲。以第三方串口工具连接时请留意自动复位线路。

在本机 GNOME Wayland 单屏环境使用以下可选测试。需要系统 Python 的 GTK4 和
PyGObject。测试会打开全屏窗口，设置本次的 SIZE，移动光标，并按住左 Shift
等待超时释放。在窗口关闭前请勿切换应用或操作键鼠。

```sh
GTK_A11Y=none /usr/bin/python tests/desktop_test.py
```

本板 1366×768 实测命中 (18,18)、(1347,18)、(1347,749)、(18,749) 和
(683,384)，Shift 按住约 2 秒后自动释放。单击、拖动和滚轮在协议测试中
检查了报告顺序和字段，未向实际桌面发送点击或滚轮事件。

## 使用预编译固件

仓库中的 [firmware/](firmware/) 保存了本次上板的三个二进制文件、`flash_args` 和校验清单。
仅适用于上述 16 MB 开发板。使用已激活的 ESP-IDF 环境，按[预编译镜像刷写步骤](BUILD_FLASH.md#flash)确认端口。下列命令从固件目录运行，仅校验文件，不写板。

```sh
(cd firmware && sha256sum -c SHA256SUMS)
```
