#!/usr/bin/env python3
"""merge-accounts.py · 双账号运维合并（F-04 v0.2 方案 A 的人工兜底）。

适用场景：同一人先用一个身份（如 GitHub）登录建了账号 A，后来用另一个身份
（如另一邮箱）又建了账号 B；此时在任一侧发起「绑定」都会撞 409 E-04-16，
两个账号双向锁死、且数据分散在两行 users 上。本脚本把 B 的关联数据迁到 A，
并把 A 缺的身份列从 B 补过来，最后把 B 匿名化 + 禁用。

安全前提（务必先做，脚本无法代替）：
  * 本站**没有自助合并入口**，也绝不按邮箱自动关联两个账号；
  * 维护者必须先人工核实「两个账号确属同一人」——例如请用户分别用两个
    身份登录并截图 / 用注册邮箱发信申请，核对 id 后再执行；
  * 默认预演（只读），`--apply` 才写库；写前自动生成一致性快照。

身份列规则（保留账号优先，只补它缺的列）：
  * github_id / email：keep 已有就保留，merge 的那个释放；keep 为空才从 merge 补；
  * avatar_url：keep 为空才补；display_name / role / last_login_at 一律保留 keep 的；
  * password_hash **不迁移**（密码是身份凭证，跨账号搬运等同接管）；
    被合并账号若设过密码，合并后请用户用邮箱验证码登录再到账号页重设。
  * users 的 CHECK 要求至少一种身份：keep 原本就有；merge 用占位邮箱满足。

事务内按序处理（`BEGIN IMMEDIATE`，任一步失败整体回滚）：
  1. users(merge) 匿名化 → 释放 github_id / email 的 UNIQUE，status=disabled
  2. users(keep)  补上缺失的 github_id / email / avatar_url
  3. claims / submissions / notifications 的 user_id 迁到 keep
  4. user_blog_states 逐行 INSERT OR IGNORE（同一博客重复关系以 keep 为准丢弃）
  5. notification_outbox 的 `user:<merge_id>` 改指 keep（幂等索引冲突行删掉），
     并删除 merge 邮箱尚未发出的 pending/retry 邮件
  6. sessions(merge) 全部删除（不迁移会话；两个账号都需要重新登录）
  7. magic_links / oauth_states 清掉指向 merge 的未消费绑定意图凭证
  8. 复核 users 身份、外键残留、foreign_key_check 与 integrity_check

预检会中止的冲突（不做自动改写，避免悄悄丢数据）：
  * 两账号各自 claimed 了同一博客（虽然部分唯一索引理论上已挡住）；
  * 两账号各有 draft/pending_review 的同一 feed_url 入驻申请。
这两种情况需维护者先在后台处理掉一行，再重跑。

用法（默认预演，不改任何数据）：
    python3 deploy/production/merge-accounts.py --keep <user_id|email> --merge <user_id|email>
    python3 deploy/production/merge-accounts.py --keep <...> --merge <...> --apply
可覆盖：--db（默认 <安装根>/data/blogroam.db）、BLOGROAM_DB 环境变量。
`--keep` / `--merge` 都可以填 users.id 或登录邮箱（大小写不敏感）；纯 GitHub
账号没有邮箱，只能用 user_id 指定。

依赖：Python 3 标准库（sqlite3），无需 sqlite3 CLI、无需停服。执行期间应用
仍在跑，BEGIN IMMEDIATE 会短暂占用写锁，建议避开抓取整点；执行后无需重启。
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

# 与 close-account.py 的 closed- 占位区分开：两个脚本可先后作用于同一 users 行。
PLACEHOLDER_DOMAIN = "example.invalid"
MERGED_PREFIX = "merged-"
MERGED_DISPLAY_NAME = "已合并账号"
BIND_PREFIX = "/account/bind/"

USER_COLUMNS = "id, email, github_id, display_name, role, status, password_hash, avatar_url"
FK_TABLES = ("claims", "submissions", "notifications", "user_blog_states", "sessions")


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
    return conn.execute(
        "SELECT 1 FROM sqlite_master WHERE type='table' AND name=?", (name,)
    ).fetchone() is not None


def count(conn: sqlite3.Connection, table: str, where: str, params: tuple = ()) -> int:
    if not table_exists(conn, table):
        return 0
    return conn.execute(f"SELECT COUNT(*) FROM {table} WHERE {where}", params).fetchone()[0]


def find_user(conn: sqlite3.Connection, key: str):
    """先按 users.id 精确匹配，再按邮箱（大小写不敏感）；匹配多行直接报错。"""
    row = conn.execute(
        f"SELECT {USER_COLUMNS} FROM users WHERE id = ?", (key,)
    ).fetchone()
    if row is not None:
        return row
    rows = conn.execute(
        f"SELECT {USER_COLUMNS} FROM users WHERE lower(email) = lower(?)", (key,)
    ).fetchall()
    if len(rows) > 1:
        fail(f"邮箱匹配到 {len(rows)} 个账号，请改用 --keep/--merge 传 users.id")
    return rows[0] if rows else None


def placeholder_email(user_id: str) -> str:
    return f"{MERGED_PREFIX}{user_id.lower()}@{PLACEHOLDER_DOMAIN}"


def already_merged(row) -> bool:
    return (
        row["status"] == "disabled"
        and bool(row["email"])
        and row["email"].startswith(MERGED_PREFIX)
        and row["email"].endswith("@" + PLACEHOLDER_DOMAIN)
    )


def make_backup(db: Path, keep_id: str, merge_id: str) -> Path:
    """用 sqlite3 在线备份 API 生成一致性快照（含 WAL），不直接复制 .db 主文件。"""
    backup_dir = db.parent / "backups"
    backup_dir.mkdir(parents=True, exist_ok=True)
    stamp = datetime.now(timezone.utc).strftime("%Y%m%d-%H%M%S")
    target = backup_dir / f"pre-merge-accounts-{keep_id[:8]}-{merge_id[:8]}-{stamp}.db"
    seq = 2
    while target.exists():
        target = backup_dir / f"pre-merge-accounts-{keep_id[:8]}-{merge_id[:8]}-{stamp}-{seq}.db"
        seq += 1

    src = sqlite3.connect(f"file:{db.as_posix()}?mode=ro", uri=True)
    dst = None
    try:
        dst = sqlite3.connect(str(target))
        src.backup(dst)
    except Exception:
        if dst is not None:
            dst.close()
        target.unlink(missing_ok=True)
        raise
    finally:
        src.close()
        if dst is not None:
            dst.close()
    return target


def identity_plan(keep, merge) -> dict:
    """算出合并后 keep 的身份列，以及哪些值会被释放（只读，不改库）。"""
    return {
        "github_id": keep["github_id"] or merge["github_id"],
        "email": keep["email"] or merge["email"],
        "avatar_url": keep["avatar_url"] or merge["avatar_url"],
        "github_from_merge": keep["github_id"] is None and bool(merge["github_id"]),
        "email_from_merge": keep["email"] is None and bool(merge["email"]),
        "avatar_from_merge": not keep["avatar_url"] and bool(merge["avatar_url"]),
        "github_dropped": bool(keep["github_id"] and merge["github_id"]),
        "email_dropped": bool(keep["email"] and merge["email"]),
    }


def precheck(conn: sqlite3.Connection, keep, merge) -> list[str]:
    """返回必须人工先处理的冲突；非空则一律中止，不备份、不写库。"""
    problems: list[str] = []
    if keep["id"] == merge["id"]:
        problems.append("--keep 与 --merge 指向同一个账号")
    if keep["status"] != "active":
        problems.append(f"保留账号 status={keep['status']}，必须是 active")
    if merge["status"] != "active":
        problems.append(f"被合并账号 status={merge['status']}，必须是 active")
    if not (keep["github_id"] or keep["email"] or merge["github_id"] or merge["email"]):
        problems.append("两个账号都没有任何登录身份，无法合并")

    kid, mid = keep["id"], merge["id"]
    if table_exists(conn, "claims"):
        rows = conn.execute(
            "SELECT blog_id, COUNT(DISTINCT user_id) FROM claims "
            "WHERE user_id IN (?, ?) AND status = 'claimed' "
            "GROUP BY blog_id HAVING COUNT(DISTINCT user_id) > 1",
            (kid, mid),
        ).fetchall()
        if rows:
            problems.append(f"两账号各自认领了同一博客（blog_id={[r[0] for r in rows]}），请先处理其中一条认领")
    if table_exists(conn, "submissions"):
        rows = conn.execute(
            "SELECT feed_url, COUNT(DISTINCT user_id) FROM submissions "
            "WHERE user_id IN (?, ?) AND status IN ('draft', 'pending_review') "
            "GROUP BY feed_url HAVING COUNT(DISTINCT user_id) > 1",
            (kid, mid),
        ).fetchall()
        if rows:
            problems.append(f"两账号各有未结案的同址入驻申请（feed_url={[r[0] for r in rows]}），请先处理其中一条")
    return problems


def describe_row(label: str, row) -> None:
    print(
        f"{label}：id={row['id']}  邮箱={mask(row['email'])}  "
        f"GitHub={'有' if row['github_id'] else '无'}  密码={'有' if row['password_hash'] else '无'}  "
        f"role={row['role']}  status={row['status']}"
    )


def report_plan(conn: sqlite3.Connection, keep, merge, plan: dict) -> None:
    kid, mid = keep["id"], merge["id"]
    merge_email = merge["email"]
    user_recipient = f"user:{mid}"
    keep_recipient = f"user:{kid}"
    bind_like = f"{BIND_PREFIX}%/{mid}"

    print("\n身份决策（保留账号优先，只补它缺的列）：")
    print(f"  github_id  {'从被合并账号补入' if plan['github_from_merge'] else '保留原值'}"
          f" → {'有' if plan['github_id'] else '无'}")
    print(f"  email      {'从被合并账号补入' if plan['email_from_merge'] else '保留原值'}"
          f" → {mask(plan['email'])}")
    print(f"  avatar_url {'从被合并账号补入' if plan['avatar_from_merge'] else '保留原值'}")
    if plan["github_dropped"]:
        print("  [注意] 两个账号各有一个 GitHub 身份，被合并账号的将释放、不再可用于登录")
    if plan["email_dropped"]:
        # 两个邮箱脱敏后可能长得一样，不重复贴值，避免运维误读成「同一个邮箱」。
        print("  [注意] 两个账号各有一个邮箱，只保留保留账号的；被合并账号的邮箱将释放，不再可用于登录")
    print("  [注意] 密码哈希不迁移；被合并账号设过密码时，请用邮箱验证码登录后重设")
    if merge["role"] == "admin" and keep["role"] != "admin":
        print("  [注意] 被合并账号是管理员，合并后管理员权限不会转移")

    print("\n将执行（单个事务，任一步失败整体回滚）：")
    print(f"  claims               迁移 user_id {count(conn, 'claims', 'user_id = ?', (mid,))} 行")
    print(f"  submissions          迁移 user_id {count(conn, 'submissions', 'user_id = ?', (mid,))} 行")
    print(f"  notifications        迁移 user_id {count(conn, 'notifications', 'user_id = ?', (mid,))} 行")
    states = count(conn, "user_blog_states", "user_id = ?", (mid,))
    dup_states = 0
    if table_exists(conn, "user_blog_states"):
        dup_states = conn.execute(
            "SELECT COUNT(*) FROM user_blog_states m JOIN user_blog_states k "
            "ON k.user_id = ? AND k.blog_id = m.blog_id WHERE m.user_id = ?",
            (kid, mid),
        ).fetchone()[0]
    print(f"  user_blog_states     迁移 {states} 行（其中 {dup_states} 行与保留账号重复，以保留账号为准丢弃）")
    outbox = count(conn, "notification_outbox", "recipient = ?", (user_recipient,))
    print(f"  notification_outbox  改收件人 {outbox} 行（幂等键冲突行删除；{keep_recipient} 已有者保留）")
    pending_mail = 0
    if merge_email and table_exists(conn, "notification_outbox"):
        pending_mail = count(
            conn, "notification_outbox",
            "recipient = ? AND status IN ('pending','retry')",
            (f"email:{merge_email.lower()}",),
        )
    print(f"                       删除未发送邮件 {pending_mail} 行")
    print(f"  sessions             删除 {count(conn, 'sessions', 'user_id = ?', (mid,))} 行（不迁移，需重新登录）")
    link_rows = 0
    if table_exists(conn, "magic_links"):
        link_rows = conn.execute(
            "SELECT COUNT(*) FROM magic_links WHERE used_at IS NULL AND "
            "(lower(email) = lower(?) OR redirect_to LIKE ?)",
            (merge_email or "", bind_like),
        ).fetchone()[0]
    print(f"  magic_links          删除未消费凭证 {link_rows} 行")
    oauth_rows = count(
        conn, "oauth_states", "consumed_at IS NULL AND redirect_to LIKE ?", (bind_like,)
    )
    print(f"  oauth_states         删除绑定意图凭证 {oauth_rows} 行")
    print(f"  users(keep)          补身份列 1 行；users(merge) 匿名化 → "
          f"{placeholder_email(mid)} / disabled")
    print("保留：submissions 主体、claims 历史行、user_blog_states（已迁）、blogs、articles")


def execute(conn: sqlite3.Connection, keep, merge, plan: dict, now: int) -> dict:
    """返回每步影响行数；调用方负责 BEGIN / COMMIT。"""
    steps: dict[str, int] = {}
    kid, mid = keep["id"], merge["id"]
    merge_email = merge["email"]
    keep_recipient = f"user:{kid}"
    merge_recipient = f"user:{mid}"
    bind_like = f"{BIND_PREFIX}%/{mid}"

    # 1) 先释放被合并账号的身份列（占位邮箱满足 users 的 CHECK），
    #    否则第 2 步给 keep 补 github_id / email 会撞 UNIQUE。
    steps["users(merge) 匿名化"] = conn.execute(
        "UPDATE users SET github_id = NULL, email = ?, password_hash = NULL, "
        "avatar_url = NULL, display_name = ?, role = 'blogger', status = 'disabled', "
        "last_login_at = NULL WHERE id = ?",
        (placeholder_email(mid), MERGED_DISPLAY_NAME, mid),
    ).rowcount

    # 2) 只补 keep 缺的列：COALESCE / CASE 都会保留它已有的值，不会覆盖。
    #    三个值统一取 identity_plan 的结果，保证 verify 的预期与实际写入一致。
    steps["users(keep) 补身份"] = conn.execute(
        "UPDATE users SET github_id = COALESCE(github_id, ?), "
        "email = CASE WHEN email IS NULL OR email = '' THEN ? ELSE email END, "
        "avatar_url = CASE WHEN avatar_url IS NULL OR avatar_url = '' THEN ? ELSE avatar_url END "
        "WHERE id = ?",
        (plan["github_id"], plan["email"], plan["avatar_url"], kid),
    ).rowcount

    # 3) 直接改 user_id 的三张表（冲突已在 precheck 里中止）。
    for table in ("claims", "submissions", "notifications"):
        steps[table] = 0
        if table_exists(conn, table):
            steps[table] = conn.execute(
                f"UPDATE {table} SET user_id = ? WHERE user_id = ?", (kid, mid)
            ).rowcount

    # 4) 同一 (user_id, blog_id) 只允许一行：逐行 INSERT OR IGNORE，再删原行。
    steps["user_blog_states"] = 0
    if table_exists(conn, "user_blog_states"):
        rows = conn.execute(
            "SELECT blog_id, state, created_at, state_changed_at "
            "FROM user_blog_states WHERE user_id = ?", (mid,)
        ).fetchall()
        for blog_id, state, created_at, changed_at in rows:
            steps["user_blog_states"] += conn.execute(
                "INSERT OR IGNORE INTO user_blog_states "
                "(user_id, blog_id, state, created_at, state_changed_at) "
                "VALUES (?, ?, ?, ?, ?)",
                (kid, blog_id, state, created_at, changed_at),
            ).rowcount
        conn.execute("DELETE FROM user_blog_states WHERE user_id = ?", (mid,))

    # 5) outbox 幂等键含 recipient；UPDATE OR IGNORE 跳过与 keep 已存在的重复行，
    #    残留的重复行直接删掉（保留 keep 原有那一条，不丢通知）。
    steps["notification_outbox"] = 0
    if table_exists(conn, "notification_outbox"):
        steps["notification_outbox"] = conn.execute(
            "UPDATE OR IGNORE notification_outbox SET recipient = ? WHERE recipient = ?",
            (keep_recipient, merge_recipient),
        ).rowcount
        conn.execute("DELETE FROM notification_outbox WHERE recipient = ?", (merge_recipient,))
        if merge_email:
            conn.execute(
                "DELETE FROM notification_outbox "
                "WHERE recipient = ? AND status IN ('pending','retry')",
                (f"email:{merge_email.lower()}",),
            )

    # 6) 会话不迁移：旧 token 仍指向 merge 行会让用户困惑，统一清除。
    steps["sessions"] = 0
    if table_exists(conn, "sessions"):
        steps["sessions"] = conn.execute("DELETE FROM sessions WHERE user_id = ?", (mid,)).rowcount

    # 7) 清理仍指向 merge 的一次性凭证（绑定意图的 redirect_to 里编码了 user_id，
    #    不删的话凭证仍会被回调消费、但目标账号已禁用）。
    steps["magic_links"] = 0
    if table_exists(conn, "magic_links"):
        steps["magic_links"] = conn.execute(
            "DELETE FROM magic_links WHERE used_at IS NULL AND "
            "(lower(email) = lower(?) OR redirect_to LIKE ?)",
            (merge_email or "", bind_like),
        ).rowcount
    steps["oauth_states"] = 0
    if table_exists(conn, "oauth_states"):
        steps["oauth_states"] = conn.execute(
            "DELETE FROM oauth_states WHERE consumed_at IS NULL AND redirect_to LIKE ?",
            (bind_like,),
        ).rowcount
    return steps


def verify(conn: sqlite3.Connection, keep, merge, plan: dict) -> bool:
    """COMMIT 后用只读查询复核；返回是否全部通过。"""
    kid, mid = keep["id"], merge["id"]
    k = conn.execute(
        f"SELECT {USER_COLUMNS} FROM users WHERE id = ?", (kid,)
    ).fetchone()
    m = conn.execute(
        f"SELECT {USER_COLUMNS} FROM users WHERE id = ?", (mid,)
    ).fetchone()
    checks = {
        "保留账号仍 active": bool(k and k["status"] == "active"),
        "保留账号至少一种身份": bool(k and (k["github_id"] or k["email"])),
        "保留账号 github_id 符合预期": bool(k and k["github_id"] == plan["github_id"]),
        "保留账号 email 符合预期": bool(k and k["email"] == plan["email"]),
        "被合并账号已 disabled": bool(m and m["status"] == "disabled"),
        "被合并账号 github_id 已释放": bool(m and m["github_id"] is None),
        "被合并账号 email 已占位": bool(m and m["email"] == placeholder_email(mid)),
        "被合并账号密码已清空": bool(m and m["password_hash"] is None),
    }
    for table in FK_TABLES:
        checks[f"{table} 无被合并账号残留"] = count(
            conn, table, "user_id = ?", (mid,)
        ) == 0
    checks["outbox 无旧收件人"] = count(
        conn, "notification_outbox", "recipient = ?", (f"user:{mid}",)
    ) == 0
    fk = conn.execute("PRAGMA foreign_key_check").fetchall()
    checks["foreign_key_check 0 异常"] = len(fk) == 0
    ic = conn.execute("PRAGMA integrity_check").fetchone()
    checks["integrity_check = ok"] = bool(ic and str(ic[0]).lower() == "ok")

    print("复核：")
    for label, ok in checks.items():
        print(f"  [{'OK' if ok else 'FAIL'}] {label}")
    return all(checks.values())


def main() -> None:
    parser = argparse.ArgumentParser(
        description="双账号运维合并：默认预演，--apply 才写库（须先人工核实两个账号同属一人）"
    )
    parser.add_argument("--keep", required=True, help="保留账号：users.id 或登录邮箱")
    parser.add_argument("--merge", required=True, help="被合并账号：users.id 或登录邮箱")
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
        keep = find_user(conn, args.keep)
        merge = find_user(conn, args.merge)
        if keep is None:
            fail(f"找不到保留账号 {args.keep}（检查 --keep 是 users.id 还是登录邮箱）")
        if merge is None:
            fail(f"找不到被合并账号 {args.merge}（纯 GitHub 账号没有邮箱，请传 users.id）")

        describe_row("保留账号", keep)
        describe_row("被合并账号", merge)

        if already_merged(merge):
            print("该账号此前已合并（占位邮箱 + disabled），未做任何改动。")
            return

        problems = precheck(conn, keep, merge)
        if problems:
            print("\n预检未通过，未做任何改动：", file=sys.stderr)
            for p in problems:
                print(f"  - {p}", file=sys.stderr)
            fail("请先人工处理上述冲突，再重跑本脚本")

        plan = identity_plan(keep, merge)
        report_plan(conn, keep, merge, plan)

        if not args.apply:
            print("\n这是预演，未改动任何数据。核对无误后加 --apply 执行。")
            print("执行前请确认已人工核实两个账号确属同一人（本站不自动按邮箱关联）。")
            return

        backup = make_backup(db, keep["id"], merge["id"])
        print(f"\n已生成一致性快照：{backup}")

        now = int(time.time())
        conn.execute("PRAGMA foreign_keys = ON")
        conn.execute("BEGIN IMMEDIATE")
        try:
            steps = execute(conn, keep, merge, plan, now)
            conn.commit()
        except Exception as exc:
            conn.rollback()
            fail(f"事务失败已回滚，主库未被修改（快照仍在 {backup}）：{exc}")

        print("已执行：")
        for label, affected in steps.items():
            print(f"  {label:<26} {affected} 行")

        if not verify(conn, keep, merge, plan):
            fail(f"复核未全部通过，请用快照 {backup} 排查（主库已提交，勿重复执行）")
        print(f"\n合并完成：{keep['id']} 为保留账号，{merge['id']} 已禁用并匿名化。")
        print("提醒：两个账号都需重新登录；被合并账号的密码未迁移，请用邮箱验证码登录后重设。")
        print(f"快照保留在 {backup}（历史备份最多保留 7 天，隐私政策口径）。")
    finally:
        conn.close()


if __name__ == "__main__":
    main()
