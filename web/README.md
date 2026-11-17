# 博客漫游 · Web 前端

Astro 静态外壳 + 岛屿 CSR 前端。中文名「博客漫游」，英文标识 `BlogRoam`。

## 目录

- `src/` - Astro 源码
  - `components/` - 可复用组件与交互岛屿
  - `layouts/` - 页面布局
  - `pages/` - 路由页面
  - `lib/` - API 客户端（`api.ts` / `auth.ts` / `follow.ts` / `feedback.ts`）、日期工具
  - `data/` - 构建期静态数据（`changelog.json` 更新日志）
  - `types/` - TypeScript 类型
- `public/mock/` - mock API JSON（同源引用 `testdata/api/v1/`）
- `static-preview/` - 静态预览版（无需构建，用于在受限环境中快速查看效果）

## 页面

- `/` - 首页信息流（按天分组）
- `/search` - 标题 + tag 搜索
- `/blogs` - 博客目录
- `/blogs/{id}` - 博客详情与文章列表（含关注按钮）
- `/following` - 我的关注：关注列表 + 按发布时间倒序的更新流（F-13）
- `/about` / `/terms` / `/privacy` - 站点说明与服务条款、隐私政策
- `/feedback` - 问题反馈：匿名提交 bug / 收录 / 账号问题，经邮件送达站方
- `/changelog` - 更新日志，数据在 `src/data/changelog.json`
- `/login` / `/account` - 登录与账号绑定
- `/admin` - 管理员后台

## 本地运行（Astro）

```bash
cd web
npm install
npm run dev
# 打开 http://localhost:4321
```

## 静态预览

如果当前环境无法运行 Astro 构建工具（例如沙箱禁用了子进程），可先起静态预览：

```bash
cd web
node static-preview/server.js
# 打开 http://localhost:4321
```

静态预览复用同样的 mock 数据和交互逻辑，仅用于效果验证。

## 接口说明

运行时默认请求后端 `/api/v1/*`。`npm run dev` 时 `astro.config.mjs` 已把 `/api` 代理到
`http://127.0.0.1:8090`（先启动 `go run ./cmd/serve`）；生产环境由 `deploy/Caddyfile`
反代同一路径，前后端同源，无需跨域配置。

两点本地联调注意（都已在配置 / 文档层处理，遇到症状时对号入座）：

1. **代理会还原 Host 头**：Vite 内置代理默认把 Host 改写成代理目标，而后端同源校验
   （X-04 S-04）拿浏览器 `Origin` 对比请求 `Host`，不一致就 403 `E-90-04`——表现为
   dev 下「发送验证码 / 登录 / 退出 / 绑定」等一切写请求全部失败。`astro.config.mjs`
   的 `proxyOptions()` 已在转发时把 Host 改回浏览器原始请求的 host，勿删。
2. **COOKIE_SECURE**：后端默认 `true`（X-05）。`http://localhost` 下 Chrome / Edge 可
   存 Secure cookie，但用局域网 IP 访问 dev server（`host: true`）会被浏览器拒收、
   登录态存不住；本地 http 联调可 `COOKIE_SECURE=false go run ./cmd/serve`。

需要离线看效果时设 `PUBLIC_USE_MOCK=1`，`src/lib/api.ts` 会改读 `public/mock/*.json`
（同源引用 `testdata/api/v1/`）。`static-preview/` 是独立的免构建静态预览，
始终使用 mock 数据，仅用于效果验证，不参与联调。

## 边界

- 不碰 Go 代码
- 接口需求已通过文档和共享 fixtures 同步给 A

## SEO / GEO 产物

站点元信息、页面清单、AI 爬虫白名单与「关键信息表达」集中在 `src/lib/seo.ts`；
`Layout.astro` 与下列端点共用同一份定义，避免多份说明互相矛盾：

| 产物 | 来源 | 作用 |
| --- | --- | --- |
| `/robots.txt` | `src/pages/robots.txt.ts` | 通用 + 15 个 AI 爬虫共用规则；屏蔽 `/api/`、`/mock/`；指向 sitemap 与 llms 版本 |
| `/sitemap.xml` | `src/pages/sitemap.xml.ts` | 只列 `indexable` 的公开页面，不含私有页与动态博客详情页 |
| `/llms.txt` | `src/pages/llms.txt.ts` | 面向生成式引擎的简要索引、内容边界与 AI 引用规范 |
| `/llms-full.txt` | `src/pages/llms-full.txt.ts` | 完整站点说明、数据口径与 AI 使用指南 |

**站点地址**：`PUBLIC_SITE_URL` 优先，回落 `PUBLIC_BASE_URL`（X-05 §1.2 已有键）。
正式发布由 `deploy/production/build-release.sh` 注入并校验 `sitemap.xml` 确实使用了它；
本地未注入时 canonical / OG / sitemap / llms 里的链接降级为相对路径，仍可检查结构。

**页面元信息**：`Layout.astro` 按实际路由输出 canonical、description、OG/Twitter、
JSON-LD 与私有页 `noindex`（登录、账号、关注、我的、隐藏清单、后台）。首页与博客
详情页是纯 CSR 岛屿，各补一条视觉不占位的静态 h1 兜底；脚本可用时详情页会移除
兜底节点，避免与岛屿渲染的真实 h1 重复。

**GEO 范围**：本站只取公开 RSS 元数据、不转载正文，文章版权归原作者。因此不生成
文章级 `BlogPosting`、Markdown 文章页或 `llms-ctx*.txt`，也不提供站内 RSS；llms
文件明确要求 AI 引用文章时链接到作者原文。

**验证**：`npm run build` 后确认 `dist/robots.txt`、`dist/sitemap.xml`、
`dist/llms.txt`、`dist/llms-full.txt` 存在；抽查 `dist/index.html` 的 canonical /
`og:*` / `application/ld+json`、`dist/admin/index.html` 的 `noindex`，并确认各页
JSON-LD 可被 `JSON.parse`。`static-preview/` 是独立预览、不参与发布，故不同步这些产物。
