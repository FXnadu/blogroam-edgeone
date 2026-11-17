#!/usr/bin/env python3
# weekly-report.py · BlogRoam 每周运维简报 → 飞书
#
# 设计约束：
#   - 只读：不写库、不改服务状态，任何探测失败都不影响线上；
#   - 零依赖：只用 Python 3 标准库 + openssl 命令行（Debian 自带）；
#   - 复用已有的飞书自建应用（/root/feishu-bot/.env 的 APP_ID/APP_SECRET），
#     不额外创建群、不引入 webhook URL；
#   - 任一段采集失败只降级为一行 "采集失败"，不让整份报告丢失。
#
# 用法：
#   python3 weekly-report.py            # 采集并发送
#   python3 weekly-report.py --dry-run  # 只打印，不发送
#
# 目标会话：默认取 /root/feishu-bot/history.json 里的第一个 chat_id（机器人已经在的群）。
# 想改发送目标，用环境变量 FEISHU_CHAT_ID 覆盖；想看私聊改成 open_id + receive_id_type=open_id。

import json
import os
import re
import ssl
import sqlite3
import subprocess
import sys
import time
import urllib.request
from datetime import datetime, timedelta, timezone

HOME = "/opt/blogroam"
DB = f"{HOME}/data/blogroam.db"
CERT = "/etc/letsencrypt/live/blogroam.sumora.cn/fullchain.pem"
SITE = "https://blogroam.sumora.cn"
BOT_ENV = "/root/feishu-bot/.env"
BOT_HISTORY = "/root/feishu-bot/history.json"
TZ = timezone(timedelta(hours=8))

warnings = []


def sh(cmd, timeout=10):
    try:
        return subprocess.run(cmd, shell=True, capture_output=True, text=True,
                              timeout=timeout).stdout.strip()
    except Exception:
        return ""


def load_env(path):
    d = {}
    try:
        with open(path, "r", encoding="utf-8") as f:
            for line in f:
                line = line.strip()
                if not line or line.startswith("#") or "=" not in line:
                    continue
                k, v = line.split("=", 1)
                d[k.strip()] = v.strip().strip('"').strip("'")
    except Exception:
        pass
    return d


def section_host():
    lines = ["🖥 主机"]
    load = open("/proc/loadavg").read().split()[:3]
    mem = {}
    with open("/proc/meminfo") as f:
        for line in f:
            k, v = line.split(":", 1)
            mem[k] = int(v.split()[0]) // 1024
    total, avail = mem.get("MemTotal", 0), mem.get("MemAvailable", 0)
    used = total - avail
    pct = used * 100 // max(total, 1)
    lines.append(f"  负载 {load[0]} / {load[1]} / {load[2]}（1/5/15 分钟）")
    lines.append(f"  内存 {used} / {total} MB（{pct}%），可用 {avail} MB")
    swap_total, swap_free = mem.get("SwapTotal", 0), mem.get("SwapFree", 0)
    if swap_total:
        lines.append(f"  Swap 已用 {swap_total - swap_free} / {swap_total} MB")

    df = sh("df -BG --output=used,size,pcent,avail / | tail -1").split()
    if len(df) >= 4:
        lines.append(f"  磁盘 / 已用 {df[0].rstrip('G')} / {df[1].rstrip('G')} GB（{df[2]}），剩 {df[3].rstrip('G')} GB")
        if int(df[2].rstrip("%")) >= 80:
            warnings.append(f"磁盘使用率 {df[2]}，接近上限")

    up = sh("cut -d' ' -f1 /proc/uptime")
    if up:
        lines.append(f"  已运行 {int(float(up)) // 86400} 天")
    if avail < 150:
        warnings.append(f"可用内存仅 {avail} MB")
    return lines


