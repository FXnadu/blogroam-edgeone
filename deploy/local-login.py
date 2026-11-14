#!/usr/bin/env python3
"""local-login.py · 本地一键取得魔法登录链接（Q-09 邮件通道接通前的替代路径）。

后端当前用 mail.LogNotifier：只记一条脱敏日志就把 outbox 置为 sent，邮件从不投递，
所以 /login 会显示「已发送」而邮箱收不到。本脚本代替邮件客户端：申请链接 →
从 notification_outbox 取出本次签发的链接 → 打开浏览器完成登录。

用法：
    python deploy/local-login.py you@example.com
    python deploy/local-login.py you@example.com --no-open   # 只打印，不开浏览器
可覆盖：--base（默认 http://127.0.0.1:4323）、--db（默认 data/blogroam.db）。

注意：只认本次请求新签发的那条记录，不复用历史链接（15 分钟 TTL、用后即焚）。
"""
from __future__ import annotations

import argparse
import json
import os
import sqlite3
import sys
import urllib.error
import urllib.request
import webbrowser
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DEFAULT_BASE = "http://127.0.0.1:4323"
DEFAULT_DB = ROOT / "data" / "blogroam.db"


def query_one(db_path: str, sql: str, params: tuple = ()):
    conn = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
    try:
        return conn.execute(sql, params).fetchone()
    finally:
        conn.close()


def fail(message: str) -> None:
    print(f"错误：{message}", file=sys.stderr)
    raise SystemExit(1)


def main() -> None:
    parser = argparse.ArgumentParser(description="本地一键取得魔法登录链接")
    parser.add_argument("email", help="用于登录的邮箱（首次登录会隐式建号）")
    parser.add_argument("--base", default=os.environ.get("BLOGROAM_BASE_URL", DEFAULT_BASE),
                        help="站点根地址，需与浏览器访问的 host 一致")
    parser.add_argument("--db", default=str(DEFAULT_DB), help="blogroam.db 路径")
    parser.add_argument("--no-open", action="store_true", help="只打印链接，不打开浏览器")
    args = parser.parse_args()

    base = args.base.rstrip("/")
    db = Path(args.db)
    if not db.is_file():
        fail(f"找不到数据库 {db}")
    db_uri = db.as_posix()

    # 基线：只取本次请求之后新入队的那条，避免误拿已过期 / 已消费的历史链接。
    before = query_one(db_uri,
                       "SELECT COALESCE(MAX(rowid), 0) FROM notification_outbox "
                       "WHERE kind='magic_link'")[0]

    body = json.dumps({"email": args.email, "redirect_to": "/"}).encode()
    request = urllib.request.Request(
        f"{base}/api/v1/auth/magic-link",
        data=body,
        headers={"Content-Type": "application/json", "Origin": base,
                 "Accept": "application/json"},
        method="POST",
    )
    try:
        with urllib.request.urlopen(request, timeout=8) as response:
            response.read()
    except urllib.error.HTTPError as exc:
        fail(f"申请登录链接失败 HTTP {exc.code}：{exc.read().decode(errors='replace')}")
    except urllib.error.URLError as exc:
        fail(f"连不上 {base}（确认后端 8090 与前端 4323 都在跑）：{exc.reason}")

    row = query_one(db_uri,
                    "SELECT payload, created_at FROM notification_outbox "
                    "WHERE kind='magic_link' AND rowid > ? ORDER BY rowid DESC LIMIT 1",
                    (before,))
    if row is None:
        fail("申请返回成功，但 outbox 没有新记录；检查后端日志里的 auth_magic_link_outbox_failed")

    link = json.loads(row[0]).get("link", "")
    if not link:
        fail("outbox 记录的 payload 里没有 link 字段")
    url = f"{base}{link}" if link.startswith("/") else link

    print(f"邮箱：{args.email}")
    print(f"链接：{url}")
    print("有效 15 分钟（默认 MAGIC_LINK_TTL）、一次性、用完即焚。")
    print("若点开后仍显示未登录：当前后端 COOKIE_SECURE=true，请用 deploy/local-dev.sh 重启后端。")
    if not args.no_open and not webbrowser.open(url):
        print("浏览器未能自动打开，请手动复制上面的链接。", file=sys.stderr)


if __name__ == "__main__":
    main()
