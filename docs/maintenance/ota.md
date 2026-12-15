# F1 单 ext4 目录 OTA

Ubuntu 和 Armbian 的首发固件都采用 `rockchip-gpt-directory-ota-v2`。先通过 USB 整包全新刷入首版，再从工作台安装同发行版和同布局的后续 OTA。USB 刷机会清除设备原有数据。两种发行版各自编号和发布。

## 磁盘和事务

- Rockchip 引导、256 MiB boot、独立 Recovery、冗余控制区继续存在。256 MiB boot 的打包检查为两组启动文件和 ext4 余量留出空间。
- GPT 的最后一个分区是共享 ext4。initramfs 从核验过的 eMMC 挂载该分区，按控制记录启动 `deployments/<部署 ID>`，将共享目录以 `nodev,nosuid` 绑定成 `/userdata`。
- 构建产生配套的 `boot.tar`、`rootfs.tar` 及正式发布清单，清单声明归档大小、候选部署和 inode 预算。版本号、发行版、布局及资产摘要在解包前校验。
- 解包阶段保留两个私有候选目录。只有配置回放和两组文件落盘完成后，控制区才进入试启动。试启动不启用生产容器写入。确认成功后启动容器并释放旧版本占用，回滚后清理候选版本。
- 账号、凭据、家目录、日志和业务数据沿用共享目录。受管网络和 Docker 配置随候选部署回放。用户新增 APT 软件从工作台查看，并由管理员在新部署中重新安装。

网页上传、直连 DHCP 和同版本重装的操作见 [F1 网页 Recovery](recovery.md)。原始分区写入方案归档于 [固定分区 OTA 历史设计](../roadmap/historical-ota.md)。

## 工作台操作

