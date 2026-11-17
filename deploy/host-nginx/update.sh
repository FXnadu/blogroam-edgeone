#!/usr/bin/env bash
# update.sh · 更新已部署的 BlogRoam（本机口径：nginx 反代，非 Caddy）
#
# 仓库位置：deploy/host-nginx/update.sh（源，改这里）
# 服务器位置：/opt/blogroam/site/update.sh（运行副本，改完要重新 scp 过去）
#
# 用法：
#   bash /opt/blogroam/site/update.sh /tmp/blogroam-release.tar.gz
#
# 与 deploy/release.sh 的分工（重要）：
#   release.sh 只管「二进制」：配置自检 → 停 serve → 备份 .prev → 换二进制
#                              → migrate up → 起 serve → 健康检查
#   web/ migrations/ deploy/ 这三样 release.sh 不碰，由本脚本先同步到位。
#
# 为什么迁移目录必须先落位：release.sh 内部执行的 `blogfeed migrate up` 读的是
# /opt/blogroam/migrations。若先跑 release.sh 再拷迁移，会出现「新二进制 + 旧库」，
# 典型的后果是启动就报缺表。
#
# 本脚本**不碰**的东西：
#   /etc/blogroam.env     生产配置（只有换 OAuth/SMTP/域名时才手工改）
#   /opt/blogroam/data/   SQLite 库，代码更新永远不覆盖
#   /var/backups/blogroam 快照
#   /opt/blogroam/site/   本目录（部署事实文档 + 自检 + 本脚本）
#   /etc/nginx/...        反代配置

set -euo pipefail

TARBALL="${1:-}"
if [ -z "$TARBALL" ] || [ ! -f "$TARBALL" ]; then
  echo "用法：$0 <发布包.tar.gz>" >&2
  echo "  发布包由本地 deploy/production/build-release.sh 生成（含 blogfeed / web / migrations / deploy）" >&2
  exit 1
fi

HOME_DIR=/opt/blogroam
STAGE=/opt/blogroam-staging
CHECK=/opt/blogroam/site/check-config-nginx.sh
DATA="$HOME_DIR/data"

log()  { echo "[$(date '+%H:%M:%S')] $*"; }
fail() { echo "[$(date '+%H:%M:%S')] 错误：$*" >&2; exit 1; }

[ -x "$CHECK" ] || fail "缺少配置自检脚本 $CHECK"

echo "== BlogRoam 更新开始：$TARBALL =="

# ---------- 1) 解包与产物校验 ----------
log "1/8 解包"
rm -rf "$STAGE"; mkdir -p "$STAGE"
tar -xzf "$TARBALL" -C "$STAGE" || fail "解包失败，确认是 build-release.sh 产出的 tar.gz"

for f in blogfeed web/index.html web/404.html migrations deploy/backup.sh deploy/release.sh; do
  [ -e "$STAGE/$f" ] || fail "发布包不完整，缺 $f"
done
file "$STAGE/blogfeed" | grep -q ELF || fail "blogfeed 不是 Linux ELF（可能打错了平台）"
log "    产物完整，二进制 $(du -h "$STAGE/blogfeed" | cut -f1)"

