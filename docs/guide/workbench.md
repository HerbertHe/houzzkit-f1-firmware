# 工作台实时状态与设备指示灯

## 应用快速入口

在「应用与数据」中，本机 8123 端口上的 Home Assistant 前端就绪时会显示快速入口。入口使用打开工作台时的域名或 IP，并在新标签页打开 Home Assistant。启动或停止 Home Assistant 后，刷新工作台即可更新入口。Docker 使用宿主机网络时，Home Assistant 直接监听设备的 8123 端口。使用桥接网络时，通过 `8123:8123` 发布端口；只发布到 `127.0.0.1` 的实例无法从其他设备打开。

## 诊断与任务

桌面侧栏和主内容各自在视口内滚动。手机端点右上角图标展开相同导航，菜单内也提供退出登录。固件更新页点「版本详情」可展开内核、布局和检查时间。

- 「硬件状态」在同一张总览卡片内分组，用 Lucide 图标呈现网口链路、协商速率、CPU、温度、内存、存储和 Zigbee 状态。已连接的网口分别显示协商速率和实时收发速率。有 IP 时在对应网口下显示。展开「磁盘与挂载」或「设备详情」可查看明细。CPU 需要前后两次计数；传感器或其他读数缺失时，页面显示相应的空值或提示。
- CPU 取自 `/proc/stat` 的采样差值，内存取自 `/proc/meminfo`，温度和整盘容量来自 sysfs，文件系统空间来自 `statfs`。同一 ext4 上的根部署和 `/userdata` 在总览中共用一组容量，挂载明细仍可展开。
- 网口协商速率取自 sysfs 的 `speed`，收发速率来自相邻两次 `rx_bytes` 和 `tx_bytes` 的差值除以采样间隔。首次采样或计数器重置后等待下一份有效样本。容量使用二进制单位，网络速率使用十进制 bit/s 单位。
- 「SSD 管理」显示 NVMe SSD、已有分区、挂载点、可用空间和容器数据路径。容量横条显示各分区占比和未分配空间。插入 SSD 后自动刷新。数据盘配置支持初始化、格式化或重建，以及复用现有 ext4 分区。管理员可预览 Docker 数据迁移、迁回 eMMC 或清理 eMMC 旧副本，并查看进度与恢复状态。 [操作指南](../maintenance/storage.md#将-docker-数据迁到-ssd)
- 「数据与存储」通过同源 WSS 更新任务列表。还原依次报告归档与目标核验、解包、暂停应用、切换数据和恢复服务。任务状态仍保存在本机，刷新或重连后可继续查看。OTA 保留固件页的独立进度。在「数据清理」可集中预览已登记的归档、日志和旧副本。
- 「容器状态」实时显示宿主 Docker 的容器状态，可按容器读取日志驱动提供的最近 200 行。日志限制为 128 KiB 输入，包含常见凭据字段的行会隐藏。工作台使用已有管理员会话；安装、配置和容器编排仍通过 1Panel 或 Compose 管理。
- WSS 使用与工作台相同的地址和已登录会话。页面隐藏时关闭连接，返回页面后重连。多个页面共用短期硬件样本。

## MCP 自动维护

管理员可以在「MCP 维护」为 Codex 等客户端添加 SSH 公钥、逐个授权工具并查看审计。页面提供连接配置、维护技能及一句话导入提示词。 [MCP 使用指南](../maintenance/mcp.md)

## 启动串口日志

通过 CON1 的 UART2_M0 采集冷启动日志。板端 6 脚接地，8 脚接 3.3 V USB 转 TTL 适配器的 RX，VCC 留空。串口设为 1500000、8N1、无流控，上电前开始记录，重启循环时至少记录两个周期。

- `F1 reset:` 输出 RK3568 CRU 的复位状态快照及其看门狗、温度和全局复位标志。值为零表示没有读到这些标志，不能据此确认掉电。固件只读取寄存器。 [RK3568 TRM](https://opensource.rock-chips.com/images/2/26/Rockchip_RK3568_TRM_Part1_V1.3-20220930P.PDF#page=47)
- `F1 boot:` 在 U-Boot 中记录 OTA 控制状态、引导分区或 Recovery 选择。`sysboot returned` 表示启动命令已返回，结合它之前的加载错误检查内核、DTB 或 initramfs。
- `F1 initramfs:` 标记进入初始系统、eMMC 分区识别、启动控制核对和交接 systemd 的阶段。失败输出标识对应的操作；`F1 Recovery:` 标识独立救援路径。
- systemd 在控制台显示单元启动状态。网络、SSH、共享身份、工作台、硬件报告、BlueZ 和 OTA 确认服务的诊断也保留在 journal 中。进入系统后可用 `journalctl -b -u htool-hardware.service -u htool-bluetooth-data.service -u bluetooth.service` 查阅。

蓝牙配对存储由 BlueZ 单独准备。蓝牙控制器缺失、配对目录异常或 BlueZ 启动超时只影响蓝牙，管理员仍可通过系统控制台及已就绪的管理网络诊断。Zigbee 就绪等待仍限定在 Docker 的启动顺序内。Ubuntu 和 Armbian 实机验收时分别检查控制器缺失及配对目录异常场景，再验证正常蓝牙配对和 OTA 试启动。

## 状态灯与硬件看门狗

Force1 的设备树根据原厂 GPIO18 对应的 GPIO0_C2 注册 LED，默认熄灭。硬件服务每 2 秒探测本机工作台的 HTTPS 根路径，每次最多等待 1 秒。只有工作台返回预期的首启或登录跳转才视为就绪。HTTPS 监听、握手或账户服务持续异常时，灯在最后一次成功约 6 秒后熄灭，恢复就绪后重新点亮。LED 节点尚未出现时，硬件服务继续运行并重试。

Linux 正常运行时由 systemd 按 `RuntimeWatchdogSec=20s` 管理硬件看门狗。工作台就绪探测只影响状态灯。OTA 试启动的 U-Boot 日志记录请求超时、硬件计数档位折算时间和时钟频率。Linux 识别到已启动的计数器时打印 `inherited running counter`，代喂至用户态首次打开设备，交接窗口为 120 秒；逾期后通过硬件复位。4 分钟 OTA 软件期限在 systemd 可运行定时器时单独生效。

系统可登录时，可用 `journalctl -b _PID=1 -g watchdog` 核对 systemd 的接管日志，读取 `/sys/class/watchdog/watchdog*/state` 和 `timeout` 查看状态。仅查看这些信息时无需打开 `/dev/watchdog`，以免影响接管测试。 [原厂实现依据](../reference/vendor-firmware.md#服务故障可见性)

## 板载双网口调优

Ubuntu 和 Armbian 使用相同的 systemd 服务，按板载控制器路径校验 `eno1` 和 `eno2`。沿用原厂四核策略的 CPU 分配，`eno1` 的主 IRQ 指向 CPU1，RX0 的 RPS 使用 CPU0、CPU1、CPU3；`eno2` 的主 IRQ 指向 CPU2，RX0 的 RPS 使用 CPU0、CPU2、CPU3。服务读取 BSP GMAC 注册的 IRQ 名称，监听网口状态变化并在网口恢复时重设。 [原厂脚本与板级说明](../reference/vendor-firmware.md#板级配置和网口调优)

## 实机验收

Ubuntu 与 Armbian 各自核对拔插网线后 IP 和速率的变化，比较内存、温度、eMMC 和 NVMe 信息与系统读数。启动一个有输出的容器，验证状态更新和日志尾部。运行一次还原任务并刷新页面，确认最终状态和结果保留。在未初始化和已初始化的设备上分别确认 LED 能点亮。停止 `htool-web.socket` 和 `htoold.service` 或关闭账户服务及对应 socket，核对 LED 熄灭，恢复服务后重新点亮。从日志核对硬件看门狗仍由 systemd 管理。核对 `/proc/interrupts` 中两口的 IRQ 及对应的 `/proc/irq/<编号>/smp_affinity`，并检查 `/sys/class/net/eno{1,2}/queues/rx-0/rps_cpus` 分别为 `b`、`d`。对两口分别执行一次网口停用与恢复，再重复检查。 [SSD 实机验收](../roadmap/ssd.md#实施与验收)
