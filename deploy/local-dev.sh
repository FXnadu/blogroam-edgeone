#!/usr/bin/env bash
# local-dev.sh · 用「本地可用」参数启动后端 serve（2026-11-14 补，v2 支持配置文件）
#
# 背景：config.Load 的默认值为 APP_ENV=production、PUBLIC_BASE_URL=""、
# COOKIE_SECURE=true。生产启动校验会拒绝空 PUBLIC_BASE_URL / 缺 SMTP 的配置，
# 所以本地必须显式切到 development（本脚本已默认导出），否则 serve 会拒绝启动。
#
# v2 变化：
#   - 默认读仓库根的 .env.local（gitignored，模板 .env.example），经 BLOGROAM_CONFIG
#     交给 config.Load；环境变量仍然优先于文件。没有该文件时回落旧行为（直接导出
#     下面两个变量），不影响既有用法。
#   - 先 `go build` 出 data/blogfeed-serve.exe 再 exec，进程可辨识（不再是一串
#     Temp\go-build... 的临时 exe）。
#   - 新增 --restart：显式允许停掉占用 8090 的旧后端；不带参数时仍然只报错退出，
#     不替用户杀进程。
#
# 用法：
#   bash deploy/local-dev.sh              # 8090 空闲才启动
#   bash deploy/local-dev.sh --restart    # 先停掉 8090 上的进程再启动（配置改动后必须重启才生效）
#   BLOGROAM_ENV_FILE=/path/to/xx.env bash deploy/local-dev.sh   # 换配置文件
# 约束：只启动后端；前端 dev server 保持现状，vite 把 /api 反代到 8090。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

RESTART=0
for arg in "$@"; do
  case "$arg" in
    --restart) RESTART=1 ;;
    -h|--help) sed -n '2,26p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "未知参数：$arg（可用：--restart）" >&2; exit 2 ;;
  esac
done

# ---- 8090 占用检查 ----
if curl -fsS --noproxy '*' --max-time 2 http://127.0.0.1:8090/healthz >/dev/null 2>&1; then
  if [ "$RESTART" != "1" ]; then
    echo "错误：8090 已有后端在运行，本脚本默认不会替你停止它。" >&2
    echo "配置只在进程启动时读取，改完 .env.local 需要重启才生效：" >&2
    echo "  bash deploy/local-dev.sh --restart" >&2
    exit 1
  fi
  pid="$(netstat -ano | grep 'LISTENING' | grep ':8090 ' | awk '{print $5}' | head -1 | tr -d '\r')"
  if [ -n "${pid:-}" ]; then
    echo "停止旧后端：PID=$pid"
    taskkill //PID "$pid" //F >/dev/null 2>&1 || kill -9 "$pid" 2>/dev/null || true
  fi
  for _ in $(seq 1 20); do
    curl -fsS --noproxy '*' --max-time 1 http://127.0.0.1:8090/healthz >/dev/null 2>&1 || break
    sleep 0.5
  done
  echo "8090 已释放"
fi

# ---- 配置来源 ----
ENV_FILE="${BLOGROAM_ENV_FILE:-$ROOT/.env.local}"
if [ -f "$ENV_FILE" ]; then
  export BLOGROAM_CONFIG="$ENV_FILE"
  echo "配置：$ENV_FILE（经 BLOGROAM_CONFIG 读取；shell 环境变量仍优先）"
else
  export PUBLIC_BASE_URL="${PUBLIC_BASE_URL:-http://127.0.0.1:4321}"
  export COOKIE_SECURE=false
  echo "配置：无 .env.local，回落内置默认 PUBLIC_BASE_URL=$PUBLIC_BASE_URL COOKIE_SECURE=false"
fi

# 本地开发显式开关：只有 APP_ENV=development 才豁免生产校验、允许未配 SMTP 时的
# 日志邮件模式。已有的旧 .env.local 没有这一项，所以在这里兜底导出（shell 已显式
# 设置 APP_ENV 时尊重原值）。
export APP_ENV="${APP_ENV:-development}"
echo "环境：APP_ENV=$APP_ENV（production 会强制校验 SMTP / OAuth / PUBLIC_BASE_URL）"

# ---- Go 工具链 ----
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

# ---- 构建并启动 ----
echo "构建：data/blogfeed-serve.exe"
"$GO_BIN" build -o data/blogfeed-serve.exe ./cmd/serve

echo "后端：:8090   前端：保持现有 dev server（默认 4321）"
echo "登录：未配 SMTP 时另开终端 python deploy/local-login.py <你的邮箱>；配了 SMTP 后直接看邮箱"
exec ./data/blogfeed-serve.exe
