#!/usr/bin/env bash
# backup.sh · 每日 WAL 一致性快照（X-05 §4 / T-5.2 / T-5.3）
# 调用: blogfeed backup <目录>（admin CLI 的 backup 子命令；内部 VACUUM INTO，
# 禁止直接复制 .db 主文件）。注意：cmd/admin 的真实签名是 `<bin> <子命令>`，
# usage 里的 "admin" 只是命令组名、不是参数；此前脚本误加 admin 前缀（T-5.4）。
# CLI 按秒生成 blogroam-YYYYMMDD-HHMMSS.db，并按文件名日期保留
# BACKUP_RETENTION_DAYS 天、清理过期快照；脚本不再自拼目标文件名、不再自行清理，
# 避免与 CLI 的签名和保留口径漂移（T-5.4 修复）。
# 用法: backup.sh                      # 由 cron 或 systemd timer 每日调用一次
# 可覆盖: BACKUP_DIR / BACKUP_RETENTION_DAYS / BLOGROAM_HOME / BLOGROAM_CONFIG / BLOGROAM_BIN
set -euo pipefail

BACKUP_DIR="${BACKUP_DIR:-/var/backups/blogroam}"
BACKUP_RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-7}"
BLOGROAM_HOME="${BLOGROAM_HOME:-/opt/blogroam}"
BLOGROAM_CONFIG="${BLOGROAM_CONFIG:-/etc/blogroam.env}"
BLOGROAM_BIN="${BLOGROAM_BIN:-/usr/local/bin/blogfeed}"

# 保留天数必须为正整数，避免下游收到非法参数。
case "$BACKUP_RETENTION_DAYS" in
  ''|*[!0-9]*|0)
    echo "错误：BACKUP_RETENTION_DAYS 必须是正整数，当前为 $BACKUP_RETENTION_DAYS" >&2
    exit 1
    ;;
esac

# 保留天数与按文件名日期的保留期清理都交给 CLI（config.Load 读取同名环境变量）。
export BACKUP_RETENTION_DAYS

# 配置注入：环境变量 > BLOGROAM_CONFIG 指向的 KEY=VALUE 文件 > 默认值（config.Load）。
# 文件缺失时不导出该变量，改由运行环境提供环境变量，避免 config.Load 因找不到文件而报错。
if [ -f "$BLOGROAM_CONFIG" ]; then
  export BLOGROAM_CONFIG
else
  echo "提示：未找到 $BLOGROAM_CONFIG，本次运行依赖已注入的环境变量。" >&2
  unset BLOGROAM_CONFIG
fi

# DB_PATH / MIGRATIONS_DIR 默认是相对路径，需切到安装目录后再调用 CLI。
cd "$BLOGROAM_HOME"

echo "开始一致性快照：目录 $BACKUP_DIR（保留 $BACKUP_RETENTION_DAYS 天）"
"$BLOGROAM_BIN" backup "$BACKUP_DIR"

# 幂等：CLI 按秒命名，同日可重复调用；同一秒内重复由 CLI 拒绝（不覆盖当日快照）。
echo "备份完成。目录内最新快照："
ls -1t "$BACKUP_DIR"/blogroam-*.db 2>/dev/null | head -n 1 || true
