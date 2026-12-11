# 选择固件与开始使用

本项目为 HOUZZkit Force1（蓝精灵、RK3568、4 GB 内存、32 GB eMMC）提供 Ubuntu 和 Armbian 固件。刷入后通过浏览器完成开户，使用工作台查看硬件、设置网络和维护数据。

## 两种固件怎么选

| 项目 | Ubuntu | Armbian |
| --- | --- | --- |
| 系统基础 | Ubuntu 24.04 ARM64 根文件系统快照 | Armbian Build Framework 生成的 Noble ARM64 Minimal |
| 内核与引导 | F1 BSP、Linux 6.1.99 | 同一 F1 BSP，增加 Armbian 所需内存配置 |
| 首次安装 | USB 整包写入 eMMC | 相同流程 |
| 网页与运行环境 | htool 工作台、Docker、Compose v2 | 相同功能 |
| 桌面与应用 | HDMI 终端；HA、1Panel 由用户安装 | 相同方式 |
| 后续更新 | 使用 Ubuntu 对应版本 | 使用 Armbian 对应版本 |

已经使用某个发行版的设备，后续在线更新请选择同发行版。[硬件支持表](hardware.md)列出了已实现能力和实测范围。

## 安装到正常使用

1. 在 [Releases](https://github.com/HerbertHe/houzzkit-f1-firmware/releases) 下载所选发行版的整包，按[刷机指南](flashing.md)写入。
2. 接网线和电源，打开工作台，完成[首次开户](first-boot.md)。
3. 需要无线网络时配置 [Wi-Fi](network.md)。需要智能家居时部署 [HA 与 Zigbee](docker.md)。
4. 开始保存业务数据后，定期[备份到电脑](../maintenance/backup-restore.md)。

首刷以及重新 USB 刷机会清除原有数据。后续在线更新的保留范围见[在线更新](../maintenance/ota.md)。

## 软件安装与数据位置

通过普通用户 SSH 登录，执行 `su -` 输入管理员密码后安装系统软件。镜像默认使用清华 TUNA 软件源。Docker 和 containerd 的默认数据位于 eMMC 的 `/userdata`。

1Panel 可由管理员按需安装。应用配置应放在明确的持久卷或宿主目录里，备份时检查这些目录是否被覆盖。工作台的「SSD 管理」支持初始化 NVMe 空盘、复用 ext4 分区、迁移和迁回 Docker 数据，以及清理 eMMC 旧副本。 [操作指南](../maintenance/storage.md#配置-ssd-数据盘)
