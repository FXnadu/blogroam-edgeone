# 主机部署口径 · nginx（deploy/host-nginx/）

这里是 **`8.138.188.136` 这台服务器的实际部署口径**，是 `deploy/production/` 的
**主机覆盖层**，不是替代品。仓库的生产基线仍然是
[deploy/production/README.md](../production/README.md)（Caddy + 三个 systemd unit +
两个 timer），本目录只处理「这台机器上 Caddy 换成 nginx」带来的差异与运维脚本。

## 为什么是 nginx 而不是 Caddy

`deploy/production/Caddyfile` 假设由 Caddy 终止 TLS 并独占 80/443。这台机器不是：

- nginx 1.22.1 已经在跑 5 个站点（`j.sumora.cn`、`cmt.denjuy.com`、
  `cmt.dengjunyu.com`、`cmt.yyzb.sumora.cn`、`pic.denjuy.com`），独占 80/443。
  装 Caddy 要么抢端口，要么把 5 个站全迁走，风险远大于收益；
- 证书用 certbot（与本机既有站点同一套），没有用 Caddy 的自动 HTTPS。

代价是下面三条能力差异，都写在 nginx 配置的头部注释里：

1. 没有 zstd/brotli —— Debian 的 nginx 未编这些模块，只有 gzip；
2. 无法删除 `Server` 响应头（缺 headers-more 模块），只能用 `server_tokens off` 隐藏版本号；
3. `/404.html` 用 `internal`，直接访问返回 404；Caddy 版会返回 200。

## 文件清单

| 文件 | 用途 |
| --- | --- |
| `README.md` | 本文件：主机口径说明与运维流程 |
| `nginx/blogroam.sumora.cn` | 完整 vhost（443 + 静态 + 反代 + 404 + 缓存头） |
| `nginx/blogroam.sumora.cn.http-only` | 首装签发证书前用的 80-only vhost |
| `nginx/snippets/blogroam-headers.conf` | 安全响应头片段（每个 location 都要 include） |
| `nginx/snippets/blogroam-proxy.conf` | 反代 + XFF 覆盖片段 |
| `check-config-nginx.sh` | 配置自检（替代 Caddy 版 `check-config.sh`） |
| `update.sh` | 一键更新：备份 → 同步产物 → 换二进制 → 迁移 → 验收 |
| `build-release.ps1` | `build-release.sh` 的 PowerShell 等价实现（Windows 沙箱用） |

## 装到服务器上

本目录在仓库里，服务器上对应的运行副本是 `/opt/blogroam/site/`（不在发布包里，
`release.sh` / `update.sh` 都不会覆盖它）：

```bash
scp nginx/snippets/blogroam-*.conf root@HOST:/etc/nginx/snippets/
scp nginx/blogroam.sumora.cn      root@HOST:/etc/nginx/sites-available/blogroam.sumora.cn
scp check-config-nginx.sh update.sh root@HOST:/opt/blogroam/site/
scp README.md                    root@HOST:/opt/blogroam/site/
ssh root@HOST 'chmod 0755 /opt/blogroam/site/*.sh && ln -sfn /etc/nginx/sites-available/blogroam.sumora.cn /etc/nginx/sites-enabled/blogroam.sumora.cn && nginx -t && systemctl reload nginx'
```

**改了本目录的文件记得同步过去**，否则服务器上跑的还是旧副本。

## 日常更新代码

```bash
# 1) 本地构建产物
bash deploy/production/build-release.sh          # 产出 dist-release/
#    Windows 沙箱里 Git Bash 起不来（Cygwin 需要具名管道），用等价脚本：
#    powershell -ExecutionPolicy Bypass -File deploy\host-nginx\build-release.ps1

# 2) 打包
tar -czf blogroam-release.tar.gz -C dist-release .

# 3) 上传
scp blogroam-release.tar.gz root@HOST:/tmp/

# 4) 服务器一键更新（自带备份、自检、迁移、重启、验收）
ssh root@HOST "bash /opt/blogroam/site/update.sh /tmp/blogroam-release.tar.gz"
```

`update.sh` 做八件事：解包校验 → 预告迁移差异 → 配置自检（不改状态）→ **备份数据库**
→ 停 crawl timer → 同步 `web/`+`migrations/`+`deploy/` → 调 `release.sh` 换二进制并
`migrate up` → 恢复 timer 并验收四项 URL（期望 200/200/200/404）。任一步失败即停；
配置自检失败时服务完全不动。

顺序不能颠倒：`release.sh` 内部的 `migrate up` 读的是 `/opt/blogroam/migrations`，
新迁移必须先落位，否则会出现「新二进制 + 旧库」，启动就报缺表。

