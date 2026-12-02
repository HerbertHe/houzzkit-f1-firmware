# F1 的 Docker 硬件直通

Ubuntu 和 Armbian 都预装 Docker 和 Compose v2。1Panel 由用户自行安装。在 htoold 工作台确认固定端口已就绪后，可通过 1Panel 部署或管理 Zigbee2MQTT。

## 安装 1Panel 前验证 Docker

安装前后运行 `houzzkit-system-check` 并比对输出。1Panel 沿用固件的宿主 Docker 和 Compose，面板的安装与应用管理使用管理员权限。使用已有容器时，用 `docker inspect` 核对其实际日志轮转。完整流程见[固件权限专项验收](firmware-permissions.md#1panel-前后对照和容器数据验收)。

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

## 确认 Zigbee 串口

登录 htoold 后，在「硬件状态」查看固定串口 `/dev/ttyUSB0` 是否就绪。该路径与 HOUZZKitOS 2.0.0 一致，由 Linux 枚举。固件同时为该节点生成 `/dev/zigbee_dongle` 兼容别名，供已有 Compose 继续使用。

若连接多个 USB 串口设备，检查 `/dev/ttyUSB0` 的 USB 身份，确认该编号由预期的协调器占用。J22 的两路 RS232 和一路 RS485 可在串口助手中独立调试。 [原厂端口和 J22 引脚](serial-assistant.md)

## 在 1Panel 编辑 Compose

在 1Panel 的容器编排里，将下方配置合并到现有的 Zigbee2MQTT 服务。保留项目原有的镜像、网络和持久卷设置。已有重启策略时保留原值，若原值是 `no`，需要自启时才改为 `unless-stopped`。

```yaml
services:
  zigbee2mqtt:
    restart: unless-stopped
    devices:
      - "/dev/ttyUSB0:/dev/zigbee:rw"
```

Zigbee2MQTT 的 `configuration.yaml` 中设置容器内路径 `serial.port: /dev/zigbee`，`serial.adapter` 使用对应设备的协议。单个协调器交给 Zigbee2MQTT 独占，Home Assistant 通过 MQTT 接入。非 root 容器需通过 `group_add` 加入宿主机设备节点对应的数值 GID。可用 `stat -Lc '%g %A' /dev/ttyUSB0` 核对设备权限。

Ubuntu 和 Armbian 共用串口规则，`ttyUSB*` 和 `tty[0-9]*` 的 udev 权限均为 `0666`。兼容别名沿用目标节点的权限。

## 开机自启

Docker 等待 `htool-hardware.service` 首次检查固定串口及兼容别名。硬件枚举较慢时最多等待约 10 秒，随后 Docker 继续启动。设备就绪时，Docker 按原重启策略恢复容器。`unless-stopped` 保留手动停止的状态。完整的硬件启动报告在后台单独生成。

协调器如果晚于 Docker 就绪，请等待工作台显示「宿主机设备已就绪」，再从 1Panel 启动 Zigbee2MQTT。

## 拔插、更换和排查

- 拔出设备后工作台显示未连接。重新插入后先让应用重连。容器未恢复时，在 1Panel 中重建对应服务并保留 Compose 和持久目录。切换到新协调器之前，先备份 Zigbee 网络和配对数据。
- 核对宿主机 `/dev/ttyUSB0`、容器内 `/dev/zigbee` 以及应用选择的协议。兼容旧编排时，运行 `readlink -f /dev/zigbee_dongle` 核对目标是否为 `/dev/ttyUSB0`。
- Zigbee 未就绪时，Docker、1Panel、Mosquitto 和其他 Home Assistant 集成仍可运行。宿主机诊断可查看 `journalctl -u htool-hardware.service`。
