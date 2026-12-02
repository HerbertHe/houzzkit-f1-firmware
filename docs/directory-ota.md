# F1 单 ext4 目录 OTA

Ubuntu 和 Armbian 的首发固件都采用 `rockchip-gpt-directory-ota-v2`。先通过 USB 整包全新刷入首版，再从工作台安装同发行版和同布局的后续 OTA。USB 刷机会清除设备原有数据。两种发行版各自编号和发布。

## 磁盘和事务

- Rockchip 引导、256 MiB boot、独立 Recovery、冗余控制区继续存在。256 MiB boot 的打包检查为两组启动文件和 ext4 余量留出空间。
- GPT 的最后一个分区是共享 ext4。initramfs 从核验过的 eMMC 挂载该分区，按控制记录启动 `deployments/<发行序号>`，将共享目录以 `nodev,nosuid` 绑定成 `/userdata`。
- 构建产生配套的 `boot.tar`、`rootfs.tar` 及正式发布清单，清单声明归档大小、候选部署和 inode 预算。版本号、发行版、布局及资产摘要在解包前校验。
- 解包阶段保留两个私有候选目录。只有配置回放和两组文件落盘完成后，控制区才进入试启动。试启动不启用生产容器写入。确认成功后启动容器并释放旧版本占用，回滚后清理候选版本。
- 账号、凭据、家目录、硬件映射、日志和业务数据沿用共享目录。受管网络和 Docker 配置随候选部署回放。用户新增 APT 软件从工作台查看，并由管理员在新部署中重新安装。

扩大 boot 后，Recovery、backup、ota-control 和 rootfs 的起始扇区同步后移 128 MiB。旧 128 MiB boot 布局的设备需要备份数据并通过 USB 整包重新刷入，才能获得新的分区容量。

网页上传、直连 DHCP 与同版本重装的后续设计见 [F1 网页 Recovery 适配方案](recovery-web.md)。

## 构建和放行

1. 在 `main` 手动运行两种固件的工作流，保留 `publish=false`。同一天用 `validation_sequence=0` 生成 USB 基线，用 `validation_sequence=1` 生成更高版本。两次构建均从 Actions 下载产物。
2. 用基线产物中的 USB 镜像刷入 F1，完成首启。将更高版本产物内含 `manifest.json` 与全部 OTA 分卷的目录复制到 F1 的受保护目录。用管理员终端执行以下命令。版本参数应与清单的 `version` 一致。

   ```sh
   sudo /usr/local/bin/htool-ota stage-validation -dir /root/f1-validation/ota
   sudo /usr/local/bin/htool-ota request-install -version "$OTA_VERSION"
   ```

   将 `OTA_VERSION` 设置为候选清单中的版本号。暂存命令复用正式 OTA 的容量、兼容性和校验逻辑。验收同时需要确认正常启动与故障回滚。发布后，工作台从正式 Release 读取 OTA 资产。
3. 两种成品完成下表的 F1 验收后，将仓库变量 `HOUZZKIT_DIRECTORY_RELEASE_APPROVED` 设置为 `true`。在 `main` 分别手动运行两种固件工作流并选择 `publish`，或通过后续的 `main` 推送触发正式发布。手动验收的编号不占用正式发布序号。

## 放行检查

| 场景 | 需要确认的结果 |
|---|---|
| Ubuntu 与 Armbian USB 首刷 | U-Boot 使用对应启动文件，根目录和 userdata 来源于同一个 ext4，DHCP、直连、SSH 和工作台可用 |
| 正常 OTA | 校验、解包和重连正常，账号凭据和用户数据保留，确认后释放旧部署及暂存。在可访问正式更新源时另外核对下载和分卷续传 |
| 试启动失败及断电 | 覆盖解包、目录发布、控制提交、试启动及清理阶段。旧部署可重新启动，共享容器数据未被候选运行时写入 |
| 空间和权限 | 共享 ext4 或 boot 空间不足、inode 不足及路径验证失败时停止提交，原系统可用。核对 ACL、文件 capabilities 和容器数据 |
| Recovery 与备份 | 验证 USB Loader 救援与恢复出厂后保留当前部署，并重新进入首启 |

开发机只做源码检查、单测及交叉编译。Rockchip USB 工具实际写盘和 U-Boot 看门狗交接需由两种成品在 F1 上验证。
