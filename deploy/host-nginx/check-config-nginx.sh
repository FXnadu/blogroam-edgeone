#!/usr/bin/env bash
# check-config-nginx.sh · site-local replacement for deploy/production/check-config.sh
#
# Why this exists: the stock check-config.sh validates the Caddy drop-in
# (/etc/systemd/system/caddy.service.d/10-blogroam.conf) and the Caddyfile.
# This host serves BlogRoam through **nginx**, because nginx already owns 80/443
# for five other vhosts (j.sumora.cn, cmt.*, pic.denjuy.com, dwx-comment).
# Everything else (env keys, placeholders, credentials, artifacts, TLS) is checked
# with the same rules as the stock script.
#
# Usage:
#   bash /opt/blogroam/site/check-config-nginx.sh [env_file] [domain]
#
# 仓库位置：deploy/host-nginx/check-config-nginx.sh（源，改这里）
# 服务器位置：/opt/blogroam/site/check-config-nginx.sh（运行副本）
#
# Release with it:
#   CHECK_CONFIG=/opt/blogroam/site/check-config-nginx.sh \
#     bash /opt/blogroam/deploy/release.sh /path/to/new/blogfeed
#
# ASCII only: keep this file free of non-ASCII so it survives any pipe/encoding hop.

set -uo pipefail

ENV_FILE="${1:-/etc/blogroam.env}"
DOMAIN="${2:-blogroam.sumora.cn}"
ROOT="/opt/blogroam"
NGINX_SITE="/etc/nginx/sites-available/blogroam.sumora.cn"

fail=0
ok()   { echo "  OK    $*"; }
bad()  { echo "  FAIL  $*"; fail=1; }
note() { echo "  NOTE  $*"; }

echo "config self-check (nginx variant): env=$ENV_FILE domain=$DOMAIN"
echo

# ---------- env file ----------
if [ -r "$ENV_FILE" ]; then ok "env file readable"; else bad "env file not readable: $ENV_FILE"; fi

perm=$(stat -c '%a' "$ENV_FILE" 2>/dev/null || echo '?')
if [ "$perm" = "640" ]; then ok "env perms 640"; else bad "env perms are $perm, expected 640"; fi

owner=$(stat -c '%U:%G' "$ENV_FILE" 2>/dev/null || echo '?')
if [ "$owner" = "root:blogroam" ]; then ok "env owner root:blogroam"; else bad "env owner is $owner, expected root:blogroam"; fi

# Only non-comment lines count: comments legitimately mention the placeholder name.
if grep -vE '^[[:space:]]*#' "$ENV_FILE" | grep -qE 'REPLACE_ME'; then
  bad "REPLACE_ME placeholder still present in a value"
else
  ok "no placeholder left in values"
fi

get() { grep -E "^$1=" "$ENV_FILE" | head -1 | cut -d= -f2-; }

# ---------- required values ----------
if [ "$(get APP_ENV)" = "production" ]; then ok "APP_ENV=production"; else bad "APP_ENV is '$(get APP_ENV)', must be production"; fi

if [ "$(get PUBLIC_BASE_URL)" = "https://$DOMAIN" ]; then
  ok "PUBLIC_BASE_URL = https://$DOMAIN"
else
  bad "PUBLIC_BASE_URL is '$(get PUBLIC_BASE_URL)', expected https://$DOMAIN"
fi

if [ "$(get COOKIE_SECURE)" = "true" ]; then ok "COOKIE_SECURE=true"; else bad "COOKIE_SECURE is '$(get COOKIE_SECURE)'"; fi

case "$(get OAUTH_REDIRECT_URI)" in
  "https://$DOMAIN/"*) ok "OAUTH_REDIRECT_URI under $DOMAIN" ;;
  *) bad "OAUTH_REDIRECT_URI '$(get OAUTH_REDIRECT_URI)' not under https://$DOMAIN" ;;
esac

if [ -n "$(get OAUTH_CLIENT_ID)" ]; then ok "OAUTH_CLIENT_ID set"; else bad "OAUTH_CLIENT_ID missing"; fi
if [ -n "$(get OAUTH_CLIENT_SECRET)" ]; then ok "OAUTH_CLIENT_SECRET set"; else bad "OAUTH_CLIENT_SECRET missing"; fi

