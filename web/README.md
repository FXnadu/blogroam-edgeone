# BlogRoam Web

Astro 静态外壳 + 岛屿 CSR 前端。

## 目录

- `src/` - Astro 源码
  - `components/` - 可复用组件与交互岛屿
  - `layouts/` - 页面布局
  - `pages/` - 路由页面
  - `lib/` - API 客户端、日期工具
  - `types/` - TypeScript 类型
- `public/mock/` - mock API JSON（同源引用 `testdata/api/v1/`）
- `static-preview/` - 静态预览版（无需构建，用于在受限环境中快速查看效果）

## 页面

- `/` - 首页信息流（按天分组）
- `/search` - 标题 + tag 搜索
- `/blogs` - 博客目录
- `/blogs/{id}` - 博客详情与文章列表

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

运行时数据来自 `/api/v1/*`，目前使用 `public/mock/*.json` 作为 mock。等后端真实 API 就绪后，修改 `src/lib/api.ts` 中的 `mockFetch` 为真实 fetch 即可。

## 边界

- 不碰 Go 代码
- 接口需求已通过文档和共享 fixtures 同步给 A
