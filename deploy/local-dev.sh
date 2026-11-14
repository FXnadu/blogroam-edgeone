#!/usr/bin/env bash
# local-dev.sh · 用「本地可用」参数启动后端 serve（2026-11-14 补）
#
# 背景：config.Load 的默认值为 PUBLIC_BASE_URL=""、COOKIE_SECURE=true。
# 直接 `go run ./cmd/serve` 会导致：
#   ① outbox 里的登录链接是相对路径 /api/v1/...（真实邮件里点不开）；
#   ② 本地 http 的会话 cookie 带 Secure，浏览器可能不落盘（点了链接仍显示未登录）。
# 本脚本把这两项固化在启动命令里；Q-09 邮件通道仍未接，本地登录请用 local-login.py。
#
# 用法：bash deploy/local-dev.sh
# 可覆盖：PUBLIC_BASE_URL（默认 http://127.0.0.1:4323）、GO_BIN
# 约束：只启动后端；前端 dev server（4323）保持现状，vite 把 /api 反代到 8090。
#       **不停止任何已有进程**：8090 已占用时直接报错退出，因为配置只在进程启动时读取。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

BASE="${PUBLIC_BASE_URL:-http://127.0.0.1:4323}"

if curl -fsS --noproxy '*' --max-time 2 http://127.0.0.1:8090/healthz >/dev/null 2>&1; then
  echo "错误：8090 已有后端在运行，本脚本不会替你停止它。" >&2
  echo "请先手动停止该进程再重跑；否则下面两个参数不会生效：" >&2
  echo "  PUBLIC_BASE_URL=$BASE  COOKIE_SECURE=false" >&2
  exit 1
fi

GO_BIN="${GO_BIN:-}"
if [ -z "$GO_BIN" ]; then
  if command -v go >/dev/null 2>&1; then
    GO_BIN="$(command -v go)"
  elif [ -x /d/software/go/bin/go.exe ]; then
    GO_BIN=/d/software/go/bin/go.exe
  else
    echo "错误：找不到 go，请用 GO_BIN=/path/to/go 指定（项目要求 Go >= 1.27）。" >&2
    exit 1
  fi
fi

export PUBLIC_BASE_URL="$BASE"
export COOKIE_SECURE=false

echo "后端：PUBLIC_BASE_URL=$PUBLIC_BASE_URL  COOKIE_SECURE=$COOKIE_SECURE  :8090"
echo "前端：保持现有 dev server 4323 即可"
echo "登录：另开终端执行 python deploy/local-login.py <你的邮箱>"
exec "$GO_BIN" run ./cmd/serve
