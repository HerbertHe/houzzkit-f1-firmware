# 固件权限专项验收

在 Ubuntu 和 Armbian 的 F1 验收设备分别记录固件版本、操作、预期和实际结果。开发机只检查代码与配置。CI 直接核对最终 ext4 的权限和容量，实机验证刷机后的实际挂载、安装和数据读写。

## 1. 固件权限基线

| 范围 | 默认身份和权限 | 核对位置 |
| --- | --- | --- |
| 账户 | 普通账号通过 SSH 登录，家目录默认 `0750`。使用 `su -` 提升为管理员 | `/etc/passwd`、`/etc/shadow`、`/home` |
| APT 与 dpkg | 管理员更改软件包，软件包索引和缓存主目录由 root 管理，下载临时目录由目标系统的 `_apt` 账号持有，`/tmp` 与 `/var/tmp` 使用 `1777` | `/var/lib/dpkg`、`/var/lib/apt/lists/partial`、`/var/cache/apt/archives/partial` |
| htool | Web 进程以 `htool` 身份运行。账户和硬件操作使用各自的后端与受限 Unix socket | `htoold.service`、`htool-account.service`、`htool-hardware.service` |
| Docker 与 1Panel | Docker socket 为 `root:docker`、`0660`。管理员自行安装 1Panel，按 root 级运维服务管理 | `/run/docker.sock`、`/etc/docker/daemon.json`、实际数据目录 |
| 业务和设备 | 以实际数值 UID/GID 给应用授权。两种固件共用串口规则 | Compose 的 `user`、`group_add`、`volumes`、`devices` |

构建日志包含源文件树、镜像和分区大小，以及 ext4 中剩余数据块和 inode。成品检查核对关键属主、模式、访问 ACL 和默认 ACL、`su` 和 `sudo` 的 setuid，以及已知 GStreamer 辅助程序的 capability。

## 2. 软件安装与容量验收

首发镜像在打包时清空 `/etc/machine-id`，D-Bus 使用同一 ID。两种固件按板载控制器路径将 GMAC0 固定为 `eno1`，GMAC1 固定为 `eno2`。上板时按机身两个实际接口逐个插线，确认哪个口提供直连地址，再比对两台设备的系统身份和 SSH 指纹是否各自独立。

先分别验证仅接 `eno1` 和两个网口都接入路由器的情况，核对 DHCP 默认路由、`/etc/resolv.conf` 指向 systemd-resolved、`resolvectl dns` 和 TUNA 域名解析。可用 `houzzkit-system-check` 采集网络与解析器状态。两个网口都有 DHCP 默认路由时，IPv4 优先使用第二网口。无 DHCP 的直连环境仍可通过 `192.168.55.1` 登录。

1. 用首启创建的普通账号 SSH 登录，验证能创建和修改自己的文件。用 `id` 核对组，验证普通会话无法写系统文件或访问 Docker socket。执行 `su -` 后用 `id -u` 确认管理员身份。
2. 运行 `houzzkit-system-check`，保存首次启动报告。核对根目录、`/var`、`/opt`、已有 `/userdata` 和实际容器数据目录的挂载、剩余空间与 inode。
3. 在管理员交互式终端执行 `apt-get update`，记录实际 TUNA 软件源、签名索引及套件。用两种当前未安装的包验收安装与卸载，例如普通工具 `tree` 和带 systemd 服务及数据目录的 `redis-server`。核对服务运行身份、数据目录和重启后的读写。升级或卸载后用 `dpkg --audit` 核对状态。
4. 执行 `apt-get -s dist-upgrade`，检查升级计划是否保留固件使用的内核、模块、DTB 和引导器。软件验收结束后重新采集 `houzzkit-system-check`，记录装过软件后的容量与 inode 开销，用于判断是否需要调整分区。

APT 诊断查看终端输出、`/var/log/apt/term.log` 和 `/var/log/dpkg.log`。出现 `ENOSPC` 时比较可用数据块和 inode；出现只读或写入被拒时核对实际挂载、路径属主和 ACL。首启开户失败查看 `journalctl -u htool-account.service -b`。

