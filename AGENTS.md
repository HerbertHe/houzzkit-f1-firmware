# HOUZZkit F1 固件

- 从 `git status --short` 和 `git diff --name-only HEAD` 定位已有改动，再用 [改动索引](docs/development/change-map.md) 选中受影响的链路。新任务按功能选入口，也检查最终 diff 和新增文件。
- 优先使用工作区中的文件。从命中的目录用 `rg -n` 查调用方、配置键和产物名，只读相关片段。BSP、内核和两个 rootfs 大目录按需读取，使用 Git 路径清单和精确搜索，避免全量扫描、克隆或下载。
- 核对改动涉及的生产方、消费方、共享依赖、发布产物和验证入口。改共享逻辑时覆盖 Ubuntu 和 Armbian。涉及常量、路径或协议时，搜索旧值、新值和语义名称。
- 入口、调用关系、产物或验证方式变化时，在同一提交内更新 [改动索引](docs/development/change-map.md)。约束或检查步骤变化时同步更新相关仓库技能。单纯实现调整复核现有条目即可。
- 先运行索引中命中的检查，报告失败原因和仍需 CI 或 F1 实机验证的项目。默认在开发机使用静态检查和 Go 测试或交叉编译，完整镜像由 GitHub Actions 构建。

- 文档使用 VitePress。新增或迁移文档时更新侧栏、站内链接、硬件支持状态和改动索引，执行文档构建及 `.github/scripts/check-docs.py`。`node_modules`、`dist` 和 VitePress 缓存只作本地产物。README 保留文档站与下载入口。
