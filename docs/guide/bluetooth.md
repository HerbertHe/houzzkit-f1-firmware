# 蓝牙与 Home Assistant

固件负责加载板载蓝牙、运行 BlueZ，并保存系统级配对记录。智能家居设备在 Home Assistant 中添加，工作台「启动检查」用于查看控制器与服务状态。

## 先确认控制器

通过普通用户 SSH 登录，运行：

```sh
bluetoothctl list
bluetoothctl show
```

应能看到 `Controller`，以及 `Powered: yes`。如果没有控制器，请先看[排错日志](../maintenance/logs.md)。

两种固件交付相同来源的 Realtek 固件与各自 BSP 内核对应的驱动。实际扫描、配对和重连仍需分别验收。

## 给 HA 容器启用蓝牙

在 1Panel 的编排中，向现有 HA 服务合并以下配置。保留原来的配置目录挂载。

```yaml
services:
  homeassistant:
    cap_add:
      - NET_ADMIN
      - NET_RAW
    volumes:
      - /run/dbus:/run/dbus:ro
```

保存后重新部署，让容器根据新权限重建。在 HA 的「设置 → 设备与服务」添加 Bluetooth，再添加 BTHome 等实际设备对应的集成。部分 BLE 设备通过广播工作，无需提前做系统级配对。

蓝牙通过宿主 BlueZ 和 D-Bus 接入；Zigbee 的串口另见[设备直通](docker.md)。配置要求参考 [HA 官方蓝牙指南](https://www.home-assistant.io/integrations/bluetooth/#additional-details-for-container)。

## 配对记录

目录式 OTA 固件将 BlueZ 状态保存到 `/userdata/.houzzkit-bluetooth`。后续支持同一目录的系统更新和回滚会沿用它，恢复出厂会清除。HA 的设备集成与实体配置保存在 HA 自己的 `/config` 中，请将该目录纳入备份。