def section_site():
    lines = ["🌐 站点"]
    code = "?"
    try:
        ctx = ssl.create_default_context()
        req = urllib.request.Request(f"{SITE}/healthz", headers={"User-Agent": "blogroam-report/1.0"})
        with urllib.request.urlopen(req, timeout=15, context=ctx) as r:
            code = r.status
    except Exception as e:
        code = getattr(e, "code", "ERR")
        warnings.append(f"公网 /healthz 探测失败：{type(e).__name__}")
    lines.append(f"  {SITE}/healthz → {code}")

    if os.path.exists(CERT):
        out = sh(f"openssl x509 -enddate -noout -in {CERT}")
        m = re.search(r"notAfter=(.+)", out)
        if m:
            try:
                exp = datetime.strptime(m.group(1).strip(), "%b %d %H:%M:%S %Y %Z").replace(tzinfo=timezone.utc)
                days = (exp - datetime.now(timezone.utc)).days
                lines.append(f"  TLS 证书剩余 {days} 天（{exp.astimezone(TZ):%Y-%m-%d} 到期）")
                if days < 14:
                    warnings.append(f"证书只剩 {days} 天，检查 certbot 续期")
            except Exception:
                lines.append(f"  证书到期时间：{m.group(1).strip()}")
    else:
        lines.append("  TLS 证书：未找到")
        warnings.append("未找到 blogroam 证书文件")

    state = sh("systemctl is-active blogfeed-serve")
    rss = sh("ps -o rss= -C blogfeed 2>/dev/null | head -1")
    since = sh("systemctl show blogfeed-serve -p ActiveEnterTimestamp --value")
    lines.append(f"  blogfeed-serve：{state or 'unknown'}"
                 f"{'，内存 ' + str(int(rss) // 1024) + ' MB' if rss.strip() else ''}")
    if state != "active":
        warnings.append("blogfeed-serve 不是 active")
    if since:
        try:
            started = datetime.strptime(since.split(".")[0], "%a %Y-%m-%d %H:%M:%S")
            lines.append(f"  本次启动：{started:%m-%d %H:%M}（{(datetime.now() - started).days} 天前）")
        except Exception:
            pass
    timer_count = sh("systemctl list-timers --all --no-pager | grep -cE 'blogfeed-|blogroam-'")
    lines.append(f"  定时器：crawl / backup / 周报 共 {timer_count or 0} 个")
    return lines


def section_crawl():
    lines = ["🕸 抓取"]
    try:
        c = sqlite3.connect(f"file:{DB}?mode=ro", uri=True)
        row = c.execute(
            "select started_at, status, sources_due, sources_ok, sources_failed, peak_mem_mb "
            "from crawl_runs order by started_at desc limit 1").fetchone()
        if row:
            started, status, due, ok, failed, peak = row
            when = datetime.fromtimestamp(started, TZ)
            ago = (datetime.now(TZ) - when)
            ago_s = f"{int(ago.total_seconds() // 3600)} 小时前"
            lines.append(f"  最近一轮 {when:%m-%d %H:%M}（{ago_s}）：{status}")
            lines.append(f"  源 {due} 个，成功 {ok}，失败 {failed}，峰值内存 {peak} MB")
            if status != "completed":
                warnings.append(f"最近抓取状态为 {status}")
            if ago > timedelta(hours=3):
                warnings.append(f"最近一轮抓取已过去 {int(ago.total_seconds() // 3600)} 小时，timer 可能没跑")
            if failed and failed > 0:
                warnings.append(f"本轮有 {failed} 个源抓取失败")
        else:
            lines.append("  还没有抓取记录")

        abnormal = c.execute("select count(*) from blogs where status='abnormal'").fetchone()[0]
        offline = c.execute("select count(*) from blogs where status='offline'").fetchone()[0]
        total_blogs = c.execute("select count(*) from blogs").fetchone()[0]
        articles = c.execute("select count(*) from articles").fetchone()[0]
        normal = total_blogs - offline - abnormal
        lines.append(f"  异常源 {abnormal} 个")
        if abnormal:
            warnings.append(f"有 {abnormal} 个源处于 abnormal")
        lines.append("")
        lines.append("💾 数据")
        lines.append(f"  博客 {total_blogs} 个（正常 {normal} / 下架 {offline} / 异常 {abnormal}）")
        lines.append(f"  文章 {articles} 篇")
        size_kb = os.path.getsize(DB) // 1024 if os.path.exists(DB) else 0
        lines.append(f"  数据库 {size_kb} KB")
        c.close()
    except Exception as e:
        lines.append(f"  数据库采集失败：{type(e).__name__}")
        warnings.append("数据库采集失败")

    backups = sh("ls -1t /var/backups/blogroam/*.db 2>/dev/null | head -1")
    if backups:
        age_h = (time.time() - os.path.getmtime(backups)) / 3600
        lines.append(f"  最近备份 {age_h:.1f} 小时前（{os.path.basename(backups)}）")
        if age_h > 48:
            warnings.append(f"最近备份已是 {age_h:.0f} 小时前")
    else:
        lines.append("  最近备份：无")
        warnings.append("备份目录没有快照")
    return lines


