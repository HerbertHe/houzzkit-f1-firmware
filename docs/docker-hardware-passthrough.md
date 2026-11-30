# F1 的 Docker 硬件直通

Ubuntu 和 Armbian 都预装 Docker 和 Compose v2。1Panel 由用户自行安装。先在 htoold 工作台绑定协调器，再通过 1Panel 管理 Zigbee2MQTT 编排。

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

## 绑定协调器

1. 从管理口访问 htoold 并以系统管理员身份登录。
2. 在「设备映射」查看候选串口。对照设备的序列号、USB 端口或板级接口，确认实际连接到 Zigbee 协调器，再点击「绑定设备」。
3. 等待「宿主机设备已就绪」。宿主机路径为 `/dev/zigbee_dongle`。协调器未连接、USB 序列号冲突和等待稳定路径时，页面会显示对应状态。候选列表过期后需要重新选择。若另一个页面已修改绑定，先刷新当前绑定再操作。若更换绑定时后台中断，重启后会恢复最后一次已提交的绑定。

F1 的 J22 UART7 标为 RS-485。UART4 和 UART9 标为通用串口，必须确认接线后才可选作 Zigbee。带序列号的 USB 设备按型号、序列号和接口识别，换插口后可恢复绑定。无序列号的 USB 设备通过物理端口区分，换插口后需要重新绑定。固定别名指向当前核对过的 USB 设备路径。

## 在 1Panel 编辑 Compose

在 1Panel 的容器编排里，将下方配置合并到现有的 Zigbee2MQTT 服务。保留项目原有的镜像、网络和持久卷设置。已有重启策略时保留原值，若原值是 `no`，需要自启时才改为 `unless-stopped`。

```yaml
services:
  zigbee2mqtt:
    restart: unless-stopped
    devices:
      - "/dev/zigbee_dongle:/dev/zigbee:rw"
```

Zigbee2MQTT 的 `configuration.yaml` 中设置容器内路径 `serial.port: /dev/zigbee`，`serial.adapter` 使用对应设备的协议。单个协调器交给 Zigbee2MQTT 独占，Home Assistant 通过 MQTT 接入。非 root 容器需通过 `group_add` 加入宿主机设备节点对应的数值 GID。可用 `stat -Lc '%g %A' /dev/zigbee_dongle` 核对设备权限。

Ubuntu 和 Armbian 共用串口规则，`ttyUSB*` 和 `tty[0-9]*` 的 udev 权限均为 `0666`。`/dev/zigbee_dongle` 沿用所指设备节点的实际权限，使用 `ttyACM*` 等其他设备时按实际属组配置 Compose。

## 开机自启

系统先启动 `htool-hardware.service` 并恢复已保存的绑定，随后启动 Docker。已绑定的设备若还在枚举，硬件服务会再检查，等待最多约 10 秒。设备路径就绪后，Docker 按重启策略恢复已有容器。`unless-stopped` 会保留手动停止的状态。完整的硬件启动报告在后台单独生成。

没有绑定时，Docker 在首次检查后即可启动。协调器缺失、身份冲突或硬件服务启动失败时，Docker 仍可启动。若协调器在等待结束后才连接，或容器已经启动失败，请等工作台显示「宿主机设备已就绪」，然后在 1Panel 中启动 Zigbee2MQTT。

## 拔插、更换和排查

- 设备拔出时，工作台标记为未连接并保留绑定。同一设备恢复后先让应用重连。更换协调器或应用重连失败时，在 1Panel 中重建 Zigbee2MQTT 服务，保留原持久目录和 Compose 配置。切换协调器前应备份 Zigbee 网络和配对数据。
- 如果映射无法启动，依次确认宿主机上的 `readlink -f /dev/zigbee_dongle` 指向正确设备、容器有 `/dev/zigbee`、应用使用了正确串口和协议。
- 若遇到身份冲突，移除重复设备后刷新列表。若发现同名路径被其他服务占用，通过宿主机确认路径来源后再处理。
- 开机等待结束后，Docker、1Panel、Mosquitto 和 Home Assistant 可以在协调器缺失时运行。宿主机诊断可查看 `journalctl -u htool-hardware.service`。
