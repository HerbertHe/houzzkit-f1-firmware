# Houzzkit Force1 固件

面向 HOUZZkit Force1（蓝精灵、Rockchip RK3568）的固件仓库。Ubuntu 24.04 和 Armbian Noble 使用同一套 F1 Rockchip BSP 和 USB 整包刷写流程。两种系统都以 eMMC 为启动和根存储，Armbian 方案支持后续将 Docker 数据迁到 NVMe。

- [下载 GitHub Releases](https://github.com/HerbertHe/houzzkit-f1-firmware/releases)
- [查看 GitHub Actions](https://github.com/HerbertHe/houzzkit-f1-firmware/actions/workflows/firmware.yml)
- [Armbian 可执行适配方案](docs/armbian-adaptation.md)
- [固件权限与 htool 数据维护需求任务表](docs/data-maintenance-tasks.md)
- [第一期用户数据维护方案](docs/user-data-maintenance.md)
- [htool 备份、还原与日志用法](docs/htool-backup-usage.md)
- [第二期 SSD 管理方案](docs/ssd-management.md)
- [在线更新与回滚方案](docs/firmware-update-rollback.md)
- [变更记录](CHANGELOG.md)

| 路径 | 用途 |
| --- | --- |
| [houzzkit-f1-bsp-k6199](houzzkit-f1-bsp-k6199) | Rockchip BSP、U-Boot、Linux 6.1 内核、F1 设备树及刷机工具 |
| [houzzkit-f1-rootfs-ubuntu](houzzkit-f1-rootfs-ubuntu) | Ubuntu 根文件系统快照、元数据和镜像生成脚本 |
| [Ubuntu 工作流](.github/workflows/firmware.yml) | 构建 Ubuntu 24.04 固件 |
| [Armbian 工作流](.github/workflows/firmware-armbian.yml) | 构建 Armbian Noble 固件 |
| [Armbian 根文件系统适配](houzzkit-f1-rootfs-armbian) | 固定上游版本、配置板级用户态和首次启动 |
| [可复用构建工作流](.github/workflows/firmware-build.yml) | 准备依赖、编译 BSP 与 Ubuntu rootfs、打包并上传固件 |

## 下载前先区分镜像

| 文件 | 使用方法 |
| --- | --- |
| `houzzkit-firmware-ubuntu-YYYY_MM_DD[_N].img.zst` | 解压为 `.img` 后使用 Windows RKDevTool 或 macOS RKDevTool 图形界面的整包升级功能 |
| 同名 `.img.zst.part-000`、`.part-001` 等 | 核验每个分卷，按编号合并，再解压 |
| 单独的 `rootfs.img`、`boot.img`、`recovery.img` | BSP 分区镜像，仅用于有对应分区写入说明的维护流程 |
| `houzzkit-firmware-armbian-YYYY_MM_DD[_N].img.zst` | 解压为 `.img` 后，使用相同的 USB OTG 整包流程直刷 eMMC。 |

两种固件的 Release 解压后得到的是 **Rockchip 整包**。不要用 `dd`、磁盘镜像写入器或 `rkdeveloptool wl 0` 将这个文件写入 eMMC。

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

HTTP 80 会跳转到 HTTPS 443，密码仅通过 HTTPS 提交。网页服务监听各网口，首启无配对码，首个成功提交创建账号。设置完成前，请只连接可信网络。注册完成后会锁定，重启后继续保持。两种固件均禁止 `root` 直接通过 SSH 登录。 [首启排查与恢复](docs/htool-first-boot.md)

初始化完成后，SSH 可以使用完成页提供的主机名或 IP。运行 `findmnt -no SOURCE,FSTYPE /` 可核对根分区位于 eMMC。Ubuntu 版本读 `/etc/os-release`；Armbian 的版本与板名读 `/etc/armbian-release`。Armbian 的 NVMe 数据迁移与 Compose 部署见 [适配方案](docs/armbian-adaptation.md)。

### htoold 工作台

首页 `/` 根据设备状态进入 `/welcome` 或 `/login`。完成初始化后，用系统管理员 root 密码在网页登录。已登录时首页显示设备映射，侧栏提供启动检查和固件更新入口。设备映射页可在线绑定 Zigbee 协调器并复制 Compose 配置。启动检查页保留最近三次完整记录。固件更新页支持检查同发行版正式发布，显示当前固件、版本说明和 USB 刷机包下载入口。工作台包含「数据与存储」和「日志」页面。管理员可以下载和还原可移植备份、二次确认后清理还原旧副本或恢复出厂，以及查询、导出和清理受管日志。

Ubuntu 和 Armbian 均预装 Docker 和 Compose v2，1Panel 由用户自行安装。开机时先恢复 Zigbee 设备映射，再启动 Docker。协调器缺失时，等待结束后 Docker 仍可启动。绑定、自启和 1Panel 编排方法见 [Docker 硬件直通指南](docs/docker-hardware-passthrough.md)。

固件提供管理员诊断命令 `houzzkit-system-check`。可在 1Panel 安装前后记录实际挂载、剩余空间和 inode、Docker 数据路径、socket 权限及 daemon 配置摘要。软件安装、权限排查和双镜像实机验收见[固件权限专项验收](docs/firmware-permissions.md)。

两套固件的 Docker 防火墙工具使用 `iptables-nft` 和 `ip6tables-nft`。containerd 优先使用管理员已配置的数据路径。默认数据路径位于 OverlayFS 时，启动脚本会使用独立挂载且可写的 ext4 `/userdata/containerd`。挂载不符合要求时，containerd 会报错并暂停启动。Docker 的 `data-root` 仍由 Docker 自身配置。 [1Panel 安装前的 Docker 验证](docs/docker-hardware-passthrough.md#安装-1panel-前验证-docker)

使用 1Panel v2 官方方式安装后，刷新 htool 工作台即可看到 **1Panel** 菜单。点击右侧外链图标，在新标签打开 1Panel 的安全登录页。链接沿用当前 htool 页面使用的协议和主机名或 IP，仅替换为 1Panel 配置的端口和安全入口路径。htool 默认使用 HTTPS，因此 1Panel 也需要在对应端口提供 HTTPS，并接受当前访问设备的主机名或 IP。未安装 1Panel 时，工作台隐藏菜单。

工作台图标使用 Iconify 收录的 [Lucide](https://icon-sets.iconify.design/lucide/)，随固件离线提供。 [图标许可证](htool/LUCIDE-LICENSE)

工作台的陶土色配色、侧栏和卡片布局参考了 **7Dollar**。 [itsmaiGe/luci-theme-7dollar](https://github.com/itsmaiGe/luci-theme-7dollar)

### 固件更新与 OTA

当前 Ubuntu 和 Armbian 固件通过 USB 整包安装或升级。工作台会按本机发行版检查正式 Release，显示版本和 USB 下载链接。

固定 GPT 配置会在全新 USB 安装时初始化独立的 eMMC `userdata`，并将首启状态、系统身份检查点、用户家目录、SSH/HTTPS 密钥、Zigbee 映射及 Docker 和 containerd 数据放入该分区。`/srv` 和 `/opt/1panel` 仍使用原访问路径，底层数据保存在 `userdata`。Ubuntu 和 Armbian 的默认构建同时打包专用控制分区、独立 Recovery 和试启动确认服务。旧 USB 布局的设备需通过 USB 刷入这一基线，才能在工作台安装后续同发行版的 OTA。 支持新版固件检查逻辑的设备会在工作台显示 USB 下载入口。手动进入 Recovery 且没有 OTA 任务时，设备进入 Rockchip USB Loader，可使用README 中的刷机工具接管，或断电后重新开机。

工作台已支持具备 Recovery OTA 配置的设备进行空间预检、下载续传和暂存清理。清单来自固定 GitHub 仓库的正式 Release，分卷和镜像均做 SHA-256 校验。具备此配置的设备可在工作台确认安装并重启，Recovery 写盘后由正常系统确认试启动。试启动通过工作台 HTTPS、SSH 监听、管理网络和容器运行时配置及挂载检查后才确认。确认记录写入后才启动 Docker 和 containerd。若容器的数据或 Compose 文件仍在待覆盖的根分区，OTA 会在预检中列出相关路径并暂停。工作台会推送检查、下载字节数、校验和重启状态。用户可离开页面，下载继续在后台进行。升级时设备会自动重启，已打开的工作台会自动重连。重新登录后可查看确认或回滚结果。后续 OTA 保留 userdata 中的数据和设备凭据，并恢复支持的 Docker 镜像源、代理、DNS、地址池与日志选项。试启动会复核升级前存在的管理地址、默认路由和可用 DNS。首刷和 OTA 刷入的 ext4 根文件系统在启动时扩到固定 GPT 根分区的边界。手动安装的 APT 软件和其他未受管的根分区配置需在升级后恢复。兼容的 1Panel v2 ARM64 原生安装可随 OTA 恢复原版本的程序和服务。程序恢复完成后沿用原有面板数据及服务启用状态。工作台显示兼容性和恢复结果，也可单独重试。恢复出厂的预览会列出受管 1Panel 的安装和数据清理范围，完成后可用官方安装器重新安装。OTA 发现自定义宿主机防火墙配置或正在运行的受检防火墙服务时会暂停，并指出具体配置或服务。OTA 下载前会报告受管账号和网络配置问题。Recovery 保留对 Netplan、systemd-networkd 和 systemd-resolved 配置的修改，试启动核对原有管理网口地址。维护日志和最近三次硬件启动报告会跨 OTA 保留。Ubuntu 与 Armbian 成品的 USB 首刷、在线安装及断电回滚需在 F1 上实测。 [固件更新与回滚方案](docs/firmware-update-rollback.md)

### GitHub Actions

- **Ubuntu** 使用仓库中的 Ubuntu 24.04 ARM64 根文件树。**Armbian** 则由固定版本的官方 Build Framework 生成 Noble ARM64 Minimal 用户态，然后加入 F1 的固件文件、首启配置和相匹配的 BSP 内核模块。
- 共享构建使用 F1 BSP 生成 boot、Recovery、U-Boot、分区表和 Rockchip `update.img`。两种固件共享包清单、镜像头、压缩校验和发布逻辑。
- 推送到 `main` 或更新目标为 `main` 的 PR 时，某发行版的 rootfs、构建脚本或专属工作流改动触发对应构建。共享 BSP、htool 和共享工作流改动触发两种构建。只改根 README、`docs/` 或版权文件会跳过，`main` 也可手动触发。
- `main` 是正式发布分支。推送触发的固件构建成功后自动发布正式版，变更记录按提交到 `main` 的北京时间日期归档。同仓库 PR 发布预发行版，Fork PR 可下载 Actions 构建产物。两种固件分别按工作流启动时的北京时间编号，同仓库 PR 和正式版共用当日序号。重跑同一工作流沿用原编号，镜像内的 `/etc/houzzkit-firmware.json` 与 Release 中的版本记录一致。历史版本仍可按原名称下载。以 Armbian 为例，当天第一个是 `houzzkit-firmware-armbian-2026_11_26`，第二个加 `_1`。

- 镜像版本记录包含 GitHub Actions 运行编号、实际打包的 BSP 内核版本、分区布局标识和分区模板的 SHA-256。当前布局标识为 `rockchip-gpt-single-rootfs-v1`。打包按镜像大小调整分区时，模板校验值仍标识构建输入。
- Ubuntu 和 Armbian 可并行构建与发布正式版。请在 Releases 中按设备当前发行版下载。GitHub 的 Latest 仅用于仓库页面展示，标记更新失败只产生告警。标记按日期和数字序号选出，两种固件同一天同序号时优先 Armbian。工作台按设备发行版选择具体版本及下载文件。

## APT 软件源

两种镜像默认使用清华 TUNA 的 Ubuntu Ports 源，Armbian 另使用 TUNA 的 Armbian 仓库。镜像保留发行版软件包签名校验。F1 的内核、DTB 和 U-Boot 随固件更新，APT 配置阻止通用启动包替换它们，普通系统包仍可更新。

如果需要直接从 Ubuntu 官方接收安全更新，编辑 `/etc/apt/sources.list.d/ubuntu.sources`，只将 `Suites: noble-security` 所在段落的 `URIs` 改为 `https://ports.ubuntu.com/ubuntu-ports/`，再运行 `sudo apt update`。

## 许可证

**Copyright (C) 2026 Herbert He <Herbert.He0229@gmail.com>**

Herbert He 在本项目中的原创贡献按 [GNU GPL v3](LICENSE) 发布，另有文件级声明的从其声明。第三方 BSP、Linux、U-Boot、Ubuntu 软件包和工具保留各自的版权与许可。见 [版权声明](COPYRIGHT)。
