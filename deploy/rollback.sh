#!/usr/bin/env bash
# rollback.sh · 回滚到上一版二进制（X-05 §5 / T-5.4）
# 用法: rollback.sh <迁移目标版本>      # 该版本传给 blogfeed migrate down <版本>
# 流程: 停 serve -> 换回 .prev 二进制 -> migrate down <版本> -> 启 serve -> 健康检查
# 注：cmd/admin 真实签名是 `<bin> <子命令>`，usage 里的 "admin" 只是命令组名、
#     不是参数（脚本此前误加 admin 前缀，T-5.4 修复）。
# 可覆盖: BLOGROAM_BIN / BLOGROAM_HOME / BLOGROAM_CONFIG / HTTP_PORT / SERVICE
set -euo pipefail

if [ "$#" -ne 1 ]; then
  echo "用法：$0 <迁移目标版本>" >&2
  exit 1
fi

TO_VERSION="$1"
case "$TO_VERSION" in
  ''|*[!0-9]*)
    echo "错误：迁移目标版本必须是非负整数，当前为 $TO_VERSION" >&2
    exit 1
    ;;
esac

BLOGROAM_BIN="${BLOGROAM_BIN:-/usr/local/bin/blogfeed}"
PREV_BIN="$BLOGROAM_BIN.prev"
BLOGROAM_HOME="${BLOGROAM_HOME:-/opt/blogroam}"
BLOGROAM_CONFIG="${BLOGROAM_CONFIG:-/etc/blogroam.env}"
HTTP_PORT="${HTTP_PORT:-8090}"
SERVICE="${SERVICE:-blogfeed-serve}"
BASE_URL="http://127.0.0.1:${HTTP_PORT}"

if [ ! -f "$PREV_BIN" ]; then
  echo "错误：未找到上一版二进制 $PREV_BIN，无法回滚（请确认 release.sh 曾成功执行）。" >&2
  exit 1
fi

on_error() {
  echo "" >&2
  echo "回滚未成功完成，请人工检查 systemctl status $SERVICE 与 journalctl -u $SERVICE。" >&2
  echo "如数据不一致或 down 迁移无法回退，请改用最近一次一致性快照恢复（见 README.md）。" >&2
}
trap on_error ERR

health_check() {
  local i
  for i in 1 2 3 4 5 6 7 8 9 10; do
    if curl --noproxy '*' -fsS "$BASE_URL/healthz" >/dev/null 2>&1; then
      curl --noproxy '*' -fsS "$BASE_URL/api/v1/feed" >/dev/null
      echo "健康检查通过：/healthz 与 /api/v1/feed"
      return 0
    fi
    sleep 1
  done
  echo "健康检查失败：/healthz 在等待后仍不可用" >&2
  return 1
}

echo "== 回滚开始：目标迁移版本 $TO_VERSION =="

# 1) 停 serve。
systemctl stop "$SERVICE"

# 2) 换回上一版二进制。
cp -f "$PREV_BIN" "$BLOGROAM_BIN"
chmod 0755 "$BLOGROAM_BIN"
echo "已换回上一版二进制：$PREV_BIN -> $BLOGROAM_BIN"

# 3) down 迁移：cmd/admin 对 migrate 子命令不自动 MigrateUp，down 后不会被重新推上去。
# 配置注入：环境变量 > BLOGROAM_CONFIG 文件 > 默认值。
if [ -f "$BLOGROAM_CONFIG" ]; then
  export BLOGROAM_CONFIG
else
  echo "提示：未找到 $BLOGROAM_CONFIG，本次运行依赖已注入的环境变量。" >&2
  unset BLOGROAM_CONFIG
fi
cd "$BLOGROAM_HOME"
"$BLOGROAM_BIN" migrate down "$TO_VERSION"

# 4) 启 serve。
systemctl start "$SERVICE"

# 5) 健康检查。
health_check

trap - ERR
echo "== 回滚完成 =="
echo "必要时用最近一次快照恢复：先 bash restore-check.sh <最近快照> 做恢复演练与回滚前置校验，"
echo "  （脚本用 verify-backup 校验完整性/约束/关键表/版本，并把快照复制到独立恢复库），"
echo "  再用 blogfeed migrate status 核对迁移版本一致；版本错配先补齐迁移，禁止直接拿快照覆盖生产库。"
echo "收尾：恢复 crawl timer 并确认 crawl_runs 无 running 残留。"