只换后端二进制、不动前端时，可以直接用：

```bash
CHECK_CONFIG=/opt/blogroam/site/check-config-nginx.sh \
  bash /opt/blogroam/deploy/release.sh /tmp/blogfeed-new
```

`update.sh` 已自动传这个变量，无需手工指定。

## 更新会覆盖什么、不会覆盖什么

| 路径 | 更新时 | 说明 |
| --- | --- | --- |
| `/usr/local/bin/blogfeed` | **覆盖** | 旧版本先备份为 `blogfeed.prev` |
| `/opt/blogroam/web/` | **整目录替换** | Astro 构建产物；手工改这里必丢 |
| `/opt/blogroam/migrations/` | **整目录替换** | 只是 schema 脚本，不含数据 |
| `/opt/blogroam/deploy/` | **覆盖** | 运维脚本（release/rollback/backup/restore-check） |
| `/opt/blogroam/data/` | **不动** | SQLite 库与 WAL，代码更新永不覆盖 |
| `/var/backups/blogroam/` | **不动** | 快照目录，在安装根之外，删 `/opt/blogroam` 也不影响 |
| `/etc/blogroam.env` | **不动** | 只有换 OAuth/SMTP/域名时手工改 |
| `/opt/blogroam/site/` | **不动** | 本目录的服务器副本 |
| `/etc/nginx/sites-available/blogroam.sumora.cn` | **不动** | 反代配置 |
| `/etc/letsencrypt/live/blogroam.sumora.cn/` | **不动** | certbot 自动续期 |

数据库唯一的真实风险是**迁移改 schema**：`migrations/*.up.sql` 是设计上要执行的；
而 `migrations/*.down.sql` 全是 `DROP TABLE`，所以 `rollback.sh` 里的 `migrate down`
在**生产会删表**——回滚请用「恢复快照」，不要用 down。

`update.sh` 第 4 步在动任何东西之前先做一次快照，加上每日 03:12 的自动快照
（保留 7 天），任何一次更新都有可回退点。

## 每周运维简报（飞书）

`blogroam-weekly-report.timer` 每周一 09:00（Asia/Shanghai）跑一次 `weekly-report.py`，
把主机 / 站点 / 抓取 / 数据四段摘要推到飞书。`Persistent=true`，关机错过的会在开机后补发一次。

- **发送通道**：复用 `/root/feishu-bot/.env` 里已有的 `APP_ID` / `APP_SECRET` 调飞书
  OpenAPI，目标是 `history.json` 里机器人已在的那个群（`oc_...`）。不新建群、不需要
  另配 webhook。
- **换发送目标**：`systemctl edit blogroam-weekly-report.service`，加一行
  `Environment=FEISHU_CHAT_ID=ou_xxx`；`ou_` 前缀按私聊发，`oc_` 前缀按群发。
- **手动跑一次**：`systemctl start blogroam-weekly-report.service`，
  结果看 `journalctl -u blogroam-weekly-report -n 40`。
- **只预览不发送**：`python3 /opt/blogroam/site/weekly-report.py --dry-run`。
- **会告警的条件**：磁盘 ≥80%、可用内存 <150 MB、证书 <14 天、服务非 active、
  最近抓取非 `completed` 或已超过 3 小时、有 abnormal 源、最近备份超过 48 小时。
  全部正常时最后一行是「一切正常 ✅」。

脚本只读：只查库、读 /proc、调一次公网 `/healthz`，任何探测失败都降级成一行
「采集失败」，不会写入数据库，也不影响服务。

## 本机状态变更记录

| 时间 | 变更 |
| --- | --- |
| 2026-11-17 | 停用 `dsh-harness`（pm2 app，`/opt/dsh`，原占 242 MB，仅监听 `127.0.0.1:3080`，无 nginx 依赖）。已 `pm2 delete` 并 `pm2 save --force`，重启不会复活；内存占用 961 MB → 724 MB。恢复命令：`pm2 start /usr/bin/bash --name dsh-harness -- -c "cd /opt/dsh && /opt/dsh/node_modules/.bin/dsh web --no-open" && pm2 save` |
| 2026-11-17 | 新增每周运维简报 timer（见上节） |

## 本机关键路径

