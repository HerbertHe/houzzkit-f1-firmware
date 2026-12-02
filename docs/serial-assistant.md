# 板载串口与 Zigbee 识别

## J22 的三路串口

开源仓库的《01-HOUZZkit_F1_原理图》PDF 第 42 页（图纸 68）给出 J22 的线路。原厂 HOUZZKitOS 2024.1.1 的完整镜像和独立内核镜像包含相同的 RK3568 设备树，三路均启用 M1 引脚组。该版本的 `/usr/bin/houzzkit/houzzkitd` 同时包含下表三个设备节点。节点名称用于对照，工作台按板型和设备树控制器地址核验设备。

| 工作台端口 | 控制器 | 原厂节点 | J22 引脚（从 F1 看） |
|---|---|---|---|
| RS232 M1 | UART4，`serial@fe680000` | `/dev/ttyS4` | 5 RX，6 TX，经 MAX3232 |
| RS232 M2 | UART9，`serial@fe6d0000` | `/dev/ttyS9` | 7 RX，8 TX，经 MAX3232 |
| RS485 | UART7，`serial@fe6b0000` | `/dev/ttyS7` | 1 A，2 B，经 SIT3485E |

RS485 原理图显示 TX 经 Q9500 控制收发器使能，原厂设备树只配置该 UART 的 TX/RX。串口助手按板级自动换向使用。确认实物板卡版本及 J22 方向后接线，RS232 使用相应电平的适配器。连续请求、回包和方向切换仍需实机验证。

[开源硬件资料](https://github.com/HerbertHe/houzzkit-f1-opensource/tree/main/houzzkit-f1-hardware) · [固件板级设备树](../houzzkit-f1-bsp-k6199/kernel-6.1/arch/arm64/boot/dts/rockchip/rk3568-jl-rm01.dtsi)

## Zigbee 与蓝牙

原厂 2024.1.1 和 2024.1.2 的完整镜像使用相同的板级设备树。该版 Wi‑Fi/蓝牙初始化脚本在 RK3568 上使用 `/dev/ttyS8`。两版镜像的初始应用库和已核对的启动配置未发现 Zigbee 专用服务或设备别名。UART2 用于调试控制台。原理图 PDF 第 39 页把 UART0 引到 CON1 扩展接口。2.0.0 的设备树禁用了 UART3，且 USB 节点都是通用控制器。 [原厂硬件介绍](https://yinbaiyuan.github.io/firmware/hardware.html)

### HOUZZKitOS 2.0.0 的 Zigbee 配置流程

- `/usr/bin/houzzkit/config/integrations/zigbee/config.yml` 包含 `code: zigbee`、`service: direct` 和空的 `account`。同目录有初始化流程配置，`config/Homeassistant/zha/flow_config.yml` 初始为空。
- `/usr/bin/houzzkit/houzzkitd` 的 `SetConfigFlow` 调用 Home Assistant 集成。原厂的 `chooseSerialPort` 以 `zha` 开始配置，`chooseFormationStrategy` 把 `path: "/dev/ttyUSB0 - USB Serial"` 提交给 Home Assistant。ZHA 网关型号表包含 `CC2652` 与 `Coordinator`，可作为识别线索。
- 2.0.0 内核启用了 CH341、CP210x、FTDI 和 CDC ACM 等通用 USB 串口支持，未启用内核 IEEE 802.15.4。`51-ttyusb.rules` 设置通用串口权限，没有定义 Zigbee 专用别名或匹配 USB 身份。

htool 对齐原厂 2.0.0，固定将 `/dev/ttyUSB0` 作为协调器，udev 同时创建 `/dev/zigbee_dongle` 兼容别名。工作台展示固定端口状态。固件镜像暂未提供板载协调器的 USB VID/PID 或内部 USB 拓扑。有多个 USB 串口设备时，可在宿主机查看 `lsusb -t` 和 `udevadm info --query=property --name=/dev/ttyUSB0` 核对实际身份。

## 使用串口助手

管理员进入「串口助手」，选择板载端口和参数后连接。默认选择 RS232 M1（通常为 `/dev/ttyS4`），参数为 9600 8N1。波特率为 300、600、1200、4800、9600、14400、19200、38400、56000、57600、115200、128000。支持 6/7/8 数据位、无/奇/偶/Mark/Space 校验和 1/2 停止位。页面从后台读取这组选项。驱动拒绝参数或无法将实际波特率控制在请求值的 ±2% 内时，连接会提示错误。

接收区可以切换文本和 HEX，发送区支持 CR、LF、CRLF、LFCR 文本结尾和按字节发送 HEX。工作台使用同源 WSS，浏览器以 WebSocket 二进制消息发送，后台在同一连接以 JSON 事件携带 Base64 原始字节、毫秒时间戳和 TX/RX 字节数。统计以驱动接受的写入和读取为准，清屏和记录滚动淘汰时继续累积，新连接成功后从零开始。发送确认显示写入串口的字节数，收到的响应另列为 RX。收发缓冲有上限，可按当前显示格式导出。断开时先等待软件队列和 UART 发送器排空，再恢复原参数并释放端口。等待最多约 45 秒，超时会提示部分数据可能未发完。后台检测到 WebSocket 关闭或超时后进入同一断开流程。启用校验时，丢弃校验或帧格式错误的字节。宿主进程或容器已打开端口时，先在原应用关闭串口。

## 原厂网页串口助手

原厂 HOUZZKitOS 2024.1.1 的 `/usr/bin/houzzkit/templates/dist/index.html` 加载 `assets/index-e284ab91.js`，由菜单按需加载串口助手 `assets/index-0a0aabf6.js`。页面通过 `GET /ws-trunk-config` 获取端口名称和可选参数，通过 WebSocket `/ws-trunk` 连接。原厂 Go 二进制的构建信息包含 `github.com/tarm/serial` 和 `github.com/gorilla/websocket`。

原厂网页默认使用 `/dev/ttyS4`、9600 8N1，连接后锁定参数。页面提供文本和 HEX 收发、清屏、暂停接收、毫秒时间戳、收发计数以及 CR、LF、CRLF、LFCR 结尾。毫秒时间戳适合排查请求与回包的间隔，收发计数可按实际字节数统计。原厂前端的 HEX 发送经 WebSocket 文本消息传输。htool 使用带管理员鉴权的同源 WSS，发送使用二进制消息，记录和确认也通过该连接返回。暂停自动滚动时继续保留有上限的记录。

## 验收

Ubuntu 与 Armbian 各验证三个 J22 端口的识别和占用提示。用匹配电平的已知设备分别验证两路 RS232 双向收发、RS485 连续请求与回包、不同串口参数（含自定义速率和 Mark/Space 校验）、毫秒时间戳和独立字节统计、低波特率发送后立即断开、校验参数不匹配、退出或断线后重新连接。核对 Zigbee 固定串口、兼容别名及 Docker 设备直通。存在多个 USB 串口时，记录板载协调器的实际编号和拓扑。
