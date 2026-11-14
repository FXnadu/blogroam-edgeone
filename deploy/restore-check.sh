#!/usr/bin/env bash
# restore-check.sh · 本地恢复演练（X-05 §4 / T-5.2 / T-5.4 回滚前置检查）
# 调用: blogfeed verify-backup <快照文件>：只读打开快照执行
# PRAGMA integrity_check / foreign_key_check，校验关键表存在，输出版本、
# 索引数与表行数（CLI 真实子命令，T-5.4 修复）。
# 注意：cmd/admin 的真实签名是 `<bin> <子命令>`，usage 里的 "admin" 只是命令组名、
# 不是参数；此前脚本误加 admin 前缀且依赖不存在的旧 verify-backup（T-5.4）。
# 演练口径：上线前 + 每季度各一次，把静止快照**复制**成独立恢复库后
# 再校验一次，确认「完整性 / 约束索引 / 数据可读回」，绝不覆盖生产库。
# 用法: restore-check.sh <快照文件>
# 可覆盖: BLOGROAM_HOME / BLOGROAM_CONFIG / BLOGROAM_BIN / RESTORE_WORKDIR
set -euo pipefail

if [ "$#" -ne 1 ]; then
  echo "用法：$0 <快照文件>" >&2
  exit 1
fi

SNAPSHOT="$1"
# 绝对路径（POSIX /... 或 Windows 盘符 C:/...、C:\...）原样保留；相对路径
# 基于调用 cwd 转绝对，避免下方 cd 到 BLOGROAM_HOME 后失效。pwd -W 仅在
# MSYS/Git Bash 存在（返回盘符风格绝对路径），Linux 生产回退到 pwd。
case "$SNAPSHOT" in
  /*|[A-Za-z]:*) ;;
  *) SNAPSHOT="$(pwd -W 2>/dev/null || pwd)/$SNAPSHOT" ;;
esac
if [ ! -f "$SNAPSHOT" ]; then
  echo "错误：快照文件不存在：$SNAPSHOT" >&2
  exit 1
fi

BLOGROAM_HOME="${BLOGROAM_HOME:-/opt/blogroam}"
BLOGROAM_CONFIG="${BLOGROAM_CONFIG:-/etc/blogroam.env}"
BLOGROAM_BIN="${BLOGROAM_BIN:-/usr/local/bin/blogfeed}"
# 恢复库落点：显式指定便于留痕；缺省用系统临时目录（脚本不删除，避免误删）。
RESTORE_WORKDIR="${RESTORE_WORKDIR:-}"

# 配置注入：环境变量 > BLOGROAM_CONFIG 文件 > 默认值。
if [ -f "$BLOGROAM_CONFIG" ]; then
  export BLOGROAM_CONFIG
else
  echo "提示：未找到 $BLOGROAM_CONFIG，本次运行依赖已注入的环境变量。" >&2
  unset BLOGROAM_CONFIG
fi

cd "$BLOGROAM_HOME"

echo "== 恢复演练：$(basename "$SNAPSHOT") =="
echo "步骤 1/3：校验快照完整性 -> blogfeed verify-backup"
"$BLOGROAM_BIN" verify-backup "$SNAPSHOT"

echo "步骤 2/3：把静止快照复制成独立恢复库（切勿复制/覆盖生产库主文件）"
if [ -n "$RESTORE_WORKDIR" ]; then
  RESTORE_DIR="$RESTORE_WORKDIR"
  mkdir -p "$RESTORE_DIR"
else
  RESTORE_DIR="$(mktemp -d)"
fi
RESTORED="$RESTORE_DIR/restored-$(basename "$SNAPSHOT")"
cp -f "$SNAPSHOT" "$RESTORED"
echo "恢复库：$RESTORED（大小 $(du -h "$RESTORED" | cut -f1)）"

echo "步骤 3/3：对恢复库再校验一次（读回行数 / 确认可正常查询）"
"$BLOGROAM_BIN" verify-backup "$RESTORED"

echo "结论：本地恢复演练通过——快照完整、约束/索引齐全、关键表存在、恢复库可正常查询。"
echo "提醒（迁移版本一致性）：恢复后需对恢复库执行 blogfeed migrate status，"
echo "  确认迁移版本与当前二进制 / schema 兼容矩阵一致（X-05 §4 / §5）；"
echo "  版本错配时先补齐迁移再切换，禁止直接拿快照覆盖生产库。"
echo "演练记录：登记本次日期、快照文件、两次 verify-backup 结论与迁移版本号（T-5.2 留痕）。"
if [ -z "$RESTORE_WORKDIR" ]; then
  echo "提示：恢复库位于临时目录 $RESTORE_DIR（未设置 RESTORE_WORKDIR 时自动创建，脚本不删除）。"
fi
