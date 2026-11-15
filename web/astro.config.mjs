import { defineConfig } from 'astro/config';

// dev 代理：/api/v1/* → Go serve（默认 127.0.0.1:8090，X-05 HTTP_PORT）。
// API_PROXY_TARGET 只用于本地并行联调（例如新旧两版后端同时跑）；
// 不设置时行为与原先完全一致。生产不走这里——Caddy 静态直发 dist
// 并把 /api 反代到 Go（deploy/Caddyfile）。
const apiTarget = process.env.API_PROXY_TARGET || 'http://127.0.0.1:8090';

// 代理公共选项：转发时把 Host 头改回浏览器请求的原始 host。
// 原因：Vite 内置的 http-proxy 会把 Host 改写成代理目标（如 127.0.0.1:8090），
// 而 Go 后端的同源校验（X-04 S-04）用「浏览器 Origin 的 host」对比「请求 Host」，
// 两者不一致时所有带 Origin 的写请求（登录验证码 / 绑定 / 退出 / 关注 / 隐藏…）
// 都会被 403 E-90-04 拒绝——浏览器对 POST 一定带 Origin，等于 dev 下全站写操作瘫痪。
// 生产不经此层（Caddy 反代保留原始 Host），此处只为本地 dev 修正。
function proxyOptions() {
  return {
    target: apiTarget,
    configure: (proxy) => {
      proxy.on('proxyReq', (proxyReq, req) => {
        const host = req.headers.host;
        if (host) proxyReq.setHeader('Host', host);
      });
    },
  };
}

/**
 * dev 专用改写：博客详情页 /blogs/{id} 的 id 来自运行时数据，静态构建无法枚举，
 * Astro dev 对动态路由只认 getStaticPaths 里的路径，会直接 404。这里在 Vite
 * 中间件层把 /blogs/{id} 改写到共享壳页 /blogs/detail，地址栏保留原 URL，
 * 前端从 pathname 解析 id。生产由 Caddy 的 try_files 做同样的回落。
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
      proxy: {
        '/api': proxyOptions(),
        '/healthz': proxyOptions(),
      },
    },
  },
});
