# 博客漫游 · Web 前端

Astro 静态外壳 + 岛屿 CSR 前端。中文名「博客漫游」，英文标识 `BlogRoam`。

## 目录

- `src/` - Astro 源码
  - `components/` - 可复用组件与交互岛屿
  - `layouts/` - 页面布局
  - `pages/` - 路由页面
  - `lib/` - API 客户端（`api.ts` / `auth.ts` / `follow.ts`）、日期工具
  - `types/` - TypeScript 类型
- `public/mock/` - mock API JSON（同源引用 `testdata/api/v1/`）
- `static-preview/` - 静态预览版（无需构建，用于在受限环境中快速查看效果）

## 页面

- `/` - 首页信息流（按天分组）
- `/search` - 标题 + tag 搜索
- `/blogs` - 博客目录
- `/blogs/{id}` - 博客详情与文章列表（含关注按钮）
- `/following` - 我的关注：关注列表 + 按发布时间倒序的更新流（F-13）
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

需要离线看效果时设 `PUBLIC_USE_MOCK=1`，`src/lib/api.ts` 会改读 `public/mock/*.json`
（同源引用 `testdata/api/v1/`）。`static-preview/` 是独立的免构建静态预览，
始终使用 mock 数据，仅用于效果验证，不参与联调。

## 边界

- 不碰 Go 代码
- 接口需求已通过文档和共享 fixtures 同步给 A
