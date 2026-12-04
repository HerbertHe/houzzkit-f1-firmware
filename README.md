# Houzzkit Force1 固件

面向 HOUZZkit Force1（蓝精灵、Rockchip RK3568）的固件仓库。Ubuntu 24.04 和 Armbian Noble 使用同一套 F1 Rockchip BSP 和 USB 整包刷写流程。两种系统都从 eMMC 启动，系统部署和用户数据共享 eMMC 上的 ext4。工作台已能读取 NVMe 状态，SSD 初始化和 Docker 迁移仍是后续计划。

- [下载 GitHub Releases](https://github.com/HerbertHe/houzzkit-f1-firmware/releases)
- [查看 GitHub Actions](https://github.com/HerbertHe/houzzkit-f1-firmware/actions/workflows/firmware.yml)
- [Armbian 可执行适配方案](docs/armbian-adaptation.md)
- [固件权限与 htool 数据维护需求任务表](docs/data-maintenance-tasks.md)
- [第一期用户数据维护方案](docs/user-data-maintenance.md)
- [htool 备份、还原与日志用法](docs/htool-backup-usage.md)
- [目录式 OTA 使用与验收](docs/directory-ota.md)
- [网页 Recovery](docs/recovery-web.md)
- [第二期 SSD 管理计划](docs/ssd-management.md)
- [固定分区 OTA 历史设计](docs/firmware-update-rollback.md)
- [变更记录](CHANGELOG.md)

| 路径 | 用途 |
| --- | --- |
| [houzzkit-f1-bsp-k6199](houzzkit-f1-bsp-k6199) | Rockchip BSP、U-Boot、Linux 6.1 内核、F1 设备树及刷机工具 |
| [houzzkit-f1-rootfs-ubuntu](houzzkit-f1-rootfs-ubuntu) | Ubuntu 根文件系统快照、元数据和镜像生成脚本 |
| [Ubuntu 工作流](.github/workflows/firmware.yml) | 构建 Ubuntu 24.04 固件 |
| [Armbian 工作流](.github/workflows/firmware-armbian.yml) | 构建 Armbian Noble 固件 |
| [Armbian 根文件系统适配](houzzkit-f1-rootfs-armbian) | 固定上游版本、配置板级用户态和首次启动 |
| [可复用构建工作流](.github/workflows/firmware-build.yml) | 准备依赖、编译 BSP、组装所选发行版 rootfs、打包并上传固件 |

## 下载前先区分镜像

| 文件 | 使用方法 |
| --- | --- |
| `houzzkit-firmware-ubuntu-YYYY_MM_DD[_N].img.zst` | 解压为 `.img` 后使用 Windows RKDevTool 或 macOS RKDevTool 图形界面的整包升级功能 |
| `houzzkit-firmware-armbian-YYYY_MM_DD[_N].img.zst` | 解压为 `.img` 后，使用相同的 USB OTG 整包流程直刷 eMMC。 |
| 同名 `.img.zst.part-000`、`.part-001` 等 | 核验每个分卷，按编号合并，再解压 |
| `manifest.json` 和 `firmware-ota.tar.zst` 或同名前缀的全部分卷 | 工作台在线升级自动获取。离线网页 Recovery 可同时选择清单和全部文件 |
| 同版本 `.recovery.tar`（若 Release 提供） | 在网页 Recovery 单文件上传 |
| 单独的 `rootfs.img`、`boot.img`、`recovery.img` | BSP 分区镜像，仅用于有对应分区写入说明的维护流程 |

两种固件的 USB 刷机镜像解压后得到 **Rockchip 整包**。不要用 `dd`、磁盘镜像写入器或 `rkdeveloptool wl 0` 将这个文件写入 eMMC。

## 刷机前准备

1. 从同一个 Release 下载所有镜像文件和同名 `.sha256`。需要稳定版本时选正式 Release。
2. 将用户配置、已安装的软件清单和应用数据备份到电脑或外部存储。整包升级可能重写分区及清除数据，刷机前先核对外部备份。保证设备独立供电，并用能传数据的 USB 线将 F1 的 OTG 口接到电脑。板级说明标注为下方 USB 口。 [用户数据维护方案](docs/user-data-maintenance.md)
3. 进入 Rockchip 模式。现有系统可启动时，按住 **RECOVERY**，点按 **RESET**，等待约 5 秒再松开 RECOVERY，进入 **LOADER**。空盘或无法启动时，按住板上的 **MASKROM** 键，点按 RESET，再松开 MASKROM。
4. 工具出现多个 Rockchip 设备时先核对或断开其他设备。刷写过程中保持电源和 USB 连接。

按键、OTG 接口位置和 Windows 界面截图见 [HOUZZkit 原版固件烧录指南](https://yinbaiyuan.github.io/firmware/firmware.html#%E5%9B%BA%E4%BB%B6%E7%83%A7%E5%BD%95)。

## Windows 刷机（RKDevTool on Windows）

建议使用 Windows x64，仓库内的 RockUSB 驱动归档提供 x64 和 x86 驱动。下载 [DriverAssitant v5.12](houzzkit-f1-bsp-k6199/tools/windows/DriverAssitant_v5.12.zip) 和 [RKDevTool v3.19](houzzkit-f1-bsp-k6199/tools/windows/RKDevTool_Release_v3.19.zip)，分别解压。原作者的截图使用 v2.86，本仓库提供 v3.19。以管理员身份运行 `DriverInstall.exe` 安装驱动，并准备 [官方 Zstandard Windows 命令行程序](https://github.com/facebook/zstd/releases)，将 `zstd.exe` 放在下载目录或加入 PATH。

在由下载文件组成的目录中打开 PowerShell，把示例名称替换成实际 Release 的完整名称。下面的脚本会先核验校验文件中列出的每个资产，再按编号合并分卷并解压。已有同名结果时请先移走旧文件。

```powershell
$base = 'houzzkit-firmware-ubuntu-2026_11_26'
$archive = "$base.img.zst"
$zstd = if (Test-Path -LiteralPath '.\zstd.exe') { '.\zstd.exe' } else { 'zstd.exe' }
$ErrorActionPreference = 'Stop'

$verified = @(Get-Content -LiteralPath "$base.sha256" | ForEach-Object {
    if ($_ -notmatch '^([0-9a-fA-F]{64})\s+\*?(.+)$') {
        throw "无效的校验记录：$_"
    }
    $expected, $name = $Matches[1], $Matches[2]
    $actual = (Get-FileHash -Algorithm SHA256 -LiteralPath $name).Hash
    if ($actual -ne $expected) { throw "校验失败：$name" }
    $name
})
if ($verified.Count -eq 0) { throw '校验文件为空' }

$parts = @($verified | Where-Object { $_ -like "$archive.part-*" } | Sort-Object |
    ForEach-Object { Get-Item -LiteralPath $_ })
if ($parts.Count -gt 0) {
    $output = [IO.File]::Open((Join-Path $PWD.Path $archive), [IO.FileMode]::CreateNew)
    try {
        foreach ($part in $parts) {
            $inputFile = $part.OpenRead()
            try { $inputFile.CopyTo($output) } finally { $inputFile.Dispose() }
        }
    } finally {
        $output.Dispose()
    }
} elseif ($archive -notin $verified) {
    throw '校验文件中没有要解压的镜像'
}
& $zstd -d $archive -o "$base.img"
if ($LASTEXITCODE -ne 0) { throw '固件解压失败' }
```

1. 打开 `RKDevTool.exe`，按上面的步骤将 F1 切到刷机模式。状态栏应显示已发现一个 LOADER 或 MASKROM 设备。若没有识别，在设备管理器确认设备使用 RockUSB 驱动，然后重新连接。
2. 切到 **升级固件（Upgrade Firmware）** 页，点击 **固件（Firmware）**，选择解压后的 `.img`。原版教程中的 `FULL` 是原厂文件名标识。本仓库的 `houzzkit-firmware-ubuntu-….img` 已是整包，可以直接选中。
3. 等待固件信息显示后点击 **升级（Upgrade）**。以工具日志报告完成为准，等待设备自动重启。

## macOS 刷机

先使用 Homebrew 安装 [zstd](https://formulae.brew.sh/formula/zstd)，将 Release 固件核验并解压为 `.img`。这一步适用于图形界面和命令行两种刷写方式。

```sh
brew install zstd
```

在下载目录中核验并解压，先把 `base` 改成实际 Release 名。

```sh
base='houzzkit-firmware-ubuntu-2026_11_26'
shasum -a 256 -c "$base.sha256"
```

只有校验全部通过时才继续。如果下载的是分卷，先执行合并命令。编号从 `000` 开始并固定宽度，通配符按文件名顺序读取。已有同名合并结果时移走旧文件再执行。

```sh
# 仅在下载的是分卷时执行这一行
( set -C; LC_ALL=C; export LC_ALL; cat "$base.img.zst".part-* > "$base.img.zst" )
zstd -d "$base.img.zst" -o "$base.img"
```

### 图形界面（第三方 RKDevTool）

1. 从 [hiifong/rkdevtool Releases](https://github.com/hiifong/rkdevtool/releases) 下载正式发布的 macOS Universal `.dmg`，安装到“应用程序”。正式包面向 Intel 与 Apple Silicon。
2. 用 OTG 数据线接入 F1，按前述步骤进入 LOADER 或 MASKROM。在界面中确认已选中 F1。
3. 打开 **升级固件（Upgrade Firmware）**，选择刚解压的 Rockchip 整包 `.img`，执行升级。等待进度和日志确认完成，再等待设备重启。
4. 第三方项目文档声明支持 Rockchip `update.img` 整包写入。本仓库尚未完成 F1 真机验证；若工具无法识别镜像或写入失败，可用下方 Rockchip 命令行工具或 Windows RKDevTool。 [第三方 RKDevTool 文档](https://github.com/hiifong/rkdevtool#readme)

### 命令行（Rockchip Upgrade Tool）

下载并完整解压 BSP 自带的 [Rockchip Upgrade Tool v2.13 for macOS](houzzkit-f1-bsp-k6199/tools/mac/upgrade_tool/upgrade_tool_v2.13_for_mac.zip)，让 `upgrade_tool` 与 `config.ini` 保持在一起。确认识别到一台 Rockchip 设备后再执行整包升级。把示例中的工具目录和镜像路径改成实值。

```sh
cd "$HOME/Downloads/upgrade_tool_v2.13_for_mac"
chmod u+x ./upgrade_tool
./upgrade_tool ld
sudo ./upgrade_tool uf "$HOME/Downloads/实际固件名称.img"
```

如果枚举不到设备，先确认 F1 进入了正确模式、USB 线支持传输数据，并尝试直连电脑。若 `uf` 报告包格式或 loader 不兼容，保留错误输出，改用上面的 Windows 整包升级路径。

## 首次启动与构建

### 网页首启

Ubuntu 和 Armbian 共用随系统常驻的 [htoold](htool) 工作台和首启向导，无需接 HDMI。

1. 将 F1 接入可信的局域网，电脑接入同一网络。打开 `https://houzzkit.local`。如果网络不支持 mDNS，可在路由器中查到 F1 的 DHCP 地址，再用该 IP 加 `:443` 访问。
2. 没有 DHCP 时，可网线直连。将电脑的直连网口设为 `192.168.55.2/24`，网关留空，再打开 `https://192.168.55.1:443`。设备生成自签名 HTTPS 证书，在确认设备身份后处理浏览器提示。
3. 在第一步为 `root` 设置管理员密码，第二步创建普通用户。完成页会给出 SSH 命令和工作台入口。用普通用户的密码登录，需要管理权限时执行 `su -` 并输入管理员密码。

两种固件首次启动会生成各自的系统身份和 SSH 主机密钥。板载双网口由 systemd-networkd 管理并使用 DHCP，管理口保留直连地址。

可在工作台「网络」配置板载 Wi-Fi。设备重启后重连已保存的网络，有线默认路由优先。首次无网络可通过管理口直连 `192.168.55.1`。 [Wi-Fi 配置和实机验收](docs/workbench-wifi.md)

HTTP 80 会跳转到 HTTPS 443，密码仅通过 HTTPS 提交。网页服务监听各网口，首启无配对码，首个成功提交创建账号。设置完成前，请只连接可信网络。注册完成后会锁定，重启后继续保持。两种固件均禁止 `root` 直接通过 SSH 登录。 [首启排查与恢复](docs/htool-first-boot.md)

初始化完成后，SSH 可以使用完成页提供的主机名或 IP。目录式 OTA 镜像可用 `findmnt -no SOURCE,FSTYPE --mountpoint /run/houzzkit/sysroot` 核对共享 ext4 的底层 eMMC。Ubuntu 版本读 `/etc/os-release`，Armbian 的版本与板名读 `/etc/armbian-release`。 [Armbian Compose 部署示例](docs/armbian-adaptation.md#应用配置)

### htoold 工作台

首页 `/` 根据设备状态进入 `/welcome` 或 `/login`。登录页显示「欢迎回来」，使用系统管理员 root 密码。桌面侧栏常显，手机端通过右上角菜单图标展开导航和「退出登录」。

- 「硬件状态」在一张总览内显示网口、系统资源、存储和 Zigbee。已连接且取得地址的网口会显示 IP。Zigbee 使用固定串口 `/dev/ttyUSB0`，可按需展开设备详情和 Compose 硬件直通。
- 「启动检查」保留最近三次完整记录。「容器状态」以卡片显示 Docker 容器，点「日志」在弹窗读取最近 200 行日志。
- 「数据与存储」的「外部存储」用横条显示 TF 卡与 U 盘分区容量，支持按分区挂载和一键卸载整盘。该页面也显示 eMMC 分区和占用。两版共用板载蓝牙驱动、固件和 BlueZ。 [使用与验收](docs/removable-media.md)
- 「数据与存储」还提供备份、还原、维护任务、清理旧副本及恢复出厂。「日志」提供查询、导出和清理受管记录。 [备份、还原与日志用法](docs/htool-backup-usage.md)
- 「固件更新」提供「检查更新」「版本详情」及在线更新操作。 [目录式 OTA 使用与验收](docs/directory-ota.md)

Ubuntu 和 Armbian 均预装 Docker 和 Compose v2，1Panel 由用户自行安装。开机时先检查 Zigbee 固定串口，再启动 Docker。串口缺失时，等待结束后 Docker 仍可启动。设备直通、自启和 1Panel 编排方法见 [Docker 硬件直通指南](docs/docker-hardware-passthrough.md)。

固件提供管理员诊断命令 `houzzkit-system-check`。可在 1Panel 安装前后记录实际挂载、剩余空间和 inode、Docker 数据路径、socket 权限及 daemon 配置摘要。软件安装、权限排查和双镜像实机验收见[固件权限专项验收](docs/firmware-permissions.md)。

两套固件使用 `iptables-nft` 和 `ip6tables-nft`。当前目录式 OTA 镜像默认将 Docker 和 containerd 的持久数据分别存放在 `/userdata/docker`、`/userdata/containerd`。部署前可用 `docker info --format "{{.DockerRootDir}}"` 核对实际 Docker 路径。 [1Panel 安装前的 Docker 验证](docs/docker-hardware-passthrough.md#安装-1panel-前验证-docker)

硬件数据、维护任务和容器状态通过 WebSocket 更新。Force1 状态灯根据本机 HTTPS 工作台是否就绪点亮，硬件看门狗由 systemd 独立管理。两种固件在板载双网口上采用相同的 IRQ 与 RPS 分配。 [运行状态与验收](docs/workbench-live-status.md)

工作台的「串口助手」支持 J22 上的两路 RS232 和一路 RS485，通过 WebSocket 实时收发文本与 HEX，显示毫秒时间戳及独立的 TX/RX 字节数。 [引脚、Zigbee 接口和使用方法](docs/serial-assistant.md)

使用 1Panel v2 官方方式安装后，刷新 htool 工作台即可看到 **1Panel** 菜单。点击右侧外链图标，在新标签打开 1Panel 的安全登录页。链接沿用当前工作台的主机名或 IP，使用 1Panel 设置的端口和安全入口。1Panel 默认通过 HTTP 访问，开启面板 SSL 后使用 HTTPS。未安装 1Panel 时，工作台隐藏菜单。

工作台图标使用 Iconify 收录的 [Lucide](https://icon-sets.iconify.design/lucide/)，随固件离线提供。 [图标许可证](htool/LUCIDE-LICENSE)

串口助手使用 Gorilla WebSocket。 [依赖许可证](htool/GORILLA-WEBSOCKET-LICENSE)

工作台的陶土色配色、侧栏、卡片和登录页布局参考了 **7Dollar**。 [itsmaiGe/luci-theme-7dollar](https://github.com/itsmaiGe/luci-theme-7dollar)

### 固件更新与 OTA

首次安装 OTA 固件时，请按上面的刷机指引，用 USB 刷入对应发行版的整包。**整包刷机会清除设备原有数据。** 刷入首版并完成工作台初始化后，后续版本可在工作台的 **固件更新** 中安装。工作台按本机发行版、板型和磁盘布局检查正式 Release。找到兼容版本后，可依次检查升级空间、下载或续传，再安装并重启。

「更新连接设置」可保存 ghproxy 的 HTTPS 前缀，留空直连 GitHub。版本检查、设备在线下载和页面的固件资产下载链接使用该前缀。 [目录式 OTA 操作](docs/directory-ota.md)

两种固件均使用同一个 eMMC ext4 文件系统存放系统部署和 `/userdata`。OTA 先检查可用空间和 inode，再下载、校验并解包候选部署。试启动通过管理网络、HTTPS、SSH 和容器运行时检查后才确认。确认后清理旧部署及下载文件，失败时启动上一版并清理候选部署。升级期间工作台显示进度，设备重启后页面自动重连。

同布局 OTA 保留 root 和用户凭据、设备密钥、家目录、受管网络配置及 Docker 持久数据。升级前会列出需要调整的容器挂载、Compose 文件和宿主配置。手动安装的 APT 软件需在升级后重新安装。符合兼容条件的 1Panel v2 ARM64 原生安装沿用原有面板数据及服务状态。 [目录 OTA 使用与验收](docs/directory-ota.md)

### 网页 Recovery

断开 USB 刷机线，用设备恢复键进入独立 Recovery。电脑直连管理网口，等待 DHCP 分配地址后打开 `http://192.168.55.1/`。页面可上传同发行版 Release 提供的 `.recovery.tar`，也可同时选择 `manifest.json` 与全部 `firmware-ota` 文件。支持重装当前版本，保留共享的 `/userdata`。恢复后请按工作台提示重新安装自行安装的程序并沿用原数据路径。支持该入口的 Recovery 随 USB 整包安装。 [网页恢复步骤](docs/recovery-web.md)

### GitHub Actions

- **Ubuntu** 使用仓库中的 Ubuntu 24.04 ARM64 根文件树。**Armbian** 则由固定版本的官方 Build Framework 生成 Noble ARM64 Minimal 用户态，然后加入 F1 的固件文件、首启配置和相匹配的 BSP 内核模块。
- 共享构建使用 F1 BSP 生成 boot、Recovery、U-Boot、分区表和 Rockchip `update.img`。两种固件共享包清单、镜像头、压缩校验和发布逻辑。
- 推送到 `main` 或更新目标为 `main` 的 PR 时，某发行版的 rootfs、构建脚本或专属工作流改动触发对应构建。共享 BSP、htool 和共享工作流改动触发两种构建。Armbian 同时依赖 Ubuntu 文件树内复用的固件文件和两份串口 udev 规则。只改根 README、`docs/` 或版权文件会跳过，`main` 也可手动触发。
- `main` 是正式发布分支。推送触发的成功构建自动发布正式版。在 `main` 手动构建时可选择 `publish` 发布正式版。未选择 `publish` 的手动构建仅上传 Actions 产物。变更记录按提交到 `main` 的北京时间日期归档。同仓库 PR 发布预发行版，Fork PR 可下载 Actions 构建产物。两种固件分别按工作流启动时的北京时间编号，同仓库 PR 和正式版共用当日序号。重跑同一工作流沿用原编号，镜像内的 `/etc/houzzkit-firmware.json` 与 Release 中的版本记录一致。历史版本仍可按原名称下载。以 Armbian 为例，当天第一个是 `houzzkit-firmware-armbian-2026_11_26`，第二个加 `_1`。

- 镜像版本记录包含 GitHub Actions 运行编号、实际打包的 BSP 内核版本、分区布局标识和分区模板的 SHA-256。首发布局标识为 `rockchip-gpt-directory-ota-v2`，模板校验值标识打包使用的分区模板。
- Ubuntu 和 Armbian 可并行构建与发布正式版。请在 Releases 中按设备当前发行版下载。GitHub 的 Latest 仅用于仓库页面展示，标记更新失败只产生告警。标记按日期和数字序号选出，两种固件同一天同序号时优先 Armbian。工作台按设备发行版选择具体版本及下载文件。

## APT 软件源

两种镜像默认使用清华 TUNA 的 Ubuntu Ports 源，Armbian 另使用 TUNA 的 Armbian 仓库。Armbian 的 Actions 构建会先探测可用的直连镜像，成品仍写入 TUNA 配置。镜像保留发行版软件包签名校验。F1 的内核、DTB 和 U-Boot 随固件更新，APT 配置阻止通用启动包替换它们，普通系统包仍可更新。

如果需要直接从 Ubuntu 官方接收安全更新，编辑 `/etc/apt/sources.list.d/ubuntu.sources`，只将 `Suites: noble-security` 所在段落的 `URIs` 改为 `https://ports.ubuntu.com/ubuntu-ports/`，再运行 `sudo apt update`。

## 许可证

**Copyright (C) 2026 Herbert He <Herbert.He0229@gmail.com>**

Herbert He 在本项目中的原创贡献按 [GNU GPL v3](LICENSE) 发布，另有文件级声明的从其声明。第三方 BSP、Linux、U-Boot、Ubuntu 软件包和工具保留各自的版权与许可。见 [版权声明](COPYRIGHT)。