## 3. 1Panel 前后对照和容器数据验收

1. 在管理员终端安装 1Panel，沿用预装 Docker 和 Compose。安装前后分别运行 `houzzkit-system-check`。用 `apt-cache policy` 核对实际 Docker/containerd 包的安装来源，对照两次报告的版本、socket、数据位置、containerd 状态和 daemon 配置摘要。
2. 在 1Panel 建立一个以固定非 root UID/GID 运行的 Compose 验收项目。准备属于该应用身份的专用命名卷和宿主绑定目录，分别写入标记。重建容器并重启设备后再次读取标记，确认原属主保持一致。
3. 使用 <code v-pre>docker inspect --format &#x27;{{json .HostConfig.LogConfig}}&#x27; &lt;容器&gt;</code> 核对实际日志配置。两种固件的默认轮转为 `json-file`、每份 `10m`、最多 `3` 份。已有容器需要按原编排定义重建才能应用新的默认值。应用已有明确的日志驱动或轮转设置时按其自身配置核对。

## 4. containerd 历史布局

```sh
findmnt --mountpoint /userdata -o SOURCE,FSROOT,FSTYPE,OPTIONS
stat -c '%n uid=%u gid=%g mode=%a' / /userdata /userdata/containerd
getfacl -pne / /userdata /userdata/containerd
journalctl -u containerd.service -u docker.service -b
```

管理员在 containerd 命令行或配置文件中指定的独立目录优先。显式目录应已存在、可写且由 root 管理。目录位于已登记的挂载下时，启动脚本要求该挂载实际就绪。若 fstab 使用 UUID 或 PARTUUID，实际设备的标识也须吻合。默认目录同样检查属主、符号链接和有效 ACL。使用单独的磁盘时，应在部署时为 containerd 配置该挂载的启动依赖。只有默认数据路径位于 OverlayFS 时才使用历史回退。使用回退时，`/userdata` 应为可写的 ext4 文件系统根挂载。回退入口与关键父目录由 root 持有，普通身份没有有效写权限。修复旧布局时，管理员先确认数据目录用途，再仅调整报错的受管目录入口、模式位或具体 ACL。保留卷、容器镜像层和其他应用数据的属主。

验证默认直挂、合规回退、已有目录属主异常、非授权 ACL 写权限、只读挂载以及同一挂载点接入错误 UUID 的磁盘。固定 GPT 镜像上的 Docker 与 containerd 分别检查受管目录及挂载。模拟权限失败时，核对 SSH 与工作台仍可用，并在工作台日志中确认失败路径。失败应指出具体路径。修正后重启 containerd 并恢复需要的 Docker 服务，确认引擎仍然能读到原有数据。

记录每个系统的普通账号登录、网页首启、APT 安装及升级模拟、1Panel 前后差异、容器读写、重启和回退验证结果。

### 首刷与升级后的扩容及权限复核

在两套固件分别执行首刷和一次 OTA，使用 `lsblk -b` 对照 `df -h /` 和 `df -h /userdata`，并检查 `journalctl -b -u systemd-growfs-root.service`。共享 ext4 应扩展到 GPT 中 `rootfs` 分区的实际容量，挂载于 `/run/houzzkit/sysroot`。用 `findmnt -o TARGET,SOURCE,FSROOT,FSTYPE,OPTIONS` 核对当前系统来自已确认的部署目录、`/userdata` 来自共享用户目录，且两者使用同一个 ext4。核对 `/userdata` 可写并带有 `nodev,nosuid`，OTA 前后用户目录及数据属主保持一致；系统部署、用户数据与 OTA 暂存共用可用空间，不为它们分别预留固定分区容量。另以 root 拥有、业务组可写的 `/srv` 配置执行备份和还原，核对顶层属组、权限和 ACL 仍使用还原目标的策略，下级文件按归档恢复。