def feishu_target():
    chat = os.environ.get("FEISHU_CHAT_ID", "")
    if chat:
        # oc_ 前缀是群聊，ou_ 前缀是私聊；按前缀选 receive_id_type。
        return chat, ("open_id" if chat.startswith("ou_") else "chat_id")
    try:
        with open(BOT_HISTORY, "r", encoding="utf-8") as f:
            d = json.load(f)
        for k in d:
            if k.startswith("oc_"):
                return k, "chat_id"
            if k.startswith("ou_"):
                return k, "open_id"
    except Exception:
        pass
    return "", "chat_id"


def send(text):
    env = load_env(BOT_ENV)
    app_id, secret = env.get("APP_ID"), env.get("APP_SECRET")
    if not app_id or not secret:
        print("缺少 APP_ID / APP_SECRET，无法发送", file=sys.stderr)
        return False
    target, id_type = feishu_target()
    if not target:
        print("找不到发送目标（history.json 无 chat_id）", file=sys.stderr)
        return False

    req = urllib.request.Request(
        "https://open.feishu.cn/open-apis/auth/v3/tenant_access_token/internal",
        data=json.dumps({"app_id": app_id, "app_secret": secret}).encode(),
        headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=20) as r:
        tok = json.load(r)
    if tok.get("code") != 0:
        print(f"取 token 失败：{tok}", file=sys.stderr)
        return False

    body = {
        "receive_id": target,
        "msg_type": "text",
        "content": json.dumps({"text": text}, ensure_ascii=False),
    }
    req = urllib.request.Request(
        f"https://open.feishu.cn/open-apis/im/v1/messages?receive_id_type={id_type}",
        data=json.dumps(body, ensure_ascii=False).encode("utf-8"),
        headers={"Content-Type": "application/json; charset=utf-8",
                 "Authorization": f"Bearer {tok['tenant_access_token']}"})
    with urllib.request.urlopen(req, timeout=20) as r:
        res = json.load(r)
    if res.get("code") != 0:
        print(f"发送失败：{res}", file=sys.stderr)
        return False
    print(f"已发送到 {target}")
    return True


def main():
    dry = "--dry-run" in sys.argv
    today = datetime.now(TZ)
    head = [f"📊 BlogRoam 周报 · {today:%Y-%m-%d}", "─" * 18]

    body = []
    for fn in (section_host, section_site, section_crawl):
        try:
            body += fn()
        except Exception as e:
            body.append(f"  采集失败：{type(e).__name__}")
            warnings.append(f"{fn.__name__} 异常")
        body.append("")

    tail = ["⚠️ 需要注意"]
    tail += [f"  · {w}" for w in warnings] if warnings else ["  一切正常 ✅"]

    text = "\n".join(head + body + tail)
    print(text)
    if dry:
        print("\n[--dry-run] 未发送")
        return 0
    return 0 if send(text) else 1


if __name__ == "__main__":
    sys.exit(main())
