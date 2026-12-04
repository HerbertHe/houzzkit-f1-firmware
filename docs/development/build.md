# 构建与发布

完整镜像由 GitHub Actions 在 Linux Runner 构建。Ubuntu 与 Armbian 各有一个入口，调用共享构建与发布逻辑。

## 触发规则

| 改动 | 构建 |
| --- | --- |
| Ubuntu rootfs | Ubuntu |
| Armbian 配置 | Armbian |
| BSP、htool、共享打包逻辑 | 两种固件 |
| 文档、文档主题与依赖 | 文档站 |

推送到 main 触发的固件构建成功后发布正式 Release。PR 构建的产物与发布行为按对应固件 workflow 配置执行。文档 PR 只做文档构建，main 的文档改动自动发布站点。

## 构建链

1. 恢复 Ubuntu 快照，或从固定的 Armbian Build Framework 生成 rootfs。
2. 编译 F1 BSP 的 U-Boot、内核、设备树及模块。
3. 安装共用驱动、固件、htool、Docker 和系统策略。
4. 核对成品权限、引导容量和发布清单，打包 Rockchip USB 整包及 OTA 资产。
5. 压缩、生成摘要并发布对应发行版版本。

同一天第一版不加尾号，第二版加 `_1`，例如 `houzzkit-firmware-ubuntu-2026_12_04_1`。Ubuntu 与 Armbian 分别编号。设备更新按自己的发行版匹配资产。

## 手动构建

在 GitHub Actions 选择 [Ubuntu](https://github.com/HerbertHe/houzzkit-f1-firmware/actions/workflows/firmware.yml) 或 [Armbian](https://github.com/HerbertHe/houzzkit-f1-firmware/actions/workflows/firmware-armbian.yml)，从 main 运行。需要发布时选择 publish。没有发布的手动构建，可在该次运行的 Artifacts 下载产物。

## 开发检查

在仓库根目录执行：

```sh
python3 .github/scripts/check-firmware-contracts.py
cd htool
go test ./...
```

固件源文件按需读取。文档站构建见[维护文档](contributing.md)，成品仍需按[硬件表](../guide/hardware.md)记录实际验收。
