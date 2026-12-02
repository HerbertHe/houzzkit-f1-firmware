# 固件改动索引

按功能或 diff 命中下表，合并重叠路径。先查入口和调用方，命中协议、路径或产物变动时再查相关下游。文件链接用于定位，检查命令都从仓库根目录运行。

| 涉及 | 入口与影响范围 | 验证 |
|---|---|---|
| GPT、boot 大小、PARTUUID | [GPT 模板](../houzzkit-f1-bsp-k6199/device/rockchip/.chips/rk3566_rk3568/parameter-directory-ota.txt) → [BSP 构建](../houzzkit-f1-bsp-k6199/device/rockchip/common/scripts/build.sh) → [分区解析](../houzzkit-f1-bsp-k6199/device/rockchip/common/scripts/partition-helper) 和 [镜像打包](../houzzkit-f1-bsp-k6199/device/rockchip/common/scripts/mk-firmware.sh) → [U-Boot](../houzzkit-f1-bsp-k6199/u-boot/arch/arm/mach-rockchip/houzzkit_ota.c) 和 [设备校验](../htool/cmd/htool-ota/directory_boot_linux.go) | [GPT 检查技能](../.agents/skills/houzzkit-gpt-check/SKILL.md) |
| OTA 清单、部署 ID、启动控制 | [清单](../htool/internal/otabundle/manifest.go)、[启动控制](../htool/internal/otarecovery/bootcontrol.go) → [设备预检与安装](../htool/cmd/htool-ota/directory_ota_linux.go) → [确认与清理](../htool/cmd/htool-ota/health_linux.go)、[Recovery](../htool/cmd/htool-ota/recovery_linux.go)；对照上一行启动选择 | `cd htool && go test ./...`，核对 [目录 OTA 验收](directory-ota.md) |
| 网页 Recovery | [实体键或启动标记](../houzzkit-f1-bsp-k6199/u-boot/arch/arm/mach-rockchip/houzzkit_ota.c) → [镜像资源](../.github/scripts/stage-ota-recovery.py) → [DHCP](../htool/cmd/htool-ota/recovery_network_linux.go)、[上传](../htool/cmd/htool-ota/recovery_web_linux.go)、[页面](../htool/recovery-web/index.html) 与 [交互](../htool/recovery-web/recovery.js) → [工作台 API](../htool/firmware_ota.go)、[结果提示](../htool/web/maintenance.js)；同时查 OTA 和发布两行 | Go 单测、Linux ARM64 交叉编译、页面语法检查及 [F1 验收](recovery-web.md) |
| 持久数据、首启、权限、Docker、1Panel | [成品策略](../.github/scripts/rootfs-policy.py)、[rootfs 安装](../htool/install-rootfs.sh) → [共享路径和权限](../htool/userdata_identity.go)、[容器挂载](../htool/ota_docker_mounts.go) → [OTA 身份回放](../htool/ota_directory_identity.go)、[1Panel](../htool/ota_panel.go)、[备份](../htool/backup.go)、[还原](../htool/restore.go)、[恢复出厂](../htool/factory_reset.go) | Go 单测及 [权限验收](firmware-permissions.md) |
| 首启、网口、板载设备 | [首启服务](../htool/server.go)、[账户](../htool/account.go)、[成品策略](../.github/scripts/rootfs-policy.py) → [设备盘点](../htool/hardware_inventory.go)、[设备事件](../htool/hardware_events_linux.go)、[启动报告](../htool/hardware_reports.go)、[Docker 启动顺序](../htool/systemd/docker.service.d/10-htool-hardware.conf)；网络改动同时查 [OTA 回放](../htool/ota_network.go) 和 Recovery | Go 单测及 [首启步骤](htool-first-boot.md) |
| 串口助手与固定 Zigbee 设备 | [板载接口证据](serial-assistant.md) → [设备盘点](../htool/hardware_inventory.go)、[串口会话](../htool/serial_assistant_linux.go) → [同源 WSS 与鉴权](../htool/serial_http.go)、[工作台](../htool/web/serial.js)；核对[固定端口状态](../htool/hardware.go)、[共享 udev 规则](../houzzkit-f1-rootfs-ubuntu/ubuntu-rootfs/etc/udev/rules.d/51-ttyusb.rules)、Docker 启动与板载控制台 | Go 单测、ARM64 交叉编译及 J22 实机收发 |
| Ubuntu、Armbian 系统差异 | [Ubuntu 恢复](../.github/scripts/restore-rootfs.py)、[Ubuntu Compose](../.github/scripts/install-ubuntu-compose.sh)、[Armbian 配置](../houzzkit-f1-rootfs-armbian/configure-rootfs.sh) → [共同打包](../.github/scripts/build-firmware.sh)、[APT 源](../.github/scripts/configure-apt-sources.sh)、[成品策略](../.github/scripts/rootfs-policy.py) | Shell 语法检查，分别核对两个工作流产物 |
| GitHub Actions、版本与发布 | [Ubuntu 触发](../.github/workflows/firmware.yml)、[Armbian 触发](../.github/workflows/firmware-armbian.yml) → [版本](../.github/workflows/firmware-version.yml)、[构建](../.github/workflows/firmware-build.yml) → [发布](../.github/workflows/firmware-release.yml)、[轻量索引检查](../.github/workflows/firmware-contracts.yml) → [设备查版本](../htool/internal/fwcheck/release.go) 和 [下载](../htool/cmd/htool-ota/download.go) | `python3 .github/scripts/check-firmware-contracts.py`；构建产物可用时追加 `--ota-dir <产物目录>` |

[检查脚本](../.github/scripts/check-firmware-contracts.py)校验项目索引和技能的本地链接、GPT 文件与实际 BSP 解析结果，以及列入发布的 OTA/Recovery 文件名、顺序和大小。脚本读取构建产物的清单和文件元数据。字节摘要及故障回滚由设备端、配套测试和实机验收覆盖。

随代码更新变动的入口、下游影响或验证方式。技能只保留专题核对细节，索引只保留用于定位和验证的入口。

[HOUZZKitOS 原厂固件逆向报告](houzzkitos-firmware-reverse-engineering.md)集中记录串口、Zigbee、板级比对、实时诊断和 SSD 事件处理证据。
