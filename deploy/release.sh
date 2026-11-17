#!/usr/bin/env bash
# release.sh · 发布新二进制（X-05 §5 / T-5.3 / T-5.4）
# 用法: release.sh <新二进制路径>
# 流程: 配置自检 -> 停 serve -> 备份当前二进制为 .prev -> 替换新二进制 -> migrate up -> 启 serve -> 健康检查
# 任一步失败只打印回滚提示（不自动回滚），由运维执行 rollback.sh。
# 配置自检在停服务前执行，失败时当前服务保持不动。
# 注：cmd/admin 真实签名是 `<bin> <子命令>`，usage 里的 "admin" 只是命令组名、
#     不是参数（脚本此前误加 admin 前缀，T-5.4 修复）。
# 可覆盖: BLOGROAM_BIN / BLOGROAM_HOME / BLOGROAM_CONFIG / HTTP_PORT / SERVICE /
#         CHECK_CONFIG / BLOGROAM_DOMAIN
set -euo pipefail

if [ "$#" -ne 1 ]; then
  echo "用法：$0 <新二进制路径>" >&2
  exit 1
fi

# 先转绝对路径，后面 cd 到安装目录不会让相对路径失效。
NEW_BIN="$(realpath "$1")"
if [ ! -f "$NEW_BIN" ]; then
  echo "错误：新二进制不存在：$NEW_BIN" >&2
  exit 1
fi

BLOGROAM_BIN="${BLOGROAM_BIN:-/usr/local/bin/blogfeed}"
PREV_BIN="$BLOGROAM_BIN.prev"
BLOGROAM_HOME="${BLOGROAM_HOME:-/opt/blogroam}"
BLOGROAM_CONFIG="${BLOGROAM_CONFIG:-/etc/blogroam.env}"
HTTP_PORT="${HTTP_PORT:-8090}"
SERVICE="${SERVICE:-blogfeed-serve}"
BASE_URL="http://127.0.0.1:${HTTP_PORT}"

# 0) 配置自检：发布前自动执行 check-config.sh，不再依赖运维记得手动跑。
# 必须放在停服务之前；配置不合格直接退出，旧版本继续提供服务。
CHECK_CONFIG="${CHECK_CONFIG:-$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/production/check-config.sh}"
if [ ! -f "$CHECK_CONFIG" ]; then
  echo "错误：找不到配置自检脚本 $CHECK_CONFIG（发布包需包含 deploy/production/check-config.sh）" >&2
  exit 1
fi
echo "== 配置自检：$CHECK_CONFIG =="
if [ -n "${BLOGROAM_DOMAIN:-}" ]; then
  bash "$CHECK_CONFIG" "$BLOGROAM_CONFIG" "$BLOGROAM_DOMAIN"
else
  bash "$CHECK_CONFIG" "$BLOGROAM_CONFIG"
fi

on_error() {
  echo "" >&2
  echo "发布未成功完成（有命令执行失败）。当前二进制已备份为 $PREV_BIN。" >&2
  echo "请人工检查 systemctl status $SERVICE 与 journalctl -u $SERVICE；" >&2
  echo "如需回滚：bash rollback.sh <迁移目标版本>（先确认对应 down 脚本存在）。" >&2
  echo "若发布前暂停了 crawl timer，回滚或收尾后记得恢复并确认 crawl_runs 无 running 残留。" >&2
}
trap on_error ERR

health_check() {
  local i
  for i in 1 2 3 4 5 6 7 8 9 10; do
    if curl --noproxy '*' -fsS "$BASE_URL/healthz" >/dev/null 2>&1; then
      # 一次公开读，确认 API 可用（X-05 §5 发布验证）。
      curl --noproxy '*' -fsS "$BASE_URL/api/v1/feed" >/dev/null
      echo "健康检查通过：/healthz 与 /api/v1/feed"
      return 0
    fi
    sleep 1
  done
  echo "健康检查失败：/healthz 在等待后仍不可用" >&2
  return 1
}

echo "== 发布开始：$NEW_BIN =="
echo "提示：发布窗口可先暂停 crawl timer（systemctl stop blogfeed-crawl.timer），"
echo "      避免新旧二进制同时写库；发布后恢复并确认 crawl_runs 无 running 残留（X-05 §5 / C-12）。"

# 1) 停 serve：必须先停，否则替换正在执行的二进制会触发 ETXTBSY。
systemctl stop "$SERVICE"

# 2) 备份当前二进制为 .prev（回滚时换回这一份）。
cp -f "$BLOGROAM_BIN" "$PREV_BIN"
echo "已备份当前二进制为 $PREV_BIN"

# 3) 替换新二进制。
install -m 0755 "$NEW_BIN" "$BLOGROAM_BIN"
echo "已替换 $BLOGROAM_BIN"

# 4) 迁移 up：cmd/admin 对 migrate 子命令不自动 MigrateUp，此处显式执行。
# 配置注入：环境变量 > BLOGROAM_CONFIG 文件 > 默认值。
if [ -f "$BLOGROAM_CONFIG" ]; then
  export BLOGROAM_CONFIG
else
  echo "提示：未找到 $BLOGROAM_CONFIG，本次运行依赖已注入的环境变量。" >&2
  unset BLOGROAM_CONFIG
fi
cd "$BLOGROAM_HOME"
"$BLOGROAM_BIN" migrate up

# 5) 启 serve。
systemctl start "$SERVICE"

# 6) 健康检查。
health_check

trap - ERR
echo "== 发布完成 =="
echo "收尾：恢复 crawl timer（systemctl start blogfeed-crawl.timer），并确认 crawl_runs 无 running 残留。"
