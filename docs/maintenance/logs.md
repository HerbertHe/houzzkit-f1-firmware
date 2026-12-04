# 日志与故障排查

设备出现问题时，先记下固件版本、发生时间和页面提示，再打开工作台「日志」。在「启动检查」可以切换最近三次启动的硬件报告。

## 查看与导出

日志页支持按来源、级别、时间、任务编号和启动批次查询。导出得到诊断归档，页面会标记不可读来源或截断范围。导出内容经过脱敏，分享前仍请检查业务信息。

容器日志在「容器状态」点击「日志」查看，默认读取最近一部分输出。

## 清除受管日志

先预览清除范围，再确认管理员密码。清除作用于预览截止时间之前的 htool 受管记录。系统 journal、APT 日志和维护事务按各自规则保留。

## 按现象排查

| 现象 | 优先检查 |
| --- | --- |
| 首启设置失败 | 页面阶段代码，以及 `htool-account.service` 日志 |
| 软件安装失败 | 网络与 DNS、磁盘空间和 inode、APT 日志 |
| Docker 启动失败 | `containerd.service` 与 `docker.service` 日志 |
| 蓝牙控制器消失 | 内核 Realtek 日志和 `bluetooth.service` |
| 外部存储挂载失败 | `udisks2.service`，以及分区是否被占用 |
| 在线升级失败 | 固件更新页结果、剩余空间和 OTA 日志 |

具备系统管理员权限时可以运行：

```sh
houzzkit-system-check
journalctl -b -u htool-account.service -u htool-maintenance.service
journalctl -b -u docker.service -u containerd.service
journalctl -k -b -g 'rtk_bt|Bluetooth'
```

维护日志格式和权限约束见[日志开发设计](../development/log-design.md)。
