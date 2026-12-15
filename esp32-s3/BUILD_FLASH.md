# ESP32-S3 双 USB 键鼠桥 · 固件源码构建与刷写指南

**双通道版本**　[BLE 配对与使用](BLE.md)需要从当前源码构建，并使用第 6 节路径 A。路径 B 的预编译镜像是原串口版。旧 `sdkconfig` 可能禁用了蓝牙，请先备份移走，再以新版 `sdkconfig.defaults` 生成。

适用于项目 `s3_hid`、ESP-IDF v6.1.1、本机 16 MB Flash 双 USB 开发板。命令使用 Linux 和 Bash。串口控制、按键名称及坐标换算见[协议与使用指南](PROTOCOL.md)。

KVM-Hub 的 Go 后端和本地 OCR 更新不要求重刷已兼容的 `s3_hid` 固件。仅使用 [Go 诊断工具](README.md#使用) 时可以跳过 ESP-IDF 安装。本文的固件工程根目录为仓库中的 `esp32-s3/`。

| 目标 | 从哪里开始 | 是否写板 |
| --- | --- | --- |
| 直接使用已装好的板子 | 第 7 节，先查询 PING 和 STATUS | 否 |
| 检查或修改源码，生成自己的固件 | 第 1–4 节 | 否 |
| 将当前源码构建结果写入板子 | 第 5 节及第 6 节的路径 A | 是 |
| 恢复到这次发布的版本 | 第 5 节及第 6 节的路径 B | 是 |
| 自动下载失败、启动异常 | 第 8 节 | 视所选操作而定 |

**刷写前确认串口对应的物理板。** 完整刷写会覆盖引导程序、分区表和应用占用的 Flash 区域。若需保留旧程序或数据，请先按自己的保留策略处理。此发布包不含这块板子刷入键鼠固件之前的内容。常规构建和更新不需要全片擦除或写 eFuse。

[1 确认硬件和工具版本](#hardware) · [2 准备工程和工具链](#environment) · [3 从源码构建](#build)

[4 上板前测试](#test) · [5 确认下载口](#port) · [6 刷写固件](#flash)

[7 刷写后验收](#verify) · [8 故障恢复](#troubleshoot) · [9 源码维护检查表](#source)

<a id="hardware"></a>

## 1. 确认硬件和工具版本

### 已验证硬件

| 项目 | 本项目的实际配置 |
| --- | --- |
| MCU | ESP32-S3，实测芯片 ID 9，修订版 v0.2 |
| 外部存储 | 16 MB Quad Flash，烧写参数 DIO、80 MHz。本板另有 8 MB PSRAM，协议不依赖 PSRAM |
| 命令与下载口 | 开发板 CH340，`1a86:7523`，本机 `/dev/ttyUSB0`，UART0 TX 为 GPIO43、RX 为 GPIO44 |
| 目标 USB | 原生 USB-OTG，D− 为 GPIO19，D+ 为 GPIO20。运行时枚举为 `303a:4004` |
| 工作波特率 | 串口协议为 115200 8N1。本文刷写时使用 460800，写完后回到 115200 |
| 目标系统 | 实测 Linux GNOME Wayland 单屏 1366 × 768。编译和串口刷写本身无需图形桌面 |

板载 CH340 与 ESP32-S3 的原生 USB 独立。原生口在 ROM 下载模式下曾枚举为 `303a:1001`，启动应用后改成 HID。**本指南始终使用独立 CH340 刷写**，可在固件已经占用原生 USB 时继续使用。

其他型号需核对 Flash 容量、板上串口桥连接和原生 USB 引脚。分接两台电脑时先核实板上两路 USB 的供电与防反灌设计。乐鑫的 [ESP32-S3 USB 设备说明](https://docs.espressif.com/projects/esp-idf/en/v6.0/esp32s3/api-reference/peripherals/usb_device.html)解释了原生 USB 外设与内部 PHY 的关系。

### 版本基线

| 工具或组件 | 已验证版本 | 说明 |
| --- | --- | --- |
| EIM | 0.23.4 | 本机可执行文件为 `~/eim` |
| ESP-IDF | v6.1.1 | 安装目录为 `~/.espressif/v6.1.1/esp-idf` |
| Xtensa GCC | 15.2.0 | `xtensa-esp32s3-elf-gcc` |
| esptool / pyserial | 5.7.0 / 3.5 | 来自 EIM 的 Python 虚拟环境 |
| esp_tinyusb | 2.4.0 | [main/idf_component.yml](main/idf_component.yml) 声明的兼容范围为 `^2.0.1~1` |
| TinyUSB | 0.21.0~6 | 由 esp_tinyusb 引入，版本及组件哈希记录在 [dependencies.lock](dependencies.lock) |

构建优先保留随源码发布的锁文件。换用其他 SDK 或重新解析依赖后，请重新验收 HID 描述符、USB 枚举、按键释放和绝对坐标。

<a id="environment"></a>

## 2. 准备工程和工具链

### 2.1 选择工作目录

从 KVM-Hub 仓库根目录进入固件工程。若单独解压了固件包，直接进入含 `CMakeLists.txt` 和 `main/` 的目录，跳过第一行。仓库的 `firmware/` 保存已校验的预编译镜像，本地重新构建的产物位于 `build/`。

```bash
cd esp32-s3
pwd
ls CMakeLists.txt sdkconfig.defaults dependencies.lock main/main.c
```

| 路径 | 维护职责 |
| --- | --- |
| [CMakeLists.txt](CMakeLists.txt) | 固定目标 `esp32s3`、启用最小构建、设置项目名 `s3_hid` |
| [main/CMakeLists.txt](main/CMakeLists.txt) | 注册 C 源码和 UART、计时器、硬件支持依赖 |
| [main/main.c](main/main.c) | UART 字节接收和分帧、USB 描述符、TinyUSB 回调、传输完成通知、主循环 |
| [main/radio.c](main/radio.c) | NimBLE GATT、串口配对管理、认证、绑定存储和请求队列 |
| [main/route.c](main/route.c) | 双通道仲裁、会话序号、断连释放 |
| [main/protocol.h](main/protocol.h) | 行长度、持有超时、输入状态及发送回调接口 |
| [main/protocol.c](main/protocol.c) | 命令解析、键位映射、坐标换算、状态转移、超时释放与错误恢复 |
| [sdkconfig.defaults](sdkconfig.defaults) | 本项目初始 Kconfig 选项 |
| `sdkconfig`、`managed_components/`、`build/` | 本机配置、组件管理器下载的依赖及构建产物。通常都可重新生成 |
| [tests/](tests/) | 协议单元测试、虚拟串口测试、可选桌面实测 |

### 2.2 本机已安装，直接激活

每开一个新终端执行一次。激活只影响当前终端。下面的环境变量禁止激活时在后台同步整个组件注册表，首次构建仍可能联网获取项目依赖。

```bash
export EIM_SKIP_REGISTRY_SYNC=1
source "$HOME/.espressif/tools/activate_idf_v6.1.1.sh"
idf.py --version
xtensa-esp32s3-elf-gcc -dumpfullversion
python -m esptool version
python -c 'import serial; print(serial.__version__)'
```

依次应能看到 `ESP-IDF v6.1.1`、`15.2.0`、`5.7.0` 和 `3.5`。也可以运行 `~/eim list` 检查已安装版本，使用 `~/eim shell v6.1.1` 开启独立子 shell。若 EIM 安装在 PATH 中，将 `~/eim` 换成 `eim`。

### 2.3 新机器安装

1. 按[乐鑫 EIM 命令行安装指南](https://docs.espressif.com/projects/idf-im-ui/en/latest/cli_installation.html)取得适用于本机架构的 EIM CLI。下例假定二进制位于 `~/eim`。
2. 准备 Git、Python 3、pip、venv、CMake、Ninja、主机 GCC 等工具。本机 Arch Linux 上，EIM 还检查 wget、flex、bison、gperf、ccache、dfu-util、libusb、libffi 和 OpenSSL。按系统发行版安装缺项。
3. 确保主目录和临时目录有足够空间。本机部分工具的解压中间文件超过 2.5 GiB。若 `/tmp` 是小容量内存盘，使用磁盘上的临时目录。
4. 固定 SDK 版本和目标，避免交互界面默认选择测试版。选项见 [EIM CLI 参数说明](https://docs.espressif.com/projects/idf-im-ui/en/latest/cli_commands.html)。

```bash
mkdir -p "$HOME/.espressif/tmp"
export TMPDIR="$HOME/.espressif/tmp"
df -h "$HOME" "$TMPDIR"
~/eim --version
~/eim install -i v6.1.1 -t esp32s3
~/eim list
```

完成后使用安装器打印的激活脚本，再执行 2.2 节的版本检查。若只需要写入现成的发布包，可仅准备兼容的 Python 和 esptool，见 6.2 节。

### 2.4 本机碰到的安装问题

| 症状 | 处理 |
| --- | --- |
| EIM 报缺少 libusb、libffi | 用 `pkg-config --modversion libusb-1.0 libffi` 检查库，同时核对头文件和其他工具。本机实际编译链接成功，只有检测误报时才使用 `--skip-prerequisites-check true` |
| Python 的本地 SSL/HTTPS 自检失败 | 让回环地址绕过代理，保持外部 HTTPS 证书验证。下例只影响当前终端，并保留已有排除项 |
| 下载源超时或 Git 克隆中断 | 先检查网络和代理。不要在含有个人修改的非空目录重复克隆。可以使用下方的官方完整源码包 |
| 下载完成但解压失败 | 检查 `df -h "$HOME" /tmp`，必要时按 2.3 节设置 `TMPDIR` 后重试 |
| OpenOCD 的 udev 规则无法写入 | 本机系统目录只读。这项规则涉及 JTAG 调试。CH340 串口刷写和本项目编译已正常通过 |

```bash
export NO_PROXY="localhost,127.0.0.1,::1${NO_PROXY:+,$NO_PROXY}"
export no_proxy="localhost,127.0.0.1,::1${no_proxy:+,$no_proxy}"
```

Git 网络不稳定时，可从 [ESP-IDF v6.1.1 正式发布页](https://github.com/espressif/esp-idf/releases/tag/v6.1.1)下载资产 `esp-idf-v6.1.1.zip`。该文件包含 Git 元数据和子模块。GitHub 自动生成的 Source code 压缩包可能缺子模块。在下载目录校验本次使用的官方资产。

```bash
echo '07572e75dd4ea96aea493af1614f3314ea90c5e205259b485d2c809e8d45986d  esp-idf-v6.1.1.zip' | sha256sum -c -
```

校验通过后，将其解压出的 SDK 根目录放在预定位置。以下恢复命令假定 EIM 已登记该路径，且路径下可见 `tools/idf.py`。仅在安装不完整时使用，健康的环境无需修复。

```bash
SDK="$HOME/.espressif/v6.1.1/esp-idf"
test -f "$SDK/tools/idf.py" && git -C "$SDK" describe --tags --exact-match
git -C "$SDK" submodule status --recursive
~/eim fix -p "$SDK" -t esp32s3 --mirror https://dl.espressif.com/github_assets
```

<a id="build"></a>

## 3. 从源码构建

以下操作不会写入开发板。回到固件工程根目录，确保已激活 ESP-IDF。

```bash
idf.py build
cat build/flash_args
python -m esptool --chip esp32s3 image-info build/s3_hid.bin
python "$IDF_PATH/components/partition_table/gen_esp32part.py" build/partition_table/partition-table.bin
```

首次构建会解析锁文件、下载组件、生成配置、编译引导程序和应用。以 `Project build complete` 为成功标志。镜像检查应显示 `Chip ID: 9 (ESP32-S3)`、`Flash size: 16MB`、项目名 `s3_hid` 和有效的校验和及验证哈希。缺少 Git 仓库时可能提示无法用 `git describe` 推导工程版本，检查最终退出状态即可。

**配置优先级。** 项目根 CMake 已固定目标，不用另行执行 `set-target`。首次生成 `sdkconfig` 时应用 [sdkconfig.defaults](sdkconfig.defaults)。已有的 `sdkconfig` 可能保留旧值。若改过配置，用 `idf.py menuconfig` 核对后再构建。想复现出厂配置时，建议在新目录重新解压源码构建，保留原目录的个人设置。命令说明见 [ESP-IDF v6.1.1 的 idf.py 文档](https://docs.espressif.com/projects/esp-idf/en/v6.1.1/esp32s3/api-guides/tools/idf-py.html)。

| 配置 | 发布值与原因 |
| --- | --- |
| `CONFIG_ESPTOOLPY_FLASHSIZE_16MB` | 启用。镜像针对这块 16 MB 板 |
| `CONFIG_BT_ENABLED`、`CONFIG_BT_NIMBLE_ENABLED` | 双通道固件启用 NimBLE 外设模式，单连接、单绑定、NVS 持久化 |
| `CONFIG_TINYUSB_HID_COUNT` | 1。键盘和鼠标共用 HID 接口，通过报告 ID 区分 |
| `CONFIG_ESP_CONSOLE_NONE`、`CONFIG_ESP_CONSOLE_SECONDARY_NONE` | 启用，避免控制台占用协议端口或混入运行日志 |
| `CONFIG_BOOTLOADER_LOG_LEVEL_NONE` | 启用，减少引导日志。ROM 复位信息仍可能出现 |
| `CONFIG_FREERTOS_HZ` | 1000。任务时钟频率不代表每秒能完成 1000 条串口动作 |
| `CONFIG_ESP_MAIN_TASK_STACK_SIZE` | 6144 字节 |

### 构建产物及偏移

下表是 `firmware/` 原串口发布包的大小。双通道版本使用相同分区布局。刷写新构建时，以同一次构建生成的 `build/flash_args` 为准。镜像大小随代码及配置变化。

| 文件，相对于 build 或发布包 firmware 目录 | 起始偏移 | 本次字节数 |
| --- | --- | ---: |
| `bootloader/bootloader.bin` | `0x0000` | 13,952 |
| `partition_table/partition-table.bin` | `0x8000` | 3,072 |
| `s3_hid.bin` | `0x10000` | 217,296 |

分区表含 `nvs`（0x9000，24 KiB）、`phy_init`（0xF000，4 KiB）和 `factory`（0x10000，1 MiB）。应用分区容量为 1 MiB，即使 Flash 总容量有 16 MB，也要检查应用是否装得下。当前为单应用布局，未配置 OTA 双分区。保留本次构建的 `build/s3_hid.elf` 和 `build/s3_hid.map` 供调试。

<a id="test"></a>

## 4. 上板前测试

从固件工程根目录运行。主机 GCC 测试使用内存中的报告记录，Python 测试使用 POSIX 伪终端。两者均无需连接开发板。串口测试会通过 `./hidctl` 启动子进程，需确保该解释器安装了 pyserial。缺少依赖时按[虚拟环境步骤](PROTOCOL.md#python-env)设置 `IDF_PYTHON_ENV_PATH`。

```bash
mkdir -p build
gcc -std=gnu17 -Wall -Wextra -Werror -Imain main/protocol.c tests/protocol_test.c -o build/protocol_test
./build/protocol_test
gcc -std=gnu17 -Wall -Wextra -Werror -Imain main/protocol.c main/route.c tests/route_test.c -o build/route_test
./build/route_test
python3 tests/serial_test.py
```

预期输出如下。

```text
PASS protocol, coordinates, drag, chords, timeout, USB recovery
route tests passed
PASS serial handshake, batch, error handling, frame validation
```

[协议测试](tests/protocol_test.c)覆盖坐标、按钮、修饰键、六键限制、超时和 USB 失败后的清理。[串口测试](tests/serial_test.py)使用 POSIX 伪终端，检查握手、批处理、错误处理及单行限制。如果解压工具丢失脚本权限，先执行 `chmod +x hidctl`。

<a id="port"></a>

## 5. 确认下载口

连接 CH340 数据口，关闭占用它的 `hidctl`、串口助手、IDE 监视器、`kvm-hub` 或独立控制模式的 `kvm-mcp`。GUI 中停止 MCP 服务后，桌面进程仍可能持有串口。刷写只需 CH340，验证 HID 时再确认原生口也接上了数据线。

```bash
lsusb
ls -l /dev/serial/by-id/
PORT=/dev/ttyUSB0
ls -l "$PORT"
fuser -v "$PORT"
```

`fuser` 在无占用时可能无输出并返回非零状态。端口名不固定，实际端口若为 `/dev/ttyUSB1`，重新设置 `PORT`。也可使用已核对的 `/dev/serial/by-id/...` 路径。Linux 用户需要对该端口有读写权限。不要把原生 HID 口选作下载串口。

如果换板或不确定容量，可先执行以下识别命令。它会让设备进入下载模式并可能复位，执行时正常键鼠服务会中断。

```bash
python -m esptool --chip esp32s3 --port "$PORT" flash-id
```

本板返回 `ESP32-S3` 和 `Detected flash size: 16MB`。若芯片、容量、Flash 接线或启动安全配置与本板不同，先核对目标板的构建及刷写要求。本文按未启用安全启动和 Flash 加密的本板编写。

<a id="flash"></a>

## 6. 刷写固件

选择下面一条路径。**两条路径都会写入板子，不需要依次执行。** 写入期间保持供电和连接稳定。刷写前确认终端中已设置第 5 节的 `PORT`。

### 6.1 路径 A · 从源码刷写

适用于本地开发和重新构建。先在项目根目录激活第 2 节的 ESP-IDF 环境，再运行以下命令。

```bash
PORT=/dev/ttyUSB0
idf.py -p "$PORT" -b 460800 flash
```

`flash` 会检查构建依赖，按需重新生成产物。若只想写入刚才手动检查过的三个文件，可用以下等效方式代替上一条命令。从项目根目录进入 `build/`，使 `@flash_args` 中的相对路径正确解析。

```bash
(
    cd build || exit 1
    python -m esptool --chip esp32s3 --port "$PORT" \
        --before default-reset --after hard-reset --baud 460800 \
        write-flash @flash_args
)
```

### 6.2 路径 B · 刷写发布包中的预编译镜像

适用于恢复仓库随附的预编译版本。先在固件工程根目录核对 [firmware/SHA256SUMS](firmware/SHA256SUMS) 与 [flash_args](firmware/flash_args)。自行修改并重新构建的版本请使用路径 A。

已激活 ESP-IDF 时，可直接使用其 esptool。没有 SDK 的 Linux 电脑也可单独准备刷写环境。

```bash
python3 -m venv .venv-flash
. .venv-flash/bin/activate
python -m pip install esptool==5.7.0
python -m esptool version
```

从固件工程根目录运行如下命令。先校验文件，任何校验失败都会在写入前退出子 shell。

```bash
PORT=/dev/ttyUSB0
(
    cd firmware || exit 1
    sha256sum -c SHA256SUMS || exit 1
    cat flash_args
    python -m esptool --chip esp32s3 --port "$PORT" \
        --before default-reset --after hard-reset --baud 460800 \
        write-flash @flash_args
)
```

本次发布包 `firmware/s3_hid.bin` 的 SHA-256 为
`db5c04d458339ddd58f24c51ef5c2bf1b5ee717c1ba03f21cc7bdd98e1db84d9`。
校验清单也覆盖引导程序、分区表和参数文件。后来重编译的应用可能因构建时间等元数据不同而有不同哈希。发布包的清单只校验随包文件。

### 6.3 如何判断刷写完成

本次实际使用的 Flash 参数如下，相对路径均从这份参数文件所在目录解析。

```text
--flash-mode dio --flash-freq 80m --flash-size 16MB
0x0 bootloader/bootloader.bin
0x8000 partition_table/partition-table.bin
0x10000 s3_hid.bin
```

观察工具是否成功识别 ESP32-S3、写入三个区域并完成验证。本板首次完整写入时，三段都出现了 `Hash of data verified.`，之后显示 `Hard resetting via RTS pin...`。正常启动时应松开 BOOT。若停留在下载模式，松开 BOOT 后按一下 RESET 或 EN。

**避免混用产物。** `s3_hid.bin` 是单独的应用镜像，将它写到 `0x0` 会破坏引导程序。不要混用两个版本的分区表和应用，不要将 `flash_args` 本身当作二进制写入。偏移与文件配对规则见 [esptool 写入说明](https://docs.espressif.com/projects/esptool/en/latest/esp32s3/esptool/basic-commands.html)。

<a id="verify"></a>

## 7. 刷写后验收

### 7.1 不产生键鼠输入的检查

从固件工程根目录执行。若仅安装了单独的刷写虚拟环境，可将 `./hidctl` 换为 `python hidctl.py`。

```bash
PORT=/dev/ttyUSB0
lsusb
./hidctl -p "$PORT" PING
./hidctl -p "$PORT" STATUS
```

| 检查点 | 通过条件 |
| --- | --- |
| 控制端串口 | CH340 仍可见，PING 返回 `OK PONG` |
| 目标电脑 USB | 目标端出现 `303a:4004` 的键盘和绝对鼠标。同机连接时 `lsusb` 可同时看到两口 |
| 应用状态 | 连接目标端并完成枚举后，`USB=1`。新启动时 `SIZE=0,0 POS=-1,-1`，按键和待释放字段全为 0 |
| 端口稳定性 | 重复查询时 HID 不重新枚举。执行 SIZE 后关闭再打开串口，尺寸仍在，直至 MCU 重启 |

串口应用固件没有常规交互式日志提示。只打开串口等输出可能什么都看不到，应主动发 `PING`。用完串口监视器后先关闭它再运行控制端。

### 7.2 实际桌面验收

以下命令会移动鼠标。请先将目标桌面切换到可测试的窗口。根据目标桌面尺寸调整数值。

```bash
./hidctl -p "$PORT" --size 1366 768 MOVE 300 200
./hidctl -p "$PORT" MOVE 683 384
./hidctl -p "$PORT" STATUS
```

最后应看到 `POS=16396,16405`。用不同位置交替测试，避免把操作系统对相同绝对轴值的过滤误认为未发送。更多说明见[协议指南第 6 节](PROTOCOL.md#pointer)。

**可选自动验收。** 仅适用于两个 USB 口都接到当前 Linux 单屏图形会话、系统 Python 可导入 PyGObject 和 GTK4 的情形。此项会打开全屏窗口、移动光标并按住左 Shift，等待固件自动释放。测试期间不要切换焦点或使用其他键鼠。

```bash
S3_PORT="$PORT" GTK_A11Y=none /usr/bin/python tests/desktop_test.py
```

[桌面测试](tests/desktop_test.py)以窗口收到的事件判断落点，检查 5 个位置以及 Shift 持有时间。允许区间为 1.75–2.5 秒，不含两端。本机 1366 × 768 实测通过，坐标为 (18,18)、(1347,18)、(1347,749)、(18,749)、(683,384)，Shift 约 1.999 秒后释放。测试不做点击或滚轮动作。两台电脑分接时，请在目标电脑观察输入效果，控制端单独执行串口指令。

<a id="troubleshoot"></a>

## 8. 故障恢复

### 自动下载失败

1. 关闭所有占用 CH340 的工具，确认端口和数据线。
2. 按住 BOOT，点按并松开 RESET / EN，然后松开 BOOT。GPIO0 在复位时为低电平可使本板进入 ROM 下载模式，见[乐鑫启动模式说明](https://docs.espressif.com/projects/esptool/en/latest/esp32s3/advanced-topics/boot-mode-selection.html)。
3. 确认已手动进入下载模式后，使用 `--before no-reset`，避免再次自动切换控制线。若串口不稳定，将波特率降低至 115200。
4. 在有正确 `flash_args` 的目录运行下例。默认选中本地构建。若使用发布包，将 `IMAGES` 设置为 `firmware` 并先做清单校验。

```bash
PORT=/dev/ttyUSB0
IMAGES=build
(
    cd "$IMAGES" || exit 1
    if [ -f SHA256SUMS ]; then
        sha256sum -c SHA256SUMS || exit 1
    fi
    python -m esptool --chip esp32s3 --port "$PORT" \
        --before no-reset --after hard-reset --baud 115200 \
        write-flash @flash_args
)
```

### 常见症状

| 症状 | 排查方法 |
| --- | --- |
| 找不到 idf.py 或交叉编译器 | 在当前 Bash 重新激活对应版本。不要只激活普通 Python 虚拟环境 |
| 找不到 esp_tinyusb 或头文件 | 核对锁文件、组件清单和网络。首次构建须能访问组件仓库或使用已有缓存 |
| `@flash_args` 或某个 bin 找不到 | 先看 `pwd` 和 `cat flash_args`。进入对应的 build 或 firmware 目录再执行 |
| 端口忙、权限不足 | 退出串口工具，检查端口权限和设备标识。插拔后重新枚举设备号 |
| 长时间停留在 Connecting | 确认使用 CH340，按上述手动下载流程重试 |
| 写入中断或校验失败 | 换可靠的数据线和供电，降低波特率，再完整写入同一套镜像。完成校验前不要依赖板上程序 |
| 写完仍出现下载设备 | 松开 BOOT 并复位。检查 Flash 模式、分区偏移和镜像是否对应当前板 |
| PING 成功但 USB=0 | 检查目标机原生 USB 数据线、枚举和挂起状态。只接 CH340 时能通信但无法输出键鼠 |
| 打开串口就复位 | 关闭第三方终端，使用项目控制端。本机实测 DTR/RTS 一起置为有效可避免误触发复位 |
| 鼠标指针不动或点击报错 | 检查 STATUS、SIZE 和 POS，先发送两个不同的绝对位置。错误码见[协议指南第 9 节](PROTOCOL.md#errors) |

若新固件运行异常，仍可通过独立 CH340 进入下载模式，按路径 B 重新写入已校验的发布版本。该操作只恢复本项目的发布版本。

<a id="source"></a>

## 9. 源码维护检查表

- `main/main.c` 中 `reports` 使用 `TUD_HID_REPORT_DESC_KEYBOARD` 和 `TUD_HID_REPORT_DESC_ABSMOUSE`。接口为非 Boot HID，IN 端点 `0x81`，最大包长 16 字节，轮询间隔 1 ms。不要将它当成传统 BIOS 相对鼠标。
- 键盘报告 ID 为 1，随后是 1 字节修饰位、1 字节保留位和 6 个普通键码。鼠标报告 ID 为 2，随后为按钮位、两个 16 位小端绝对坐标及两个 8 位有符号滚动增量。含 ID 时两种报告分别为 9 和 8 字节。
- `main/protocol.c` 的 `execute` 与 `command` 校验输入，`emit` 调用 `main.c` 的 `transmit`。主任务等待 TinyUSB 完成通知，再通过 UART 回复。重复的合法 ABS 会再次提交报告。设备不会主动读取桌面坐标。
- `main/protocol.h` 的 `HOLD_MS` 为 2000，`LINE_LIMIT` 为 96。若将来改动协议，记得同步客户端、测试和文档。改动键鼠描述符时还应核对实际枚举结果及报告长度。
- 版本发布时一起保留源码、锁文件、配置默认值、对应的三个镜像、`flash_args` 和校验清单。若用于产品，需核对 USB VID/PID 使用授权，当前工程沿用开发示例的默认值。
