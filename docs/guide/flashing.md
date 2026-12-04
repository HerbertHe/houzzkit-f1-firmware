# Windows 与 macOS 刷机

Ubuntu 和 Armbian 都通过 USB 写入设备自带的 eMMC。请先备份现有数据，再选择下面对应电脑系统的步骤。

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
2. 将用户配置、已安装的软件清单和应用数据备份到电脑或外部存储。整包升级可能重写分区及清除数据，刷机前先核对外部备份。保证设备独立供电，并用能传数据的 USB 线将 F1 的 OTG 口接到电脑。板级说明标注为下方 USB 口。 [用户数据维护方案](../development/data-requirements.md)
3. 进入 Rockchip 模式。现有系统可启动时，按住 **RECOVERY**，点按 **RESET**，等待约 5 秒再松开 RECOVERY，进入 **LOADER**。空盘或无法启动时，按住板上的 **MASKROM** 键，点按 RESET，再松开 MASKROM。
4. 工具出现多个 Rockchip 设备时先核对或断开其他设备。刷写过程中保持电源和 USB 连接。

按键、OTG 接口位置和 Windows 界面截图见 [HOUZZkit 原版固件烧录指南](https://yinbaiyuan.github.io/firmware/firmware.html#%E5%9B%BA%E4%BB%B6%E7%83%A7%E5%BD%95)。

## Windows 刷机（RKDevTool on Windows）

建议使用 Windows x64，仓库内的 RockUSB 驱动归档提供 x64 和 x86 驱动。下载 [DriverAssitant v5.12](https://github.com/HerbertHe/houzzkit-f1-firmware/blob/main/houzzkit-f1-bsp-k6199/tools/windows/DriverAssitant_v5.12.zip) 和 [RKDevTool v3.19](https://github.com/HerbertHe/houzzkit-f1-firmware/blob/main/houzzkit-f1-bsp-k6199/tools/windows/RKDevTool_Release_v3.19.zip)，分别解压。原作者的截图使用 v2.86，本仓库提供 v3.19。以管理员身份运行 `DriverInstall.exe` 安装驱动，并准备 [官方 Zstandard Windows 命令行程序](https://github.com/facebook/zstd/releases)，将 `zstd.exe` 放在下载目录或加入 PATH。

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

下载并完整解压 BSP 自带的 [Rockchip Upgrade Tool v2.13 for macOS](https://github.com/HerbertHe/houzzkit-f1-firmware/blob/main/houzzkit-f1-bsp-k6199/tools/mac/upgrade_tool/upgrade_tool_v2.13_for_mac.zip)，让 `upgrade_tool` 与 `config.ini` 保持在一起。确认识别到一台 Rockchip 设备后再执行整包升级。把示例中的工具目录和镜像路径改成实值。

```sh
cd "$HOME/Downloads/upgrade_tool_v2.13_for_mac"
chmod u+x ./upgrade_tool
./upgrade_tool ld
sudo ./upgrade_tool uf "$HOME/Downloads/实际固件名称.img"
```

如果枚举不到设备，先确认 F1 进入了正确模式、USB 线支持传输数据，并尝试直连电脑。若 `uf` 报告包格式或 loader 不兼容，保留错误输出，改用上面的 Windows 整包升级路径。