使用管理员密码登录，在「固件更新」点「检查更新」。工作台先读取文档站的 [固件版本索引](https://houzzkit.ibert.me/firmware/index.json)，按本机发行版、板型和布局匹配正式 Release。索引不可用、过期或缺少兼容版本时，会直接查询 GitHub API。发现兼容的 OTA 版本后，检查升级空间，下载或续传，再确认安装并重启。候选系统确认后会释放旧部署占用。确认失败时，设备回到上一版，可重新打开工作台查看结果。

- 「数据与存储 → 空间占用」显示实际 eMMC 容量和 GPT 分区占比。横条下列出容量与比例，另列共享 ext4 的可用空间、系统部署、用户数据与 OTA 暂存。
- 「更新连接设置」允许保存 ghproxy HTTPS 前缀。留空直连 GitHub；填写后，读取 Release 清单、下载固件分卷和页面中的固件资产链接都使用该前缀。版本索引和 GitHub API 查询走直连。设置保留在 `/userdata`，恢复出厂后回到直连。请选择信任且支持资产 Range 请求的代理。

下载前可在「固件更新 → OTA 数据兼容性 → 查看修复计划」盘点容器、卷、已发现的 Compose 项目和 1Panel。动态路径会标为待核对。Docker 实际数据位置正确、配置中缺少固件默认日志项时，OTA 会在候选系统沿用默认值。

如果 OTA 报告 Docker 数据目录不兼容或配置项无法安全回放，请按 [Docker 目录和日志配置救援](../guide/docker.md#救援-docker-目录和日志配置) 检查并恢复配置，然后续传 OTA。

Home Assistant Container 可保留官方建议的只读绑定 `/run/dbus:/run/dbus:ro`。Zigbee2MQTT 等容器可保留只读的 `/run/udev:/run/udev:ro`。宿主机在每次启动时都重新创建这两个目录。HA 的 `/config`、数据库、自定义宿主机绑定和 Compose 文件仍需位于固件支持的持久存储上。如果当前固件还把 `/run/dbus` 当作持久数据拦截，不能把这个目录复制到 `/userdata`。不使用宿主蓝牙时，可暂时从 Compose 删除 D-Bus 绑定来完成升级，之后再按需要恢复。 [Home Assistant 蓝牙配置](https://www.home-assistant.io/integrations/bluetooth/)

1Panel 和 Docker 的后续数据盘点、受管修复与应用恢复流程见 [OTA 受管修复实施方案](../roadmap/managed-ota-repair.md)。

### 容器暂停后的受管修复

当目录 OTA 无法确认容器数据安全接管时，候选固件暂停 Docker、containerd 和 1Panel，确认系统后保留旧部署。在「固件更新 → OTA 数据兼容性」查看旧部署编号和修复计划。

- 普通项目可从保留部署提取到 `/srv/compose` 下的新目录。提交前核对源路径。提取完成后，按实际情况调整 Compose 和绑定路径，再确认恢复。
- 可识别的旧 Docker 根目录 `/var/lib/docker` 只可迁入空且已核验的 eMMC 受管目录。目标已有数据时，先在管理员终端备份并核对两份数据。
- 已登记的 SSD 应用目录为 `/mnt/ssd/apps`。原盘不在线时暂停相关运行时。回接并核对挂载后，在工作台请求恢复。
- 恢复服务与清理旧部署是独立操作。确认容器及其卷使用的是新数据后，再授权清理旧部署。提取暂存可以在中断后重试清理。尚有旧数据待恢复时，先处理这些数据再恢复出厂。

## 验收构建与正式发布

1. 在 `main` 手动运行两种固件的工作流，保留 `publish=false`。同一天用 `validation_sequence=0` 生成 USB 基线，用 `validation_sequence=1` 生成更高版本。两次构建均从 Actions 下载产物。
2. 用基线产物中的 USB 镜像刷入 F1，完成首启。将更高版本产物内含 `manifest.json` 与全部 OTA 分卷的目录复制到 F1 的受保护目录。用管理员终端执行以下命令。版本参数应与清单的 `version` 一致。

   ```sh
   sudo /usr/local/bin/htool-ota stage-validation -dir /root/f1-validation/ota
   sudo /usr/local/bin/htool-ota request-install -version "$OTA_VERSION"
   ```

   将 `OTA_VERSION` 设置为候选清单中的版本号。暂存命令复用正式 OTA 的容量、兼容性和校验逻辑。验收同时需要确认正常启动与故障回滚。发布后，工作台从正式 Release 读取 OTA 资产。
3. 推送到 `main` 后，两种固件在各自工作流构建成功时自动发布。也可以在 `main` 手动运行工作流并选择 `publish`。手动验收的编号不占用正式发布序号。

## 实机验收

在 Ubuntu 和 Armbian 分别记录 U-Boot 启用看门狗、Linux 接管前代喂、systemd 打开设备以及 OTA 健康确认的时刻。用专用故障测试镜像分别验证内核接管前卡住、内核已代喂但用户态未打开设备、systemd 继续喂狗但 OTA 未确认。预期前两项由硬件超时复位；第三项由 4 分钟期限请求重启。每次重新启动都核对 Recovery 选择、旧部署是否可用，以及串口是否记录实际失败阶段。冷启动的正常镜像也要验证无误复位。 验收时让健康确认与超时任务接近同时执行。确认先完成时，超时任务重读状态后退出；超时重启先登记时，本次启动停止确认，重启后由 Recovery 接手。普通启动时模拟控制记录读取失败，确认系统只记录错误，SSH 和工作台保持可用。目录式试启动中模拟相同错误，确认 initramfs 为当前部署留下的临时标记仍允许请求 Recovery 重启。

| 场景 | 需要确认的结果 |
|---|---|
| Ubuntu 与 Armbian USB 首刷 | U-Boot 使用对应启动文件，根目录和 userdata 来源于同一个 ext4，DHCP、直连、SSH 和工作台可用 |
| 正常 OTA | 校验、解包和重连正常，账号凭据和用户数据保留，确认后释放旧部署及暂存。在可访问正式更新源时另外核对下载和分卷续传 |
| 试启动失败及断电 | 覆盖解包、目录发布、控制提交、试启动及清理阶段。旧部署可重新启动，共享容器数据未被候选运行时写入 |
| 空间和权限 | 共享 ext4 或 boot 空间不足、inode 不足及路径验证失败时停止提交，原系统可用。核对 ACL、文件 capabilities 和容器数据 |
| Recovery 与备份 | 验证 USB Loader 救援与恢复出厂后保留当前部署，并重新进入首启 |

开发机只做源码检查、单测及交叉编译。Rockchip USB 工具实际写盘和 U-Boot 看门狗交接需由两种成品在 F1 上验证。

## 已将 Docker 迁到 SSD

在线更新保留 eMMC 上的 SSD 绑定信息与 Docker 存储切换记录。正常恢复原容器需要原 SSD 已挂载且 Docker 就绪。缺失时，支持受管修复的候选系统可以先升级并暂缓容器恢复。试启动阶段以 eMMC 系统健康为准，缺盘时 Docker 和 containerd 保持暂停，系统仍可确认更新，SSH 和工作台也可访问。OTA 会记录重启前正在运行的普通容器。确认升级或回滚后，等 Docker 在已验证的 SSD 上启动，再恢复这些容器。确认时缺盘会保留待恢复清单，接回后继续。

已切换到 SSD 的设备只可更新到支持此布局的固件。使用网页 Recovery 时也应使用支持 SSD 迁移的 Recovery。早期 USB 固件内置的独立 Recovery 会随设备保留，目录式 OTA 无法更新其中的保护逻辑。
