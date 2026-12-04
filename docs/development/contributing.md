# 维护文档与自动发布

文档源码放在 `docs`，VitePress 配置在 `docs/.vitepress`。VitePress 使用 npm 正式发布版本，依赖按该版本的声明和 package-lock.json 安装。使用 Node.js 24，在仓库根目录运行：

```sh
npm ci
npm run docs:dev
npm run docs:build
npm run docs:preview
```

`node_modules`、`dist`、VitePress 缓存均被 Git 忽略。提交 package.json 和 package-lock.json，依赖变动后使用 npm 更新锁文件。

## 编写要求

先写读者在哪里操作、输入什么以及成功后的表现。把需要替换的 IP、目录和版本注明。硬件表中的代码适配和实测结论分别更新，未记录结果的功能保留待验收状态。

文章之间使用相对 Markdown 链接。源码、工作流、根目录许可证使用 GitHub 链接，避免将它们作为站内页面构建。新增页面时同步更新侧栏及[改动索引](change-map.md)。旧入口页保留新路径链接。

变更记录只在根目录 CHANGELOG.md 编辑，站点通过 Markdown include 引用。

## CI 与上线

`docs.yml` 监控文档源码、依赖、根 README/CHANGELOG/许可证和文档构建脚本。PR 执行链接检查与构建。main 推送或从 main 手动触发时，构建完成后将静态文件同步到 gh-pages，由 GitHub Pages 从该分支发布。

仓库管理员在 Settings → Pages 将 Source 设为 **Deploy from a branch**，Branch 选择 **gh-pages**，目录选择 **/(root)**。自定义域名为 **houzzkit.ibert.me**，DNS 指向 GitHub Pages。`CNAME` 和 `.nojekyll` 随产物写入 gh-pages。

发布方式与 [HerbertHe.github.io 的发布工作流](https://github.com/HerbertHe/HerbertHe.github.io/blob/main/.github/workflows/deploy.yml) 相同：`peaceiris/actions-gh-pages@v4` 使用默认 `GITHUB_TOKEN` 和 `contents: write` 把静态文件推到 gh-pages，由 GitHub 自带的 Pages 工作流发布该分支。推送前核对产物中的 main 提交和 `CNAME`。构建或检查失败时不推送站点，失败可以重跑；推送完成后在 Pages 页面或 GitHub 自动创建的 Pages 工作流确认实际发布结果。站点地址为 https://houzzkit.ibert.me。文档不进入固件 Release。

## 检查范围

VitePress 检查页面链接，文档检查脚本在构建后核对 HTML 锚点和本地资源。检查同时禁止提交依赖、缓存或站点生成目录。根目录固件契约检查继续核对改动索引与技能链接。
