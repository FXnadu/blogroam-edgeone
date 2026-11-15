#!/usr/bin/env python3
"""close-account.py · 账号注销（销户）的运维执行脚本。

适用口径：本站**没有自助销户按钮**（服务条款 / 隐私政策已写明），用户用登录邮箱
发信申请后，由维护者按本脚本执行。它不是「退出登录」——退出登录是
POST /api/v1/auth/logout，只 revoke 当前会话；本脚本处理的是整个账号。

为什么是「停用 + 匿名化」而不是 DELETE FROM users：
  * 当前 schema 有 5 张表外键引用 users(id)（sessions / claims / submissions /
    notifications / user_blog_states；0005 的 follows 已被 0006 删表），物理删行会撞 FK；
    另外 magic_links / notification_outbox 无外键、但存有邮箱明文，也要一并清；
  * users 上有 CHECK (github_id IS NOT NULL OR email IS NOT NULL)，把两个身份
    都清空也过不了约束。
  因此保留 users 行但抹掉全部身份信息：释放 email / github_id 的唯一约束
  （用户日后可用原邮箱或 GitHub 重新建号），清掉密码哈希与头像链接，
  status 置 disabled —— Me() 与 issueSession() 都会按 status != active 拒签
  （core/usecase/account/account.go），账号随即不可用。

事务内做 8 件事（全在 BEGIN IMMEDIATE 里，任一步失败整体回滚）：
  1. sessions              删除该用户全部会话（含 console 会话）
  2. magic_links           删除该邮箱未消费的一次性凭证
  3. notifications         删除站内通知
  4. notification_outbox   删除 outbox 中 recipient = user:<id> / email:<email> 的记录
  5. blogs (archived)      名下已认领博客置 archived_at = now：旧文章保留可访问，
                           但不再抓取更新，也不进入信息流与搜索
  6. claims                未终态认领置 revoked 并覆盖 challenge 明文，
                           名下博客回到「未认领」（释放部分唯一索引）
  7. submissions           清空表单里填的 contact（联系方式），保留审核记录本身
  8. users                 匿名化 + status=disabled

按隐私政策 / F-13 B-13-23 的既有口径**保留**：submissions 主体、claims 历史行、
blogs 与 articles（本站只提供文章入口，内容不属于用户私产，归档即停止更新并断开
归属）、其它用户的 user_blog_states（关注 / 隐藏关系）。

用法（默认预演，不改任何数据）：
    python3 deploy/production/close-account.py --email user@example.com
    python3 deploy/production/close-account.py --email user@example.com --apply
    python3 deploy/production/close-account.py --user-id 06GX... --apply
可覆盖：--db（默认 <安装根>/data/blogroam.db，生产为 /opt/blogroam/data/blogroam.db，
本地为仓库 data/blogroam.db）、BLOGROAM_DB 环境变量。

--apply 会先在同一目录的 backups/ 下生成一份一致性快照
（sqlite3.Connection.backup()，含 WAL 内容），备份失败即中止、不写主库。
脚本幂等：已注销账号再次执行只打印「此前已注销」，不重复改动、不重复备份。

依赖：Python 3 标准库（sqlite3），无需 sqlite3 CLI、无需停服。
注意：执行期间应用仍在跑；SQLite 的 BEGIN IMMEDIATE 会短暂占用写锁，
建议避开抓取整点。执行后无需重启服务。
"""
from __future__ import annotations

import argparse
import os
import sqlite3
import sys
import time
from datetime import datetime, timezone
from pathlib import Path

# 本文件位于 <安装根>/deploy/production/，parents[2] 即安装根：
# 生产 /opt/blogroam、本地工作区 D:/junyudeng/blogRoam 都能对上。
INSTALL_ROOT = Path(__file__).resolve().parents[2]
DEFAULT_DB = Path(os.environ.get("BLOGROAM_DB") or (INSTALL_ROOT / "data" / "blogroam.db"))

# RFC 2606 保留域，永远不可投递；用占位邮箱是为了满足 users 的 CHECK 约束，
# 同时把真实邮箱从唯一约束里释放出来。
PLACEHOLDER_DOMAIN = "example.invalid"
PLACEHOLDER_PREFIX = "closed-"
CLOSED_DISPLAY_NAME = "已注销用户"


def fail(message: str) -> None:
    print(f"错误：{message}", file=sys.stderr)
    raise SystemExit(1)


