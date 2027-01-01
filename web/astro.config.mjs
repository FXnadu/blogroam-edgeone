import { defineConfig } from 'astro/config';

// 本地开发没有后端可代理：读接口跑在 EdgeOne 云函数上（cloud-functions/api/v1/read.go），
// 平台构建时才产出，本地起不来。所以 dev 想看真实数据有两条路：
//   1. PUBLIC_USE_MOCK=1，走 public/mock/*.json 的静态样例（默认建议）；
//   2. 直接请求线上：API_PROXY_TARGET=https://www.blogroam.com 把 /api 转发出去。
// 生产构建不走这里，产物是纯静态文件，/api/v1/read 由云函数同源承接。
const apiTarget = process.env.API_PROXY_TARGET;

function proxyOptions(target) {
  return {
    target,
    changeOrigin: true,
  };
}

/**
 * dev 专用改写：博客详情页 /blogs/{id} 的 id 来自运行时数据，静态构建无法枚举，
 * Astro dev 对动态路由只认 getStaticPaths 里的路径，会直接 404。这里在 Vite
 * 中间件层把 /blogs/{id} 改写到共享壳页 /blogs/detail，地址栏保留原 URL，
 * 前端从 pathname 解析 id。线上由 EdgeOne 的边缘回退规则做同样的回落。
 */
function blogDetailRewrite() {
  return {
    name: 'blogroam-blog-detail-rewrite',
    configureServer(server) {
      server.middlewares.use((req, _res, next) => {
        const url = req.url || '';
        const match = /^\/blogs\/([^/?#]+)\/?(\?.*)?$/.exec(url);
        if (!match || decodeURIComponent(match[1]) === 'detail') return next();
        req.url = `/blogs/detail${match[2] ?? ''}`;
        next();
      });
    },
  };
}

export default defineConfig({
  // 关闭 dev 模式下页面底部自动浮出的 Astro Dev Toolbar（astro 图标那条悬浮栏）。
  // 只影响 `astro dev`，生产构建（astro build）本来就不注入它。
  devToolbar: { enabled: false },
  server: {
    port: 4321,
    host: true,
  },
  vite: {
    // 必须挂在 vite.plugins：Astro 的顶层 plugins 不接收 Vite 插件，会被静默忽略。
    plugins: [blogDetailRewrite()],
    server: {
      proxy: apiTarget ? { '/api': proxyOptions(apiTarget) } : undefined,
    },
  },
});
