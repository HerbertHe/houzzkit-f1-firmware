# 工作台实时状态与设备指示灯

## 诊断与任务

- 「硬件状态」在同一张总览卡片内分组，用 Lucide 图标呈现网口链路、协商速率、CPU、温度、内存、存储和 Zigbee 状态。已连接并获得地址的网口直接显示 IP。展开「磁盘与挂载」或「设备详情」可查看明细。CPU 需要前后两次计数；传感器或其他读数缺失时，页面显示相应的空值或提示。
- 「数据与存储」通过同源 WSS 更新任务列表。还原依次报告归档与目标核验、解包、暂停应用、切换数据和恢复服务。任务状态仍保存在本机，刷新或重连后可继续查看。OTA 保留固件页的独立进度。
- 「容器状态」实时显示宿主 Docker 的容器状态，可按容器读取日志驱动提供的最近 200 行。日志限制为 128 KiB 输入，包含常见凭据字段的行会隐藏。工作台使用已有管理员会话；安装、配置和容器编排仍通过 1Panel 或 Compose 管理。
- WSS 使用与工作台相同的地址和已登录会话。页面隐藏时关闭连接，返回页面后重连。多个页面共用短期硬件样本。

## 状态灯与硬件看门狗

Force1 的设备树根据原厂 GPIO18 对应的 GPIO0_C2 注册 LED，默认熄灭。硬件服务每 2 秒探测本机工作台的 HTTPS 根路径，每次最多等待 1 秒。只有工作台返回预期的首启或登录跳转才视为就绪。HTTPS 监听、握手或账户服务持续异常时，灯在最后一次成功约 6 秒后熄灭，恢复就绪后重新点亮。LED 节点尚未出现时，硬件服务继续运行并重试。

硬件看门狗由 systemd 的 `RuntimeWatchdogSec=20s` 独立驱动。工作台就绪探测和硬件看门狗独立运行。 [原厂实现依据](houzzkitos-firmware-reverse-engineering.md#服务故障可见性)

## 板载双网口调优

Ubuntu 和 Armbian 使用相同的 systemd 服务，按板载控制器路径校验 `eno1` 和 `eno2`。沿用原厂四核策略的 CPU 分配，`eno1` 的主 IRQ 指向 CPU1，RX0 的 RPS 使用 CPU0、CPU1、CPU3；`eno2` 的主 IRQ 指向 CPU2，RX0 的 RPS 使用 CPU0、CPU2、CPU3。服务读取 BSP GMAC 注册的 IRQ 名称，监听网口状态变化并在网口恢复时重设。 [原厂脚本与板级说明](houzzkitos-firmware-reverse-engineering.md#板级配置和网口调优)

## 实机验收

Ubuntu 与 Armbian 各自核对拔插网线后 IP 和速率的变化，比较内存、温度、eMMC 和 NVMe 信息与系统读数。启动一个有输出的容器，验证状态更新和日志尾部。运行一次还原任务并刷新页面，确认最终状态和结果保留。在未初始化和已初始化的设备上分别确认 LED 能点亮。停止 `htool-web.socket` 和 `htoold.service` 或关闭账户服务及对应 socket，核对 LED 熄灭，恢复服务后重新点亮。从日志核对硬件看门狗仍由 systemd 管理。核对 `/proc/interrupts` 中两口的 IRQ 及对应的 `/proc/irq/<编号>/smp_affinity`，并检查 `/sys/class/net/eno{1,2}/queues/rx-0/rps_cpus` 分别为 `b`、`d`。对两口分别执行一次网口停用与恢复，再重复检查。 [SSD 后续实现](ssd-management.md)