def mask(email: str | None) -> str:
    """日志里不落完整邮箱：只留首尾各 1~2 个字符。"""
    if not email:
        return "(无)"
    local, _, domain = email.partition("@")
    if not domain:
        return "***"
    head = local[:2] if len(local) > 2 else local[:1]
    return f"{head}***@{domain}"


def table_exists(conn: sqlite3.Connection, name: str) -> bool:
    row = conn.execute(
        "SELECT 1 FROM sqlite_master WHERE type='table' AND name=?", (name,)
    ).fetchone()
    return row is not None


def count(conn: sqlite3.Connection, table: str, where: str, params: tuple) -> int:
    if not table_exists(conn, table):
        return 0
    return conn.execute(f"SELECT COUNT(*) FROM {table} WHERE {where}", params).fetchone()[0]


def find_user(conn: sqlite3.Connection, email: str | None, user_id: str | None):
    if user_id:
        return conn.execute(
            "SELECT id, email, github_id, display_name, role, status FROM users WHERE id = ?",
            (user_id,),
        ).fetchone()
    return conn.execute(
        "SELECT id, email, github_id, display_name, role, status FROM users "
        "WHERE lower(email) = lower(?)",
        (email,),
    ).fetchone()


def is_already_closed(email: str | None, status: str) -> bool:
    return (
        status == "disabled"
        and bool(email)
        and email.startswith(PLACEHOLDER_PREFIX)
        and email.endswith("@" + PLACEHOLDER_DOMAIN)
    )


def make_backup(db: Path, user_id: str) -> Path:
    """用 sqlite3 在线备份 API 生成一致性快照（含 WAL），不直接复制 .db 主文件。"""
    backup_dir = db.parent / "backups"
    backup_dir.mkdir(parents=True, exist_ok=True)
    stamp = datetime.now(timezone.utc).strftime("%Y%m%d-%H%M%S")
    target = backup_dir / f"pre-close-account-{user_id[:8]}-{stamp}.db"
    seq = 2
    while target.exists():
        target = backup_dir / f"pre-close-account-{user_id[:8]}-{stamp}-{seq}.db"
        seq += 1

    src = sqlite3.connect(f"file:{db.as_posix()}?mode=ro", uri=True)
    dst = None
    try:
        dst = sqlite3.connect(str(target))
        src.backup(dst)
    except Exception:
        # 半成品快照没有参考价值，删掉避免被误当成有效备份。
        if dst is not None:
            dst.close()
        target.unlink(missing_ok=True)
        raise
    finally:
        src.close()
        if dst is not None:
            dst.close()
    return target


def placeholder_email(user_id: str) -> str:
    return f"{PLACEHOLDER_PREFIX}{user_id.lower()}@{PLACEHOLDER_DOMAIN}"


def report_plan(conn: sqlite3.Connection, row, uid: str, email: str | None) -> None:
    user_recipient = f"user:{uid}"
    email_recipient = f"email:{email.lower()}" if email else None
    outbox_params = (
        (user_recipient, email_recipient)
        if email_recipient
        else (user_recipient, user_recipient)
    )
    print("将执行（单个事务，任一步失败整体回滚）：")
    print(f"  sessions              删除 {count(conn, 'sessions', 'user_id = ?', (uid,))} 行")
    if email:
        print(f"  magic_links           删除 {count(conn, 'magic_links', 'lower(email) = lower(?)', (email,))} 行")
    print(f"  notifications         删除 {count(conn, 'notifications', 'user_id = ?', (uid,))} 行")
    print(
        "  notification_outbox   删除 "
        f"{count(conn, 'notification_outbox', 'recipient IN (?, ?)', outbox_params)} 行"
    )
    if table_exists(conn, "blogs") and table_exists(conn, "claims"):
        archived_n = conn.execute(
            "SELECT COUNT(*) FROM blogs b JOIN claims c ON c.blog_id = b.id "
            "WHERE c.user_id = ? AND c.status = 'claimed' AND b.archived_at IS NULL",
            (uid,),
        ).fetchone()[0]
        print(f"  blogs (archived)      归档 {archived_n} 个博客（停更，旧文保留）")
    open_claims_where = "user_id = ? AND status IN ('pending','claimed','manual_review')"
    print(
        "  claims                置 revoked "
        f"{count(conn, 'claims', open_claims_where, (uid,))} 行"
    )
    print(
        "  submissions           清空 contact "
        f"{count(conn, 'submissions', 'user_id = ? AND contact IS NOT NULL', (uid,))} 行"
    )
    print(f"  users                 匿名化 1 行 → {placeholder_email(uid)} / disabled")
    print("保留（不含身份信息，按隐私政策与 F-13 B-13-23 口径）："
          "submissions 主体、claims 历史行、user_blog_states、blogs、articles")
    if row["role"] == "admin":
        print("注意：该账号是管理员；注销后不会再签发 console 会话，"
              "请确认还有其它管理员可以进后台。")


