# htool 网页首启与恢复

适用镜像为带 htoold 的 F1 Ubuntu 和 Armbian Rockchip USB 直刷固件。网页服务监听各网口，Avahi 在支持 mDNS 的已启用接口上发布 `houzzkit.local`。管理口的静态地址 `192.168.55.1/24` 可用于网线直连。HTTP 80 只提供跳转，账号设置通过 HTTPS 443 提交。首启无配对码，完成注册前请只连接可信网络。

## 设置设备

1. 在同一局域网打开 `https://houzzkit.local`。也可在路由器查到管理口的 DHCP 地址，用该 IP 加 `:443` 访问。没有 DHCP 时，将电脑直连管理口，设置 `192.168.55.2/24`、网关留空，再打开 `https://192.168.55.1:443`。HTTPS 证书由设备生成，确认设备身份后再继续。
2. 在「管理员密码」步骤设置系统管理员 `root` 的密码，点「下一步」。在「用户账号」步骤填写普通用户名和密码，点「完成」提交。
3. 使用完成页的 SSH 命令和普通用户密码。执行 `su -` 并输入管理员密码即可进行系统管理。

用户名使用 3–32 个字符，从小写英文字母开始，可用小写字母、数字、下划线和连字符。两组密码均使用 12–72 个可见 ASCII 字符，大小写和标点可以混用，且必须不同。

## 排查与恢复

- 页面打不开时，先核对网线、所接网口和浏览器地址。如果网络不转发 mDNS，或同一网段有多台 F1 导致主机名冲突，使用对应设备的 DHCP 地址。已有本地管理权限时，可用 `ip -br addr` 和 `systemctl status htoold.service htool-web.socket htool-redirect.socket htool-account.socket` 核对配置。
- 提交中断后刷新页面。若设备显示有待恢复的用户名，重新填写两组密码并提交。后台会核对已创建账号是否属于本次初始化。若页面返回阶段代码，可在本机用 `journalctl -u htool-account.service -b` 核对对应日志。创建账号或设置密码失败时，日志会附上账户命令的退出状态和经过脱敏的错误输出。
- 设置完成后，网页显示 SSH 指引和工作台入口。在正常使用中重置密码需要通过已有本机管理权限操作，或采用 [Rockchip 固件恢复流程](introduction.md)。手动删除状态文件可能造成不完整的设备状态。
- Go 测试和镜像打包通过后，两种镜像仍需分别确认 mDNS 名称、已联网网口的 DHCP 地址和管理口直连地址均可访问首启，普通账号可 SSH，`su -` 可用，重启后注册保持锁定。

htool 由 systemd 恢复进程。整机硬件看门狗的配置属于 BSP 和系统管理，与首启网页独立。


## 工作台与持久身份

- 未初始化时，`/` 进入 `/welcome`。已初始化但未登录时，`/` 进入「欢迎回来」页面 `/login`，使用 root 密码进入工作台。网页会话有效期为 30 分钟，退出登录或服务重启后需要重新登录。手机端的「退出登录」位于右上角展开的菜单中。
- 当前目录式 OTA 的首启状态、设备身份和 SSH、HTTPS 密钥放在 `/userdata/.houzzkit-identity` 下，受管用户家目录在 `/userdata/home`。运行系统内的账户文件由 OTA 回放。排查时可查看 `htool-userdata-identity.service` 与 `htool-account.service` 的日志。
- 页面显示「设备状态暂时不可用」时，先重试，再通过已授权的 SSH 或本机终端检查挂载和记录。恢复出厂会重置设备身份与账户，网页 Recovery 可以在兼容布局下保留它们。 [账户、备份与恢复出厂](../maintenance/backup-restore.md) · [网页 Recovery](../maintenance/recovery.md)

工作台「硬件状态」显示已连接网口的 IP 和 Zigbee 固定串口状态。启动报告可通过「启动检查」查看，系统日志可用 `journalctl -u htool-hardware.service` 查询。 [工作台状态说明](workbench.md)
