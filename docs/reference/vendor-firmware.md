# HOUZZKitOS 原厂固件逆向报告

检查对象是本地 HOUZZKitOS 2.0.0 分卷整包 `houzzkitos_firmware_FULL_2.0.0_78b3d56e`，另用 2024.1.1 和 2024.1.2 对照。证据来自指定的 boot 和 rootfs 文件、Go 可执行文件、打包网页以及公开原理图。未在设备上运行原厂固件。

已确认 J22 提供两路 RS232 和一路 RS485。原厂 2.0.0 通过 Home Assistant ZHA 配置 Zigbee，给 ZHA 提交的协调器端口为 `/dev/ttyUSB0`。2.0.0 的板级 DTB 与本项目接入状态灯前的 BSP 输出逐字节一致。

## J22 串口与其他 UART

| 原厂名称 | 控制器 | 原厂设备节点 | J22 引脚，从 F1 看 |
|---|---|---|---|
| RS232 M1 | UART4，`serial@fe680000` | `/dev/ttyS4` | 5 RX、6 TX，经 MAX3232 |
| RS232 M2 | UART9，`serial@fe6d0000` | `/dev/ttyS9` | 7 RX、8 TX，经 MAX3232 |
| RS485 | UART7，`serial@fe6b0000` | `/dev/ttyS7` | 1 A、2 B，经 SIT3485E |