def execute(conn: sqlite3.Connection, uid: str, email: str | None, now: int) -> dict:
    """返回每步影响行数；调用方负责 BEGIN / COMMIT。"""
    steps: dict[str, int] = {}
    user_recipient = f"user:{uid}"
    recipients = [user_recipient]
    if email:
        recipients.append(f"email:{email.lower()}")

    # 每步显式判断表是否存在：迁移未跑全的库也能安全执行，不半途报错。
    if table_exists(conn, "sessions"):
        steps["sessions"] = conn.execute(
            "DELETE FROM sessions WHERE user_id = ?", (uid,)
        ).rowcount
    else:
        steps["sessions"] = 0

    if email and table_exists(conn, "magic_links"):
        steps["magic_links"] = conn.execute(
            "DELETE FROM magic_links WHERE lower(email) = lower(?)", (email,)
        ).rowcount
    else:
        steps["magic_links"] = 0

    if table_exists(conn, "notifications"):
        steps["notifications"] = conn.execute(
            "DELETE FROM notifications WHERE user_id = ?", (uid,)
        ).rowcount
    else:
        steps["notifications"] = 0

    if table_exists(conn, "notification_outbox"):
        placeholders = ", ".join("?" for _ in recipients)
        steps["notification_outbox"] = conn.execute(
            f"DELETE FROM notification_outbox WHERE recipient IN ({placeholders})",
            tuple(recipients),
        ).rowcount
    else:
        steps["notification_outbox"] = 0

    # 5) 名下博客归档（archived_at = now）：旧文章保留可访问，但不再抓取更新，
    #    也不进入信息流与搜索。博客与文章本身保留，仅断开归属关系。
    if table_exists(conn, "blogs") and table_exists(conn, "claims"):
        steps["blogs_archived"] = conn.execute(
            "UPDATE blogs SET archived_at = ? "
            "WHERE id IN (SELECT blog_id FROM claims WHERE user_id = ? AND status = 'claimed') "
            "AND archived_at IS NULL",
            (now, uid),
        ).rowcount
    else:
        steps["blogs_archived"] = 0

    if table_exists(conn, "claims"):
        # challenge 是明文一次性验证串（NOT NULL UNIQUE），注销后不该留在库里；
        # 用 'closed-'||id 覆盖，既不复用原值也保持唯一。
        steps["claims"] = conn.execute(
            "UPDATE claims SET status = 'revoked', revoked_at = ?, "
            "challenge = 'closed-' || id, consecutive_misses = 0 "
            "WHERE user_id = ? AND status IN ('pending','claimed','manual_review')",
            (now, uid),
        ).rowcount
    else:
        steps["claims"] = 0

    if table_exists(conn, "submissions"):
        steps["submissions"] = conn.execute(
            "UPDATE submissions SET contact = NULL WHERE user_id = ? AND contact IS NOT NULL",
            (uid,),
        ).rowcount
    else:
        steps["submissions"] = 0

    # 最后改 users：role 一并降回 blogger，避免禁用后仍残留管理员角色。
    steps["users"] = conn.execute(
        "UPDATE users SET github_id = NULL, email = ?, display_name = ?, "
        "password_hash = NULL, avatar_url = NULL, role = 'blogger', "
        "status = 'disabled', last_login_at = NULL WHERE id = ?",
        (placeholder_email(uid), CLOSED_DISPLAY_NAME, uid),
    ).rowcount
    return steps


