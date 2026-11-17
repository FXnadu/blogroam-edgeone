#!/usr/bin/env bash
# build-release.sh · 固化一次「可发布的产物」，不碰运行环境、不上传、不重启服务。
#
# 解决上线审计里的两个空白：仓库里没有任何 CI / 构建脚本，Linux CGO_ENABLED=0
# 单二进制和 Astro 产物都只存在于文档命令里；以及条款 / 隐私页的联系邮箱曾靠
# 构建期占位值注入，容易被原样带上线。
#
# 用法（在项目根目录或任意目录执行均可）：
#   bash deploy/production/build-release.sh
# 可覆盖：RELEASE_DIR（默认 ./dist-release）、GO_BIN（默认 go）、
#         PUBLIC_BASE_URL（默认 https://blogroam.sumora.cn，换域名时覆盖）。
#
# 联系邮箱是站点级常量（web/src/lib/legal.ts 的 CONTACT_EMAIL，固定为
# hello@blogroam.com），不再接受构建期注入：唯一对外地址写死在一处，
# 避免某个构建环境用另一个值把条款 / 隐私页的邮箱带偏。
#
# 产物目录若已存在会直接报错退出（脚本不删除任何既有文件），请先移走或换 RELEASE_DIR。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
OUT="${RELEASE_DIR:-$ROOT/dist-release}"
GO_BIN="${GO_BIN:-go}"

# --- 1. 上线硬校验：联系邮箱必须是唯一正式地址 -----------------------------
CONTACT_EMAIL="hello@blogroam.com"
if [ "${PUBLIC_CONTACT_EMAIL:-}" != "" ] && [ "$PUBLIC_CONTACT_EMAIL" != "$CONTACT_EMAIL" ]; then
  echo "错误：PUBLIC_CONTACT_EMAIL=$PUBLIC_CONTACT_EMAIL 与站点常量 $CONTACT_EMAIL 不一致；本站联系方式统一为 $CONTACT_EMAIL" >&2
  exit 1
fi
if [ "${PUBLIC_USE_MOCK:-}" = "1" ]; then
  echo "错误：PUBLIC_USE_MOCK=1 会让前端走假数据，拒绝构建上线产物" >&2
  exit 1
fi

# --- 1b. 站点绝对地址（SEO / GEO 产物需要）---------------------------------
# canonical、sitemap.xml、og:url、llms.txt 里的链接都取自 lib/seo.ts 的
# PUBLIC_SITE_URL / PUBLIC_BASE_URL。正式域名已定稿，默认注入；将来切到
# blogroam.com 时用 PUBLIC_BASE_URL=https://blogroam.com 覆盖本默认值。
# 允许降级成相对路径会造成产物域名与实际站点不符，这里改为直接拒绝。
SITE_BASE_URL="${PUBLIC_BASE_URL:-https://blogroam.sumora.cn}"
case "$SITE_BASE_URL" in
  ''|*REPLACE_ME*|*example.com*|*example.net*|*example.org*)
    echo "错误：PUBLIC_BASE_URL 是占位值：$SITE_BASE_URL（请注入正式站点地址）" >&2
    exit 1 ;;
esac

if [ -e "$OUT" ]; then
  echo "错误：产物目录已存在：$OUT（请先移走，或设置 RELEASE_DIR）" >&2
  exit 1
fi
mkdir -p "$OUT"

echo "[1/5] 交叉编译 Go 单二进制（CGO_ENABLED=0 / linux-amd64）"
( cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
    "$GO_BIN" build -ldflags="-s -w" -o "$OUT/blogfeed" ./cmd/blogfeed )
# Windows/Git Bash 下交叉编译产物不会自带 +x；在 Linux 构建机上 chmod 生效，
# 上传后 release.sh 的 install -m 0755 也会兜底。故下面只校验文件非空，不校验 -x。
chmod 0755 "$OUT/blogfeed" 2>/dev/null || true

echo "[2/5] 构建 Astro 静态产物（直出发布目录，注入正式站点地址）"
# 直接把 outDir 指到发布包的 web/：原先「构建到 web/dist 再 cp」会被并行的
# dev server / 另一次 astro build 覆盖（实测曾把占位邮箱带进发布包）。
# Windows/Git Bash 下把路径转成 C:/... 形式，Node 才能正确解析绝对路径。
case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) OUT_WEB="$(cygpath -m "$OUT/web")" ;;
  *) OUT_WEB="$OUT/web" ;;
