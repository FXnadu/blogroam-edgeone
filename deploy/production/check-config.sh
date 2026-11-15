#!/usr/bin/env bash
# 生产配置自检：域名一致性、占位残留、必填凭据、Caddy drop-in 与产物。
#
# 用法：
#   bash deploy/production/check-config.sh [env文件] [域名]
# 默认：/etc/blogroam.env、BLOGROAM_DOMAIN 环境变量或 blogroam.sumora.cn。
# 可用环境变量覆盖路径：BLOGROAM_DROPIN、BLOGROAM_RELEASE_ROOT；
# 设 CHECK_ARTIFACTS=1 时额外检查已上传的产物目录。
#
# 退出码 0 = 全部自动检查通过；1 = 有阻塞项。GitHub OAuth App 设置、
# DNS 解析、SPF/DKIM 属于外部系统，脚本只提示、不能代替人工确认。

set -uo pipefail

ENV_FILE="${1:-/etc/blogroam.env}"
DOMAIN="${2:-${BLOGROAM_DOMAIN:-blogroam.sumora.cn}}"
DROPIN="${BLOGROAM_DROPIN:-/etc/systemd/system/caddy.service.d/10-blogroam.conf}"
ROOT="${BLOGROAM_RELEASE_ROOT:-/opt/blogroam}"

fail=0
ok()   { printf '  OK    %s\n' "$1"; }
bad()  { printf '  FAIL  %s\n' "$1"; fail=1; }
warn() { printf '  NOTE  %s\n' "$1"; }

printf '配置自检：env=%s  域名=%s\n' "$ENV_FILE" "$DOMAIN"

if [ ! -r "$ENV_FILE" ]; then
  bad "env 文件不存在或不可读：$ENV_FILE"
  printf '\n结论：未通过（文件缺失）\n'
  exit 1
fi
ok "env 文件可读"

# 生产 env 含 SMTP 授权码与 GitHub OAuth client_secret（X-04 S-07）。
# 其他用户可读等于凭据泄露，权限必须收紧到 0640 或更严；只查「other」位，
# 0640 / 0600 放行，0644 / 0666 一律判失败。
env_mode=$(stat -c '%a' "$ENV_FILE" 2>/dev/null || stat -f '%Lp' "$ENV_FILE" 2>/dev/null || true)
if [ -n "$env_mode" ] && [ $(( 8#$env_mode & 007 )) -ne 0 ]; then
  bad "env 文件对其他用户可读可写（$env_mode），请执行：chmod 0640 $ENV_FILE && chown blogroam:blogroam $ENV_FILE"
else
  ok "env 文件权限收紧（${env_mode:-无法判定}）"
fi

# 只取非注释行的 KEY=VALUE；值里允许出现 '='（口令常见），用 cut -d= -f2- 保留。
get() {
  grep -E "^[[:space:]]*$1=" "$ENV_FILE" | tail -1 | cut -d= -f2- \
    | sed 's/^[[:space:]]*//; s/[[:space:]]*$//'
}

leftovers=$(awk '!/^[[:space:]]*#/ && /REPLACE_ME|example\.(com|org|net)/ {print "第" NR "行: " $0}' "$ENV_FILE")
if [ -n "$leftovers" ]; then
  bad "仍有未替换的占位值："
  printf '%s\n' "$leftovers" | sed 's/^/        /'
else
  ok "无 REPLACE_ME / example.* 占位残留"
fi

expected_base="https://$DOMAIN"
base=$(get PUBLIC_BASE_URL)
[ "$base" = "$expected_base" ] && ok "PUBLIC_BASE_URL = $base" \
  || bad "PUBLIC_BASE_URL 应为 $expected_base，实际为 '${base:-<空>}'"

expected_cb="$expected_base/api/v1/auth/github/callback"
cb=$(get OAUTH_REDIRECT_URI)
[ "$cb" = "$expected_cb" ] && ok "OAUTH_REDIRECT_URI 与域名一致" \
  || bad "OAUTH_REDIRECT_URI 应为 $expected_cb，实际为 '${cb:-<空>}'"

secure=$(get COOKIE_SECURE)
[ "$secure" = "true" ] && ok "COOKIE_SECURE=true" \
  || bad "COOKIE_SECURE 必须为 true，实际为 '${secure:-<空>}'"

for key in OAUTH_CLIENT_ID OAUTH_CLIENT_SECRET SMTP_HOST SMTP_USERNAME SMTP_PASSWORD SMTP_FROM; do
  value=$(get "$key")
  [ -n "$value" ] && ok "$key 已填写" || bad "$key 未填写"
done

port=$(get SMTP_PORT)
[ "${port:-465}" = "465" ] && ok "SMTP_PORT=465（隐式 SSL）" \
  || warn "SMTP_PORT=${port:-465}：当前实现固定隐式 SSL，非 465 需先确认服务端支持"

if [ -r "$DROPIN" ]; then
  dropin_domain=$(grep -E '^[[:space:]]*Environment=BLOGROAM_DOMAIN=' "$DROPIN" | tail -1 | sed 's/.*=//' | tr -d '\r')
  [ "$dropin_domain" = "$DOMAIN" ] && ok "Caddy drop-in 域名一致（$dropin_domain）" \
    || bad "Caddy drop-in 域名为 '${dropin_domain:-<空>}'，应为 $DOMAIN"
else
  bad "Caddy drop-in 不存在或不可读：$DROPIN"
fi

if [ "${CHECK_ARTIFACTS:-0}" = "1" ]; then
  # build-release.sh 把 web/dist/. 复制到发布包的 web/，index.html 直接在 web/ 下。
  # 404.html 缺失时 Caddy 的 handle_errors 404 无响应体可发，错路径会变成空 404。
  for path in "$ROOT/web/index.html" "$ROOT/web/404.html" "$ROOT/web/sitemap.xml" "$ROOT/migrations" "$ROOT/deploy/backup.sh"; do
    [ -e "$path" ] && ok "产物存在 $path" || bad "产物缺失 $path"
  done
  # 防止「换了域名但上传的还是旧域名构建的静态外壳」。
  if [ -r "$ROOT/web/sitemap.xml" ] && ! grep -Fq "https://$DOMAIN" "$ROOT/web/sitemap.xml"; then
    bad "sitemap.xml 里没有 https://$DOMAIN，静态产物可能是用旧域名构建的"
  fi
else
  warn "未检查产物目录（需要时设 CHECK_ARTIFACTS=1）"
fi

warn "人工确认：域名 A/AAAA 已指向本机、GitHub OAuth App 的 Homepage/callback 已是 $DOMAIN、发信域 SPF/DKIM/DMARC 已生效"

printf '\n'
if [ "$fail" -ne 0 ]; then
  printf '结论：未通过，请修复以上 FAIL 项后再上线。\n'
  exit 1
fi
printf '结论：自动检查全部通过（域名 %s）。\n' "$DOMAIN"