def verify(conn: sqlite3.Connection, uid: str, email: str | None) -> bool:
    """COMMIT 后用只读查询复核结果；返回是否全部通过。"""
    row = conn.execute(
        "SELECT status, email, github_id, password_hash, avatar_url, role FROM users WHERE id = ?",
        (uid,),
    ).fetchone()
    checks = {
        "users.status = disabled": bool(row and row[0] == "disabled"),
        "users.email 已占位": bool(row and row[1] == placeholder_email(uid)),
        "users.github_id 已清空": bool(row and row[2] is None),
        "users.password_hash 已清空": bool(row and row[3] is None),
        "users.avatar_url 已清空": bool(row and row[4] is None),
        "users.role 已降级": bool(row and row[5] == "blogger"),
        "该账号无残留会话": count(conn, "sessions", "user_id = ?", (uid,)) == 0,
        "该账号无残留已认领归属": count(
            conn, "claims", "user_id = ? AND status = 'claimed'", (uid,)
        ) == 0,
        "该账号无残留站内通知": count(conn, "notifications", "user_id = ?", (uid,)) == 0,
    }
    # 该用户曾认领的博客应已全部归档（archived_at 非空）。
    if table_exists(conn, "blogs") and table_exists(conn, "claims"):
        unarchived = conn.execute(
            "SELECT COUNT(*) FROM blogs b JOIN claims c ON c.blog_id = b.id "
            "WHERE c.user_id = ? AND b.archived_at IS NULL",
            (uid,),
        ).fetchone()[0]
        checks["该用户名下博客已全部归档"] = unarchived == 0
    recipients = [f"user:{uid}"]
    if email:
        recipients.append(f"email:{email.lower()}")
    placeholders = ", ".join("?" for _ in recipients)
    if table_exists(conn, "notification_outbox"):
        left = conn.execute(
            f"SELECT COUNT(*) FROM notification_outbox WHERE recipient IN ({placeholders})",
            tuple(recipients),
        ).fetchone()[0]
        checks["outbox 无残留收件人"] = left == 0

    print("复核：")
    for label, ok in checks.items():
        print(f"  [{'OK' if ok else 'FAIL'}] {label}")
    return all(checks.values())


def main() -> None:
    parser = argparse.ArgumentParser(
        description="账号注销（销户）运维执行：默认预演，--apply 才写库"
    )
    target = parser.add_mutually_exclusive_group(required=True)
    target.add_argument("--email", help="登录邮箱（大小写不敏感）")
    target.add_argument("--user-id", help="users.id（GitHub-only 账号用这个）")
    parser.add_argument("--db", default=str(DEFAULT_DB), help="blogroam.db 路径")
    parser.add_argument("--apply", action="store_true", help="实际执行；缺省只预演")
    args = parser.parse_args()

    db = Path(args.db)
    if not db.is_file():
        fail(f"找不到数据库 {db}")

    # 预演走只读连接，杜绝误写；WAL 也能被只读连接读到。
    mode = "rw" if args.apply else "ro"
    conn = sqlite3.connect(f"file:{db.as_posix()}?mode={mode}", uri=True)
    conn.row_factory = sqlite3.Row
    try:
        row = find_user(conn, args.email, args.user_id)
        if row is None:
            fail("找不到该账号（检查 --email / --user-id，以及是否已被处理）")

        uid, email = row["id"], row["email"]
        print(f"目标账号：id={uid}  邮箱={mask(email)}  "
              f"GitHub ID={'有' if row['github_id'] else '无'}  "
              f"role={row['role']}  status={row['status']}")

        if is_already_closed(email, row["status"]):
            print("该账号此前已注销（占位邮箱 + disabled），未做任何改动。")
            return

        if not args.apply:
            report_plan(conn, row, uid, email)
            print("\n这是预演，未改动任何数据。核对无误后加 --apply 执行。")
            return

        backup = make_backup(db, uid)
        print(f"已生成一致性快照：{backup}")

        now = int(time.time())
        conn.execute("PRAGMA foreign_keys = ON")
        conn.execute("BEGIN IMMEDIATE")
        try:
            steps = execute(conn, uid, email, now)
            conn.commit()
        except Exception as exc:
            conn.rollback()
            fail(f"事务失败已回滚，主库未被修改（快照仍在 {backup}）：{exc}")

        print("已执行：")
        for label, affected in steps.items():
            print(f"  {label:<22} {affected} 行")

        if not verify(conn, uid, email):
            fail(f"复核未全部通过，请用快照 {backup} 排查（主库已提交，勿重复执行）")
        print(f"\n账号已注销。原邮箱与 GitHub ID 已释放，可重新建号；"
              f"名下博客的认领已撤销，博客与文章内容保留。")
        print("提醒：历史备份快照仍保留最多 7 天（隐私政策口径），到期自动过期。")
    finally:
        conn.close()


if __name__ == "__main__":
    main()
