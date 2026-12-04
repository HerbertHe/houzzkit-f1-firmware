# 软件安装与 1Panel

固件预装 Docker 与 Compose v2。通过普通用户 SSH 登录后，执行 `su -` 并输入管理员密码，可安装系统软件。

## APT 软件源

两种镜像默认使用清华 TUNA 的 Ubuntu Ports 源，Armbian 另有 TUNA Armbian 仓库。运行 `apt update` 后安装所需软件。系统软件包保持签名校验，BSP 内核、DTB 与 U-Boot 由固件更新管理。

需要从 Ubuntu 官方接收安全更新时，编辑 `/etc/apt/sources.list.d/ubuntu.sources`，只把 `noble-security` 段的 URIs 改成 `https://ports.ubuntu.com/ubuntu-ports/`，再更新索引。

## 安装 1Panel

由管理员按 [1Panel 官方说明](https://1panel.cn/docs/)安装。使用预装 Docker 和 Compose，受管安装位置选择 `/opt`。安装后刷新工作台会出现 1Panel 菜单，在新标签打开该面板的安全入口。

面板链接使用当前设备主机名或 IP，以及 1Panel 设置的端口、入口路径和协议。默认是 HTTP，面板启用 SSL 后使用 HTTPS。

## 软件与用户数据

目录 OTA 更新保留受管用户数据和账户。自行安装的 APT 软件需在新系统部署中按清单重新安装。容器应将业务配置、数据库和文件放在持久卷或明确的绑定目录。

固件默认 Docker 与 containerd 数据在 `/userdata/docker` 和 `/userdata/containerd`。安装或升级面板后，可执行 `houzzkit-system-check` 检查实际路径和权限。刷机前请先阅读[备份说明](../maintenance/backup-restore.md)。
