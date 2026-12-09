# 工作台实时状态与设备指示灯

## 诊断与任务

桌面侧栏和主内容各自在视口内滚动。手机端点右上角图标展开相同导航，菜单内也提供退出登录。固件更新页点「版本详情」可展开内核、布局和检查时间。

- 「硬件状态」在同一张总览卡片内分组，用 Lucide 图标呈现网口链路、协商速率、CPU、温度、内存、存储和 Zigbee 状态。已连接的网口分别显示协商速率和实时收发速率。有 IP 时在对应网口下显示。展开「磁盘与挂载」或「设备详情」可查看明细。CPU 需要前后两次计数；传感器或其他读数缺失时，页面显示相应的空值或提示。
- CPU 取自 `/proc/stat` 的采样差值，内存取自 `/proc/meminfo`，温度和整盘容量来自 sysfs，文件系统空间来自 `statfs`。同一 ext4 上的根部署和 `/userdata` 在总览中共用一组容量，挂载明细仍可展开。
- 网口协商速率取自 sysfs 的 `speed`，收发速率来自相邻两次 `rx_bytes` 和 `tx_bytes` 的差值除以采样间隔。首次采样或计数器重置后等待下一份有效样本。容量使用二进制单位，网络速率使用十进制 bit/s 单位。
- 「数据与存储」通过同源 WSS 更新任务列表。还原依次报告归档与目标核验、解包、暂停应用、切换数据和恢复服务。任务状态仍保存在本机，刷新或重连后可继续查看。OTA 保留固件页的独立进度。
- 「容器状态」实时显示宿主 Docker 的容器状态，可按容器读取日志驱动提供的最近 200 行。日志限制为 128 KiB 输入，包含常见凭据字段的行会隐藏。工作台使用已有管理员会话；安装、配置和容器编排仍通过 1Panel 或 Compose 管理。
- WSS 使用与工作台相同的地址和已登录会话。页面隐藏时关闭连接，返回页面后重连。多个页面共用短期硬件样本。

## 启动串口日志

通过 CON1 的 UART2_M0 采集冷启动日志。板端 6 脚接地，8 脚接 3.3 V USB 转 TTL 适配器的 RX，VCC 留空。串口设为 1500000、8N1、无流控，上电前开始记录，重启循环时至少记录两个周期。

- `F1 boot:` 在 U-Boot 中记录 OTA 控制状态、引导分区或 Recovery 选择。`sysboot returned` 表示启动命令已返回，结合它之前的加载错误检查内核、DTB 或 initramfs。
- `F1 initramfs:` 标记进入初始系统、eMMC 分区识别、启动控制核对和交接 systemd 的阶段。失败输出标识对应的操作；`F1 Recovery:` 标识独立救援路径。
- systemd 在控制台显示单元启动状态。网络、SSH、共享身份、工作台、硬件报告、BlueZ 和 OTA 确认服务的诊断也保留在 journal 中。进入系统后可用 `journalctl -b -u htool-hardware.service -u htool-bluetooth-data.service -u bluetooth.service` 查阅。

蓝牙配对存储由 BlueZ 单独准备。蓝牙控制器缺失、配对目录异常或 BlueZ 启动超时只影响蓝牙，管理员仍可通过系统控制台及已就绪的管理网络诊断。Zigbee 就绪等待仍限定在 Docker 的启动顺序内。Ubuntu 和 Armbian 实机验收时分别检查控制器缺失及配对目录异常场景，再验证正常蓝牙配对和 OTA 试启动。

## 状态灯与硬件看门狗

Force1 的设备树根据原厂 GPIO18 对应的 GPIO0_C2 注册 LED，默认熄灭。硬件服务每 2 秒探测本机工作台的 HTTPS 根路径，每次最多等待 1 秒。只有工作台返回预期的首启或登录跳转才视为就绪。HTTPS 监听、握手或账户服务持续异常时，灯在最后一次成功约 6 秒后熄灭，恢复就绪后重新点亮。LED 节点尚未出现时，硬件服务继续运行并重试。

硬件看门狗由 systemd 的 `RuntimeWatchdogSec=20s` 独立驱动。工作台就绪探测和硬件看门狗独立运行。 [原厂实现依据](../reference/vendor-firmware.md#服务故障可见性)

## 板载双网口调优

Ubuntu 和 Armbian 使用相同的 systemd 服务，按板载控制器路径校验 `eno1` 和 `eno2`。沿用原厂四核策略的 CPU 分配，`eno1` 的主 IRQ 指向 CPU1，RX0 的 RPS 使用 CPU0、CPU1、CPU3；`eno2` 的主 IRQ 指向 CPU2，RX0 的 RPS 使用 CPU0、CPU2、CPU3。服务读取 BSP GMAC 注册的 IRQ 名称，监听网口状态变化并在网口恢复时重设。 [原厂脚本与板级说明](../reference/vendor-firmware.md#板级配置和网口调优)

## 实机验收

Ubuntu 与 Armbian 各自核对拔插网线后 IP 和速率的变化，比较内存、温度、eMMC 和 NVMe 信息与系统读数。启动一个有输出的容器，验证状态更新和日志尾部。运行一次还原任务并刷新页面，确认最终状态和结果保留。在未初始化和已初始化的设备上分别确认 LED 能点亮。停止 `htool-web.socket` 和 `htoold.service` 或关闭账户服务及对应 socket，核对 LED 熄灭，恢复服务后重新点亮。从日志核对硬件看门狗仍由 systemd 管理。核对 `/proc/interrupts` 中两口的 IRQ 及对应的 `/proc/irq/<编号>/smp_affinity`，并检查 `/sys/class/net/eno{1,2}/queues/rx-0/rps_cpus` 分别为 `b`、`d`。对两口分别执行一次网口停用与恢复，再重复检查。 [SSD 后续实现](../roadmap/ssd.md)
