import { defineConfig } from 'astro/config';

// dev 代理：/api/v1/* → Go serve（默认 127.0.0.1:8090，X-05 HTTP_PORT）。
// 生产不走这里——Caddy 静态直发 dist 并把 /api 反代到 Go（deploy/Caddyfile）。
export default defineConfig({
  server: {
    port: 4321,
    host: true,
  },
  vite: {
    server: {
      proxy: {
        '/api': 'http://127.0.0.1:8090',
        '/healthz': 'http://127.0.0.1:8090',
      },
    },
  },
});