| 用途 | 路径 |
| --- | --- |
| 二进制 | `/usr/local/bin/blogfeed` |
| 安装根 / 静态站 | `/opt/blogroam`（`web/` 为 Astro 产物） |
| 生产配置 | `/etc/blogroam.env`（`0640 root:blogroam`，含 OAuth/SMTP 明文） |
| 数据库 | `/opt/blogroam/data/blogroam.db`（SQLite WAL） |
| 备份快照 | `/var/backups/blogroam/`（保留 7 天，每日 03:12） |
| nginx vhost | `/etc/nginx/sites-available/blogroam.sumora.cn` |
| nginx 片段 | `/etc/nginx/snippets/blogroam-{headers,proxy}.conf` |
| TLS 证书 | `/etc/letsencrypt/live/blogroam.sumora.cn/`（certbot 自动续期） |
| 访问日志 | `/var/log/nginx/blogroam-access.log` |
| 应用日志 | `journalctl -u blogfeed-serve` |

## 两个已经踩过的坑

**目录权限**：`/opt/blogroam` 必须是 `0755`。nginx worker 以 `www-data` 运行，需要能
**进入**这个目录才能读 `web/`；`0750` 会导致全站静态资源 403，而 `/api` 与 `/healthz`
一切正常（走反代不读文件），极易误判成反代配置问题。

放开父目录不影响保密性，因为 `/opt/blogroam/data` 仍是 `0750 blogroam:blogroam`、
`/etc/blogroam.env` 是 `0640 root:blogroam`，`www-data` 都读不到。

**运维子命令要带工作目录**：`DB_PATH` / `MIGRATIONS_DIR` 是相对路径，按
`WorkingDirectory` 解析。systemd 里已设 `/opt/blogroam`，但手工执行必须先 `cd`
过去，否则会报 `create db dir: mkdir data: permission denied`（在 `/root` 下建不出
`data/`）：

```bash
cd /opt/blogroam
runuser -u blogroam -- env BLOGROAM_CONFIG=/etc/blogroam.env /usr/local/bin/blogfeed migrate status
```

## 首次上线做过的一次性动作

1. `migrations/0002_seed_dev_sources.up.sql` 会插入两条 `*.invalid` 种子源，
   已用 `blogfeed edit <id> status offline` 下架（**不要**改已冻结的迁移文件）：
   - `01JDYSEED000000000000000A1`（seed-a.invalid）
   - `01JDYSEED000000000000000B2`（seed-b.invalid）
2. 建了 `blogroam` 系统用户（uid 999），`/opt/blogroam`、`/opt/blogroam/data`、
   `/var/backups/blogroam` 均归它所有。
3. 装了 `deploy/production/systemd/` 那一套 unit（serve + crawl.timer + backup.timer）。
   crawl 与 backup 是 oneshot，只 enable timer，不 enable service。
4. 证书用 `certbot certonly --webroot -w /var/www/acme -d blogroam.sumora.cn` 签发，
   续期由 `certbot.timer` 负责。

## 首装的完整顺序（灾难恢复用）

```bash
# 0) nginx vhost：先装 http-only 版本，签发证书后再换完整版
scp nginx/blogroam.sumora.cn.http-only root@HOST:/etc/nginx/sites-available/blogroam.sumora.cn
ln -sfn /etc/nginx/sites-available/blogroam.sumora.cn /etc/nginx/sites-enabled/blogroam.sumora.cn
nginx -t && systemctl reload nginx
certbot certonly --webroot -w /var/www/acme -d blogroam.sumora.cn --cert-name blogroam.sumora.cn \
  --non-interactive --agree-tos
scp nginx/blogroam.sumora.cn root@HOST:/etc/nginx/sites-available/blogroam.sumora.cn
nginx -t && systemctl reload nginx

# 1) 用户与目录
useradd --system --home /opt/blogroam --shell /usr/sbin/nologin blogroam
install -d -o blogroam -g blogroam -m 0750 /opt/blogroam /opt/blogroam/data /var/backups/blogroam
chmod 0755 /opt/blogroam          # nginx 需要能进入（见上文「目录权限」）

# 2) 产物
install -m 0755 dist-release/blogfeed /usr/local/bin/blogfeed
cp -R dist-release/web dist-release/migrations dist-release/deploy /opt/blogroam/
chown -R blogroam:blogroam /opt/blogroam

# 3) 配置（含 OAuth / SMTP，不进 Git）
install -m 0640 -o root -g blogroam /path/to/blogroam.env /etc/blogroam.env

# 4) systemd
install -m 0644 /opt/blogroam/deploy/production/systemd/* /etc/systemd/system/
systemctl daemon-reload
systemctl enable --now blogfeed-serve.service
systemctl enable --now blogfeed-crawl.timer blogfeed-backup.timer

# 5) 自检
bash /opt/blogroam/site/check-config-nginx.sh /etc/blogroam.env blogroam.sumora.cn
```
