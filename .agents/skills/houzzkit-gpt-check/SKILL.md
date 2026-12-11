---
name: houzzkit-gpt-check
description: 修改或审查 HOUZZkit Force1 固件的 GPT 模板、boot 容量、分区识别或目录式 OTA 启动和 Recovery 时，核对打包、U-Boot 和设备端的分区约定。
---

# HOUZZkit F1 GPT 检查

在仓库根目录打开 [改动索引](../../../docs/development/change-map.md) 的 GPT 条目，按入口顺着检查。先执行 `python3 .github/scripts/check-firmware-contracts.py`。

- 用模板内的分区名称、旧值和新值分别搜索。以 512 字节为扇区，核对起止位置、固定容量、`rootfs:grow` 位于末尾以及根分区 PARTUUID。参数相同的旧固定分区布局先核对分支归属。
- 核对 BSP 必须在缓存分区表之前选择 OTA 模板。确认镜像容量、BSP 打包上限与设备端检查一致。构建同时核对两套 boot 文件的空间和 Recovery 镜像容量。
- 检查 U-Boot 的布局识别、首启 initramfs、正常 OTA 与独立 Recovery 的调用方。Shell 改动做语法检查，设备端 Go 改动做 Linux ARM64 交叉编译。更新受影响的文档和技能条目。
- 修改 U-Boot 板级设备树时，先跑固件契约检查，再核对合并后的 `CONFIG_DEFAULT_DEVICE_TREE` 与 `CONFIG_OF_LIST`，并用 `fdtgrep` 和 `fdtget` 验证裁剪后的控制设备树及最终 USB 整包。
- 256 MiB 回归需要覆盖两侧：镜像打包读取了新版 GPT，BSP 容量缓存或设备端仍使用旧值。