if [ -n "$(get SMTP_HOST)" ]; then ok "SMTP_HOST set"; else bad "SMTP_HOST missing"; fi
if [ -n "$(get SMTP_USERNAME)" ]; then ok "SMTP_USERNAME set"; else bad "SMTP_USERNAME missing"; fi
if [ -n "$(get SMTP_PASSWORD)" ]; then ok "SMTP_PASSWORD set"; else bad "SMTP_PASSWORD missing"; fi
if [ -n "$(get SMTP_FROM)" ]; then ok "SMTP_FROM set"; else bad "SMTP_FROM missing"; fi
if [ "$(get SMTP_PORT)" = "465" ]; then ok "SMTP_PORT=465 (implicit SSL)"; else bad "SMTP_PORT must be 465, got '$(get SMTP_PORT)'"; fi

# ---------- nginx ----------
if [ -r "$NGINX_SITE" ]; then ok "nginx vhost present"; else bad "nginx vhost missing: $NGINX_SITE"; fi

if grep -q "server_name $DOMAIN;" "$NGINX_SITE" 2>/dev/null; then
  ok "nginx server_name matches $DOMAIN"
else
  bad "nginx server_name does not match $DOMAIN"
fi

# proxy_pass lives in the shared snippet, not in the vhost file itself.
if grep -rqs 'proxy_pass http://127.0.0.1:8090' "$NGINX_SITE" /etc/nginx/snippets/blogroam-proxy.conf 2>/dev/null; then
  ok "nginx proxies to 127.0.0.1:8090"
else
  bad "nginx proxy_pass to 127.0.0.1:8090 missing (vhost + snippet)"
fi

if grep -q 'X-Forwarded-For \$remote_addr' /etc/nginx/snippets/blogroam-proxy.conf 2>/dev/null; then
  ok "XFF overwritten with real client IP (not appended)"
else
  bad "XFF snippet must set X-Forwarded-For to \$remote_addr"
fi

if grep -q '^\s*gzip on;' "$NGINX_SITE" 2>/dev/null; then ok "nginx gzip on"; else bad "nginx gzip not enabled"; fi
if grep -qF 'Cache-Control "public, max-age=31536000, immutable"' "$NGINX_SITE" 2>/dev/null; then
  ok "immutable cache header for /_astro"
else
  bad "immutable cache header for /_astro missing"
fi
if grep -qF 'Cache-Control "no-cache"' "$NGINX_SITE" 2>/dev/null; then ok "no-cache default header"; else bad "no-cache default header missing"; fi

if [ -L /etc/nginx/sites-enabled/blogroam.sumora.cn ]; then
  ok "nginx vhost enabled (symlink present)"
else
  bad "nginx vhost not enabled: /etc/nginx/sites-enabled/blogroam.sumora.cn"
fi

if command -v nginx >/dev/null 2>&1; then
  if nginx -t >/dev/null 2>&1; then ok "nginx -t passes"; else bad "nginx -t failed"; fi
fi

# ---------- TLS ----------
CERT="/etc/letsencrypt/live/$DOMAIN/fullchain.pem"
if [ -s "$CERT" ]; then
  ok "TLS cert present (expires: $(openssl x509 -enddate -noout -in "$CERT" 2>/dev/null | cut -d= -f2))"
else
  bad "TLS cert missing: $CERT"
fi

# ---------- artifacts ----------
for f in web/index.html web/404.html web/sitemap.xml migrations deploy/backup.sh deploy/release.sh; do
  if [ -e "$ROOT/$f" ]; then ok "artifact $f"; else bad "artifact missing: $ROOT/$f"; fi
done

echo
if [ "$fail" -ne 0 ]; then
  echo "result: FAILED - fix the FAIL items before releasing (service left untouched)"
  exit 1
fi
echo "result: PASSED"
note "manual items: DNS A/AAAA points here, GitHub OAuth app callback, SPF/DKIM/DMARC"
exit 0