# ---------- 2) 迁移差异预告 ----------
log "2/8 迁移差异"
CUR_VER=$(ls -1 "$HOME_DIR/migrations"/*.up.sql 2>/dev/null | wc -l | tr -d ' ')
NEW_VER=$(ls -1 "$STAGE/migrations"/*.up.sql | wc -l | tr -d ' ')
echo "    当前 $CUR_VER 个迁移文件，新包 $NEW_VER 个"
if [ "$NEW_VER" -gt "$CUR_VER" ]; then
  echo "    将新应用以下迁移（会改动数据，请确认备份可用）："
  comm -13 <(ls -1 "$HOME_DIR/migrations"/*.up.sql 2>/dev/null | xargs -n1 basename | sort) \
           <(ls -1 "$STAGE/migrations"/*.up.sql | xargs -n1 basename | sort) | sed 's/^/      + /'
elif [ "$NEW_VER" -lt "$CUR_VER" ]; then
  fail "新包的迁移文件比当前少（$NEW_VER < $CUR_VER），疑似用旧产物覆盖生产库，已中止"
fi

# ---------- 3) 配置自检（不改动任何状态，失败即中止）----------
log "3/8 配置自检"
bash "$CHECK" || fail "配置自检未通过，服务保持原样"

# ---------- 4) 更新前备份数据库 ----------
log "4/8 备份数据库"
runuser -u blogroam -- bash "$HOME_DIR/deploy/backup.sh" | tail -2 || fail "备份失败，已中止（此时什么都没改）"

# ---------- 5) 停 crawl timer，避免新旧二进制同时写库 ----------
log "5/8 暂停 crawl timer"
systemctl stop blogfeed-crawl.timer 2>/dev/null || true

# ---------- 6) 同步静态站 / 迁移 / 运维脚本 ----------
log "6/8 同步 web、migrations、deploy"

# web：先拷到 web.new 再换名，避免出现「目录已删、新目录还没拷完」的空窗
rm -rf "$HOME_DIR/web.new"
cp -R "$STAGE/web" "$HOME_DIR/web.new"
if [ -d "$HOME_DIR/web" ]; then mv "$HOME_DIR/web" "$HOME_DIR/web.old"; fi
mv "$HOME_DIR/web.new" "$HOME_DIR/web"
rm -rf "$HOME_DIR/web.old"
log "    静态站已更新（$(find "$HOME_DIR/web" -name '*.html' | wc -l | tr -d ' ') 个 HTML）"

rm -rf "$HOME_DIR/migrations.new"
cp -R "$STAGE/migrations" "$HOME_DIR/migrations.new"
if [ -d "$HOME_DIR/migrations" ]; then mv "$HOME_DIR/migrations" "$HOME_DIR/migrations.old"; fi
mv "$HOME_DIR/migrations.new" "$HOME_DIR/migrations"
rm -rf "$HOME_DIR/migrations.old"

cp -R "$STAGE/deploy/." "$HOME_DIR/deploy/"
chown -R blogroam:blogroam "$HOME_DIR/web" "$HOME_DIR/migrations" "$HOME_DIR/deploy"
chmod 0755 "$HOME_DIR"

# ---------- 7) 交给 release.sh：换二进制 + migrate up + 起服 + 健康检查 ----------
log "7/8 发布二进制（release.sh）"
if ! CHECK_CONFIG="$CHECK" BLOGROAM_DOMAIN=blogroam.sumora.cn \
     bash "$HOME_DIR/deploy/release.sh" "$STAGE/blogfeed"; then
  # release.sh 失败时服务是停着的，这里给出可执行的收尾动作
  echo "[$(date '+%H:%M:%S')] release.sh 失败，尝试收尾" >&2
  chown -R blogroam:blogroam "$DATA" 2>/dev/null || true
  systemctl start blogfeed-serve 2>/dev/null || true
  sleep 3
  if curl --noproxy '*' -fsS -m 5 http://127.0.0.1:8090/healthz >/dev/null 2>&1; then
    echo "    服务已恢复健康（旧二进制 .prev 仍在，可择机用 rollback.sh）" >&2
  else
    echo "    服务仍不健康，请立刻执行：" >&2
    echo "      systemctl status blogfeed-serve; journalctl -u blogfeed-serve -n 80 --no-pager" >&2
    echo "      回滚：cp -f /usr/local/bin/blogfeed.prev /usr/local/bin/blogfeed && systemctl start blogfeed-serve" >&2
  fi
  systemctl start blogfeed-crawl.timer 2>/dev/null || true
  exit 1
fi

# 防御性收尾：万一 migrate 在异常路径下留下了 root 属主的 WAL
chown -R blogroam:blogroam "$DATA" 2>/dev/null || true

# ---------- 8) 恢复 timer + 验收 ----------
log "8/8 恢复 crawl timer 并验收"
systemctl start blogfeed-crawl.timer 2>/dev/null || true
sleep 1

BASE=https://blogroam.sumora.cn
h=$(curl -sS -m 10 -o /dev/null -w '%{http_code}' "$BASE/healthz" || echo 000)
f=$(curl -sS -m 10 -o /dev/null -w '%{http_code}' "$BASE/api/v1/feed" || echo 000)
i=$(curl -sS -m 10 -o /dev/null -w '%{http_code}' "$BASE/" || echo 000)
n=$(curl -sS -m 10 -o /dev/null -w '%{http_code}' "$BASE/no-such-page" || echo 000)

echo "    /healthz=$h  /api/v1/feed=$f  /=$i  /no-such-page=$n（期望 200/200/200/404）"
echo "    二进制：$(ls -lh /usr/local/bin/blogfeed | awk '{print $5}')  回滚备胎：$(ls -lh /usr/local/bin/blogfeed.prev 2>/dev/null | awk '{print $5}')"
echo "    数据库：$(ls -lh "$DATA/blogroam.db" | awk '{print $5}')（本次未改动，只可能被迁移改 schema）"
echo "    数据库最近快照：$(ls -1t /var/backups/blogroam/*.db 2>/dev/null | head -1)"

if [ "$h" != "200" ] || [ "$f" != "200" ] || [ "$i" != "200" ] || [ "$n" != "404" ]; then
  echo "== 验收未通过，请检查上面四项 ==" >&2
  exit 1
fi

rm -rf "$STAGE"
echo "== 更新完成 =="