esac
mkdir -p "$OUT/web"
BUILD_WARN=0
if ! ( cd "$ROOT/web" && PUBLIC_BASE_URL="$SITE_BASE_URL" \
        npm run build -- --outDir "$OUT_WEB" ); then
  # Astro 在构建末尾清理 web/.astro 缓存；某些受管环境会拦截删除并返回非零，
  # 但静态页此时已全部写完。是否可用交给 [4/5] 的产物校验判定，不静默放行。
  echo "警告：astro build 返回非零，将依据产物校验决定是否可用" >&2
  BUILD_WARN=1
fi

echo "[3/5] 收集迁移与运维文件"
cp -R "$ROOT/migrations" "$OUT/migrations"
mkdir -p "$OUT/deploy"
cp "$ROOT/deploy/release.sh" "$ROOT/deploy/rollback.sh" \
   "$ROOT/deploy/backup.sh" "$ROOT/deploy/restore-check.sh" "$OUT/deploy/"
cp -R "$ROOT/deploy/production" "$OUT/deploy/production"

echo "[4/5] 产物校验"
if grep -R -q 'hello@example.com' "$OUT/web"; then
  echo "错误：静态产物里仍含占位联系邮箱，站点联系地址未生效" >&2
  exit 1
fi
# 正式联系邮箱必须出现在法务页 / 关于页 / 反馈页的产物里；缺了说明常量改错或页面没读它。
if ! grep -R -q -- "$CONTACT_EMAIL" "$OUT/web"; then
  echo "错误：静态产物里没有找到 $CONTACT_EMAIL，联系邮箱常量未生效" >&2
  exit 1
fi
# SEO / GEO 产物必须随静态外壳一起发布，缺一个就等于抓取链路断了。
for seo_file in robots.txt sitemap.xml llms.txt llms-full.txt; do
  if [ ! -s "$OUT/web/$seo_file" ]; then
    echo "错误：缺少 SEO/GEO 产物 web/$seo_file" >&2
    exit 1
  fi
done
# 404.html 是生产 Caddy handle_errors 404 的响应体。try_files 末项不再兜底到
# /index.html，缺了它，所有错路径会退化成空 404（甚至被当成配置故障）。
if [ ! -s "$OUT/web/404.html" ]; then
  echo "错误：缺少 web/404.html（生产 Caddy handle_errors 404 依赖它）" >&2
  exit 1
fi
# 注入了正式地址却没出现在 sitemap 里，说明构建期变量没传到前端。
if [ -n "$SITE_BASE_URL" ] && ! grep -Fq -- "$SITE_BASE_URL" "$OUT/web/sitemap.xml"; then
  echo "错误：sitemap.xml 未使用 PUBLIC_BASE_URL=$SITE_BASE_URL，构建期注入未生效" >&2
  exit 1
fi
if [ ! -s "$OUT/blogfeed" ] || [ ! -f "$OUT/web/index.html" ]; then
  echo "错误：产物不完整（缺 blogfeed 或 web/index.html）" >&2
  exit 1
fi
if [ "$BUILD_WARN" = "1" ]; then
  echo "提示：astro build 曾非零退出，但以上产物校验全部通过（缓存目录清理受限）" >&2
fi

echo "[5/5] 生成发布留痕 RELEASE_INFO.txt"
DIRTY="$(git -C "$ROOT" status --porcelain 2>/dev/null | wc -l | tr -d ' ')"
{
  echo "构建时间(UTC): $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "git HEAD:      $(git -C "$ROOT" rev-parse --short HEAD 2>/dev/null || echo 'unknown')"
  echo "未提交变更数:  ${DIRTY:-unknown}"
  echo "Go:            $("$GO_BIN" version 2>/dev/null || echo 'unknown')"
  echo "迁移版本数:    $(ls -1 "$ROOT"/migrations/*.up.sql | wc -l | tr -d ' ')"
  echo "联系邮箱:      $CONTACT_EMAIL"
  echo "站点地址:      $SITE_BASE_URL"
  echo "构建告警:      $BUILD_WARN（0=正常；1=astro build 非零但产物校验通过）"
  echo "目标平台:      linux/amd64, CGO_ENABLED=0"
} > "$OUT/RELEASE_INFO.txt"

echo
echo "产物已生成：$OUT"
cat "$OUT/RELEASE_INFO.txt"
if [ "${DIRTY:-0}" != "0" ]; then
  echo
  echo "提示：工作区有 $DIRTY 个未提交/未跟踪变更。上线前请确认产物对应的代码已落地一次提交，"
  echo "      否则从 Git 部署会与本产物不一致（尤其注意新增迁移文件是否仍是未跟踪状态）。"
fi
