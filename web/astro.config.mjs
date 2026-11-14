import { defineConfig } from 'astro/config';

// dev 代理：/api/v1/* → Go serve（默认 127.0.0.1:8090，X-05 HTTP_PORT）。
// API_PROXY_TARGET 只用于本地并行联调（例如新旧两版后端同时跑）；
// 不设置时行为与原先完全一致。生产不走这里——Caddy 静态直发 dist
// 并把 /api 反代到 Go（deploy/Caddyfile）。
const apiTarget = process.env.API_PROXY_TARGET || 'http://127.0.0.1:8090';

export default defineConfig({
  server: {
    port: 4321,
    host: true,
  },
  vite: {
    server: {
      proxy: {
        '/api': apiTarget,
        '/healthz': apiTarget,
      },
    },
  },
});
