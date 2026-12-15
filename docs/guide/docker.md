# F1 的 Docker 硬件直通

Ubuntu 和 Armbian 都预装 Docker 和 Compose v2。1Panel 由用户自行安装。在 htoold 工作台确认固定端口已就绪后，可通过 1Panel 部署或管理 Zigbee2MQTT。

## 安装 1Panel 前验证 Docker

安装前后运行 `houzzkit-system-check` 并比对输出。1Panel 沿用固件的宿主 Docker 和 Compose，面板的安装与应用管理使用管理员权限。使用已有容器时，用 `docker inspect` 核对其实际日志轮转。完整流程见[固件权限专项验收](../development/permissions.md#_3-1panel-前后对照和容器数据验收)。

在 F1 的管理员终端执行以下命令，先确认宿主机的容器服务和桥接网络可用。

```bash
systemctl is-active containerd.service docker.service
docker info --format 'Server={{.ServerVersion}} Root={{.DockerRootDir}} Driver={{.Driver}}'
docker compose version
iptables --version
ip6tables --version
```

两条 iptables 命令的版本应显示 `nf_tables`。可用 `docker network create --driver bridge houzzkit-network-check` 验证创建网络，成功后用 `docker network rm houzzkit-network-check` 清理本次创建的网络。

- Docker 服务不可用时，先查看 `journalctl -u containerd.service -u docker.service -b`。如果日志提示 OverlayFS 或 `/userdata`，用 `findmnt --mountpoint /userdata -o SOURCE,FSTYPE,OPTIONS` 核对是否独立挂载为可写 ext4。
- Docker CLI 可正常连接，但 1Panel 显示 Docker 不可用时，核对 1Panel 管理的是同一个宿主 Docker。容器方式安装时，按实际 1Panel 配置核对 Docker socket 的映射与访问权限。

## 安装 1Panel 并保留 Docker 配置

Ubuntu 和 Armbian 都带有预装的 Docker 和 Compose。安装前先确认上面的 Docker 检查显示 `Root=/userdata/docker`。在 F1 上用 SSH 登录后执行 `su -` 切换到 root，再按 [飞致云 1Panel 在线安装说明](https://docs.fit2cloud.com/1panel/installation/online-installation/) 安装。

以下命令使用官方 v2 安装脚本，保留宿主 Docker 和现有配置，并继续按交互提示设置面板账号、端口和安全入口。

```bash
installer=$(mktemp)
curl -fsSL https://resource.fit2cloud.com/1panel/package/v2/quick_start.sh -o "$installer" &&
  PANEL_INSTALL_DOCKER=n \
  PANEL_CONFIGURE_ACCELERATOR=n \
  PANEL_REPLACE_DAEMON_JSON=n \
  bash "$installer"
rm -f -- "$installer"
```

安装器如果询问是否安装 Docker、配置镜像加速或替换现有 `daemon.json`，均选「否」。需要加速镜像拉取时，安装后可在已有的 `/etc/docker/daemon.json` 中修改 `registry-mirrors`，保留 `data-root`、`log-driver`、`log-opts` 等已有字段。安装完后核对运行目录和配置：

```bash
docker info --format 'DockerRootDir={{.DockerRootDir}}'
grep -nE '"(data-root|log-driver|log-opts)"' /etc/docker/daemon.json
docker ps -a
docker volume ls
```

## 救援 Docker 目录和日志配置

1Panel 安装器如果覆盖了整个 `daemon.json`，可能会丢掉 `data-root`、`log-driver` 和 `log-opts`。Docker 重启后可回到 `/var/lib/docker`，OTA 也可能报告「OTA 要求 Docker data-root 为 /userdata/docker」或「OTA 无法保留 Docker 默认配置项 log-driver 的删除」。先备份关键应用数据。现有容器可能在新旧两个目录里分别有副本，直接还原 `daemon.json.1panel_bak` 会让 Docker 切回旧数据。

从本站下载 [Docker 配置救援脚本](https://houzzkit.ibert.me/tools/houzzkit-restore-docker.sh)。可以先在 Mac 下载，再用 SSH 传到 F1。把示例中的 `herbert` 换成 F1 的登录用户。

```bash
curl -fsSLO https://houzzkit.ibert.me/tools/houzzkit-restore-docker.sh
scp houzzkit-restore-docker.sh herbert@houzzkit.local:~/
ssh herbert@houzzkit.local
printf '救援脚本位置：%s/houzzkit-restore-docker.sh\n' "$HOME"
su -
```

在 F1 的 root 终端执行下列命令，将脚本路径替换为上一步输出的路径。

```bash
script=/userdata/home/herbert/houzzkit-restore-docker.sh
bash -n "$script" && bash "$script"
docker info --format 'DockerRootDir={{.DockerRootDir}}'
docker ps -a
docker volume ls
systemctl is-active docker.service containerd.service
```

- Docker 已使用 `/userdata/docker` 时，脚本从本机的 `/etc/htool/ota-docker-defaults.json` 补齐缺项，保留镜像源。此操作不重启 Docker。已有容器的日志策略仍以各自创建时的配置为准。
- Docker 实际使用 `/var/lib/docker` 时，脚本先检查空间，然后暂停 1Panel 和容器，停机复制并校验 Docker 数据，再切换路径和恢复服务。需预留空间同时保留源目录、旧目标目录和复制品。脚本会保留旧目录以及 `/userdata/.docker-root-migration.*` 下的备份和日志。containerd 的数据目录保持原样。
- 脚本遇到自定义启动参数、非预期目录或不能安全合并的配置时会停止。若提示需要 `rsync`，在发行版的软件源安装后重试。
- 确认容器、卷和应用工作正常后，回到工作台点「下载或续传」重新执行 OTA 预检。

应用受管存储、配置修复和升级后恢复的后续需求见 [OTA 受管修复实施方案](../roadmap/managed-ota-repair.md)。

## 确认 Zigbee 串口

登录 htoold 后，在「硬件状态」查看固定串口 `/dev/ttyUSB0` 是否就绪。该路径与 HOUZZKitOS 2.0.0 一致，由 Linux 枚举。更新现有编排时，请同时调整 Compose 的设备映射和 Zigbee2MQTT 的 `serial.port`。

若连接多个 USB 串口设备，检查 `/dev/ttyUSB0` 的 USB 身份，确认该编号由预期的协调器占用。J22 的两路 RS232 和一路 RS485 可在串口助手中独立调试。 [原厂端口和 J22 引脚](serial.md)

## 在 1Panel 编辑 Compose

在 1Panel 的容器编排里，将下方配置合并到现有的 Zigbee2MQTT 服务。保留项目原有的镜像、网络和持久卷设置。已有重启策略时保留原值，若原值是 `no`，需要自启时才改为 `unless-stopped`。

```yaml
services:
  zigbee2mqtt:
    restart: unless-stopped
    devices:
      - "/dev/ttyUSB0:/dev/ttyUSB0:rw"
```

Zigbee2MQTT 的 `configuration.yaml` 中设置容器内路径 `serial.port: /dev/ttyUSB0`，`serial.adapter` 使用对应设备的协议。单个协调器交给 Zigbee2MQTT 独占，Home Assistant 通过 MQTT 接入。非 root 容器需通过 `group_add` 加入宿主机设备节点对应的数值 GID。可用 `stat -Lc '%g %A' /dev/ttyUSB0` 核对设备权限。

Ubuntu 和 Armbian 共用串口规则，`ttyUSB*` 和 `tty[0-9]*` 的 udev 权限均为 `0666`。

## 开机自启

Docker 等待 `htool-hardware.service` 首次检查固定串口。硬件枚举较慢时最多等待约 10 秒，随后 Docker 继续启动。设备就绪时，Docker 按原重启策略恢复容器。`unless-stopped` 保留手动停止的状态。完整的硬件启动报告在后台单独生成。

协调器如果晚于 Docker 就绪，请等待工作台显示「宿主机设备已就绪」，再从 1Panel 启动 Zigbee2MQTT。

## 拔插、更换和排查

- 拔出设备后工作台显示未连接。重新插入后先让应用重连。容器未恢复时，在 1Panel 中重建对应服务并保留 Compose 和持久目录。切换到新协调器之前，先备份 Zigbee 网络和配对数据。
- 核对宿主机 `/dev/ttyUSB0`、容器内 `/dev/ttyUSB0` 以及应用选择的协议。
- Zigbee 未就绪时，Docker、1Panel、Mosquitto 和其他 Home Assistant 集成仍可运行。宿主机诊断可查看 `journalctl -u htool-hardware.service`。
