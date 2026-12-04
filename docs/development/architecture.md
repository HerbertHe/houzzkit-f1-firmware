# 固件架构

两种发行版都运行在 Force1 的同一块硬件上。BSP 提供内核、设备树和引导器，rootfs 提供 Linux 用户态，htool 提供网页与设备维护。

| 层 | 作用 | 需要查看的源码 |
| --- | --- | --- |
| BSP | U-Boot、Linux 6.1.99、板级外设及 USB 打包 | [BSP](https://github.com/HerbertHe/houzzkit-f1-firmware/tree/main/houzzkit-f1-bsp-k6199) |
| Ubuntu | 从根文件系统快照恢复属主、权限与链接 | [Ubuntu rootfs](https://github.com/HerbertHe/houzzkit-f1-firmware/tree/main/houzzkit-f1-rootfs-ubuntu) |
| Armbian | 固定上游输入生成 Noble Minimal 用户态 | [Armbian rootfs](https://github.com/HerbertHe/houzzkit-f1-firmware/tree/main/houzzkit-f1-rootfs-armbian) |
| htool | 管理员开户、网页、硬件检查、数据维护 | [htool](https://github.com/HerbertHe/houzzkit-f1-firmware/tree/main/htool) |
| 独立 Recovery | 救援网页与目录 OTA 处理 | [Recovery](https://github.com/HerbertHe/houzzkit-f1-firmware/tree/main/htool/cmd/htool-ota) |

## 启动与数据

引导器选择已确认的系统部署，Linux 挂载 eMMC 上的共享 ext4，再选择系统目录。共享用户数据绑定到 `/userdata`，账户初始化和基础服务随后启动。硬件检查完成或等待超时后，Docker 继续启动。

Web 服务以独立身份运行，账户和维护操作通过受限的本机接口完成。权限基线见[权限验收](permissions.md)。

## 修改时从哪里开始

- 改网页或设备操作，检查 htool、rootfs 安装与双方工作流。
- 改分区、引导或 OTA，加载仓库 GPT 技能并核对生产方和消费方。
- 改用户数据路径，检查备份、还原、恢复出厂和 OTA。
- 先使用[改动索引](change-map.md)定位相关文件，再阅读具体实现。