原理图 PDF 第 42 页（图纸 68）给出 J22 连线。2024.1.1 与 2.0.0 的设备树和后台串口列表支持同一对应关系，三路使用 M1 引脚组。RS485 的 TX 经 Q9500 控制收发器使能，设备树只配置 TX/RX。这里可以推断换向由板上电路完成，连续请求和回包仍需实机验证。 [开源硬件资料](https://github.com/HerbertHe/houzzkit-f1-opensource/tree/main/houzzkit-f1-hardware)

UART2 用于调试控制台，原版设备树将其交给 Rockchip FIQ 调试器。原理图第 39 页显示 UART0 连到 CON1 扩展接口。2.0.0 的设备树关闭 UART3 和 UART8。2024.1.1 与 2024.1.2 的板级 DTB 相同，该版 RK3568 Wi‑Fi/蓝牙脚本使用 `/dev/ttyS8`。2.0.0 中还有通用 Broadcom 蓝牙启动脚本，但静态镜像未能确认该脚本在 F1 上实际用了哪个蓝牙通道。

## 原厂网页串口助手

2024.1.1 的 `/usr/bin/houzzkit/templates/dist/index.html` 加载 `assets/index-e284ab91.js`，菜单按需加载 `assets/index-0a0aabf6.js`。该前端从 `GET /ws-trunk-config` 获取参数，通过 `/ws-trunk` WebSocket 连接。2.0.0 后台仍包含 `TrunkConfig` 和 `WebSocketTrunkConnect`，调用链可追到串口读取循环和写入。2.0.0 的构建元数据确认使用 `github.com/tarm/serial` 及 `github.com/gorilla/websocket`。

2024.1.1 页面默认使用 `/dev/ttyS4`、9600 8N1，连接后锁定参数。页面有文本与 HEX、清屏、暂停接收显示、毫秒时间戳、独立 TX/RX 计数和 CR、LF、CRLF、LFCR 文本结尾。原版客户端的计数取 JavaScript 字符串长度，HEX 数据经 WebSocket 文本消息传输。这两项行为来自 2024.1.1 前端静态检查。

| 选项 | 原厂 2.0.0 后台返回值 |
|---|---|
| 波特率 | 300、600、1200、4800、9600、14400、19200、38400、56000、57600、115200、128000 |
| 数据位 | 6、7、8 |
| 停止位 | 1、2 |
| 校验 | 无、奇、偶、Mark、Space |

本项目沿用端口名称、默认值和参数列表。htool 通过同源 WSS 收发，TX/RX 按实际字节累计。 [串口助手使用指南](../guide/serial.md)

## Zigbee 协调器与 ZHA

- **确定的配置路径。** 2.0.0 的 `/usr/bin/houzzkit/config/integrations/zigbee/config.yml` 定义 `code: zigbee`、`service: direct`，初始 `account` 为空。后台 `SetConfigFlow` 调用 Home Assistant 集成，`chooseSerialPort` 使用 `zha`，`chooseFormationStrategy` 将 `path: "/dev/ttyUSB0 - USB Serial"` 提交给 Home Assistant。原始 ZHA 流程配置在镜像中为空。
- **芯片型号线索。** ZHA 网关型号表有 `CC2652` 和 `Coordinator` 两个条目。实物芯片、协处理器协议、USB VID/PID 和内部 USB 拓扑仍需在 F1 上确认。
- **内核和 udev。** 2.0.0 内核启用了 CH341、CP210x、FTDI 和 CDC ACM 等通用 USB 串口支持，未启用内核 IEEE 802.15.4。原版 `51-ttyusb.rules` 只设置通用串口权限。设备树中的 USB 节点是通用控制器，未提供 Zigbee 专用设备身份。
- **版本差异。** 在 2024.1.1 和 2024.1.2 的初始应用库、已检查的启动配置及设备规则中，未发现同样的 Zigbee 专用配置流程或别名。

本项目固定使用 `/dev/ttyUSB0`。原厂写入的是预期节点，镜像静态检查无法确认有多个 USB 串口时的实机枚举次序。 [Docker 直通与核对方法](../guide/docker.md)

## 可借鉴的工作台实时诊断

原厂后台 `gorunc.OSinit` 调用 CPU、网络和设备采集。CPU 采集读取使用率、温度和内存信息，网络采集读取网口数据，设备采集读取磁盘用量。各模块编码 JSON 后交给后台 WebSocket 发送路径。原先的 workbench 概要只返回主机名和固件版本；实时状态现已加入硬件状态页。

htool 已通过同源 WebSocket 接入实时状态。历史启动报告可以对照开机与当前的变化。 [运行状态与验收](../guide/workbench.md)

## SSD 管理采用整盘和分区两级状态

原厂 `10-add-remove-storage.rules` 监听 USB、TF 和 NVMe 整盘事件，并通过 `storage-device-mount@.service` 通知工作台后台。另有 `11-add-remove-storage.rules` 处理分区，脚本将其挂到 `/media/<卷标>`。

SSD 管理可沿用分层思路。先展示整盘是否存在、分区及文件系统、UUID、挂载和 Docker 是否正在使用。盘符只用于显示。初始化、挂载和 Docker 迁移沿用管理员确认与 UUID 校验，卷标可用于显示。同一页面可利用现有维护任务显示进度和失败原因。 [现有 SSD 适配方案](../development/armbian.md#_4-阶段三-可选-ssd-数据盘与迁移)

## 仍有差异的功能

- **可移动存储。** 两版保留 TF 和常用 USB 存储驱动。htool 的「数据与存储」展示 TF 卡和 U 盘，管理员可按需挂载和卸载。原厂按盘符和卷标挂载，可复用的是整盘与分区分别处理；挂载目标和安全卸载需要独立校验。
- **USB OTG 角色。** 原厂有一个设置 PHY 角色与 GPIO0_A5 供电的脚本，检查过的开机目标里未发现其启用链接。两边都将相关控制器的 Linux 默认角色配置为 host。当前仅将 RockUSB 刷机和 Recovery 纳入发行流程，正常系统的角色切换与 USB Gadget 未作为工作台功能。
- **原厂应用集成。** 原厂包含 Home Assistant ZHA 配网及其他智能家居集成模板。当前工作台提供硬件状态、直通和容器日志，设备配网、自动化和应用生命周期由用户安装的应用或面板处理。

## 服务故障可见性

原厂 `houzzkitd` 的 `GetAppRunLog` 通过 Docker `ContainerLogs` 读取容器日志，安装与取消流程会发出任务通知。工作台已有维护任务、受管日志和 1Panel 入口。可以先为 Docker、containerd 和 htoold 展示只读状态，并在故障时打开已有日志页的对应来源。容器安装和管理继续交给 1Panel。

原厂 `watchdog.py` 将工作台心跳用于状态 LED，同时独立喂 `/dev/watchdog`。本项目已有 systemd 服务重启和通用固件的 `RuntimeWatchdogSec=20s`。htool 参照原厂 GPIO18 的高电平点灯行为，增加 GPIO0_C2 的板级 LED 定义，仍需实机核对灯与极性。 [当前日志采集](https://github.com/HerbertHe/houzzkit-f1-firmware/blob/main/htool/internal/daemon/maintenance_logs.go) · [硬件看门狗配置](https://github.com/HerbertHe/houzzkit-f1-firmware/blob/main/htool/systemd/60-houzzkit-watchdog.conf)

## 板级配置和网口调优

接入新状态灯定义前，从仓库 `rk3568-jl-rm01.dts` 单独生成的 DTB 与原厂 2.0.0 boot 中的 DTB 逐字节一致。两者的 SHA-256 均为 `064af72f7c2ccd24c6af168b455c6cb8e6d986db981656181f9fbd529456ee4e`。Ubuntu 和 Armbian 使用同一 BSP 板级目标，网口时序、PCIe/NVMe、UART 和其他板级配置已经沿用。该比对覆盖 DTB，整套用户态配置和实机驱动加载仍需各自核对。 [板级设备树](https://github.com/HerbertHe/houzzkit-f1-firmware/blob/main/houzzkit-f1-bsp-k6199/kernel-6.1/arch/arm64/boot/dts/rockchip/rk3568-jl-rm01.dts)

原厂启用了 `setup-eth-smp.service`。其中的 `setup-net-smp.sh` 只挑选驱动名为 `r8125` 的网卡，为 IRQ 和 RPS 设置 CPU 分配。该脚本的四核配置将第一口与第二口的主队列 IRQ 分别分配给 CPU1 和 CPU2，RX0 的 RPS 掩码分别为 `b` 和 `d`。当前固件将同一 CPU 分配应用到设备树中的板载 RK3568 GMAC，并使用 BSP 驱动注册的 IRQ 名称。原厂还带有 `rtl8822c.conf` 驱动黑名单。需要确认实际加载驱动与冲突现象后再评估。两项均作为故障排查依据。

## 证据索引

| 证据 | 定位 |
|---|---|
| 2.0.0 后台 ELF | 镜像内 `/usr/bin/houzzkit/houzzkitd`，SHA-256 `83a4341497ae6b4dbbfae767a5b8481ff48552e8833d671c480a8fdec4dd7f49`。REA 构建元数据 `ev_ca3637bf8c4d79d84bda5adde013b8803a8a86eae8a264cd518c524c6e1bf59a` |
| 2.0.0 串口参数 | 后台 ELF 符号 `app/netprotocol.TrunkConfig`，入口 `0xc1dcc0`，参数表位于调试行号 `websocket.go:324–331` |
| 2.0.0 Zigbee 端口 | 后台 ELF 符号 `dependent/homeassistant/integrations.zigbee.chooseFormationStrategy`，`zigebee.go:159` 构造端口值，`zigebee.go:167` 调用 `ws.HaFlow`。型号表位于 `dependent/homeassistant/data.init` |
| 2024.1.1 串口助手前端 | 镜像内 `/usr/bin/houzzkit/templates/dist/assets/index-0a0aabf6.js`，SHA-256 `8c56d596c44d0322e23b357919a1e2335bf5aa5f1e9cb1351958c5170392985c`。REA 静态记录 `ev_34b3ff20fe474cf34b9a6485c0b46bf5203c442c693660a307377b9a1528b183` |
| 板级硬件 | 原理图 PDF 第 39、42 页，以及原厂 2024.1.1、2024.1.2 和 2.0.0 的 boot DTB |
