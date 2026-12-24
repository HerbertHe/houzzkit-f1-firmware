import { defineConfig } from 'vitepress'

export default defineConfig({
  title: 'HOUZZkit Force1',
  description: 'Ubuntu 与 Armbian 固件安装、硬件支持和设备维护指南',
  lang: 'zh-CN',
  base: '/',
  sitemap: { hostname: 'https://houzzkit.ibert.me' },
  lastUpdated: true,
  cleanUrls: false,
  themeConfig: {
    nav: [
      { text: '使用指南', link: '/guide/introduction' },
      { text: '硬件支持', link: '/guide/hardware' },
      { text: '设备维护', link: '/maintenance/storage' },
      { text: '开发', link: '/development/architecture' }
    ],
    sidebar: [
      { text: '开始使用', items: [
        { text: '选择固件', link: '/guide/introduction' },
        { text: '硬件支持表', link: '/guide/hardware' },
        { text: 'Windows 与 macOS 刷机', link: '/guide/flashing' },
        { text: '首次启动与登录', link: '/guide/first-boot' },
        { text: '工作台与状态灯', link: '/guide/workbench' }
      ]},
      { text: '连接与应用', items: [
        { text: '有线网络与 Wi-Fi', link: '/guide/network' },
        { text: '串口助手', link: '/guide/serial' },
        { text: '蓝牙与 Home Assistant', link: '/guide/bluetooth' },
        { text: 'Docker 与 Zigbee', link: '/guide/docker' },
        { text: '软件安装与 1Panel', link: '/guide/software' }
      ]},
      { text: '数据与维护', items: [
        { text: '空间占用与外部存储', link: '/maintenance/storage' },
        { text: '备份与还原', link: '/maintenance/backup-restore' },
        { text: '恢复出厂', link: '/maintenance/factory-reset' },
        { text: 'Tailscale 远程维护', link: '/maintenance/tailscale' },
        { text: 'MCP 自动维护', link: '/maintenance/mcp' },
        { text: '日志与排查', link: '/maintenance/logs' },
        { text: '在线更新', link: '/maintenance/ota' },
        { text: '网页救援', link: '/maintenance/recovery' }
      ]},
      { text: '开发', collapsed: true, items: [
        { text: '固件架构', link: '/development/architecture' },
        { text: '构建与发布', link: '/development/build' },
        { text: 'Armbian 适配', link: '/development/armbian' },
        { text: '权限与实机验收', link: '/development/permissions' },
        { text: '改动索引', link: '/development/change-map' },
        { text: '维护文档', link: '/development/contributing' },
        { text: '数据需求', link: '/development/data-requirements' },
        { text: '数据维护设计', link: '/development/data-design' },
        { text: '数据任务表', link: '/development/data-tasks' },
        { text: '日志设计', link: '/development/log-design' }
      ]},
      { text: '参考与计划', collapsed: true, items: [
        { text: '原厂固件证据', link: '/reference/vendor-firmware' },
        { text: '变更记录', link: '/reference/changelog' },
        { text: '许可证', link: '/reference/license' },
        { text: 'SSD 管理计划', link: '/roadmap/ssd' },
        { text: 'OTA 受管修复计划', link: '/roadmap/managed-ota-repair' },
        { text: '历史 OTA 设计', link: '/roadmap/historical-ota' }
      ]}
    ],
    search: { provider: 'local' },
    outline: { label: '本页内容', level: [2, 3] },
    docFooter: { prev: '上一篇', next: '下一篇' },
    sitemap: { hostname: 'https://houzzkit.ibert.me' },
  lastUpdated: { text: '最后更新' },
    darkModeSwitchLabel: '外观',
    sidebarMenuLabel: '文档目录',
    returnToTopLabel: '回到顶部',
    editLink: { pattern: 'https://github.com/HerbertHe/houzzkit-f1-firmware/edit/main/docs/:path', text: '在 GitHub 编辑此页' },
    socialLinks: [{ icon: 'github', link: 'https://github.com/HerbertHe/houzzkit-f1-firmware' }],
    footer: { message: '项目原创贡献按 GPL-3.0 发布，第三方组件遵循各自许可证。', copyright: 'Copyright © 2026 Herbert He' }
  }
})
