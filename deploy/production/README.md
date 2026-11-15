# 生产部署口径（deploy/production/）

这是本项目**唯一一套用于生产**的部署配置。它解决上线审计里发现的三个问题：
仓库里没有生产 Caddyfile、两套同名 systemd unit 配置互相冲突且都未定稿、
生产 env 文件没有模板。本目录只新增文件，**不改动** `deploy/` 与 `deploy/systemd/`
下的既有文件，本地联调继续用原来的配置。

## 1. 三套配置的关系（重要）

| 目录 | 用途 | 生产是否使用 |
| --- | --- | --- |
| `deploy/Caddyfile` | 本地联调（`auto_https off`、`:8080`、相对 root） | 否 |
| `deploy/*.service|timer`（根目录） | 历史「生产版」：env 用 `/etc/blogroam.env`，但**没有 backup unit** | 否 |
| `deploy/systemd/*` | 历史「开发版」：env 用 `/opt/blogroam/blogroam.env`、无 User、GOMEMLIMIT=448MiB | 否 |
| **`deploy/production/*`** | **本目录：Caddy + 3 service + 2 timer + env 模板 + 构建脚本** | **是** |

三套 unit **文件名相同**，安装时只能选一套。若 `/etc/systemd/system/` 里已装过旧的，
先 `systemctl disable --now` 并删除同名文件，再装本套，否则会互相覆盖。

## 2. 上线前必须替换的占位

**正式域名已定稿：`blogroam.sumora.cn`**（后续切到 `blogroam.com`，见 §7）。
`env.example` 的 `PUBLIC_BASE_URL` / `OAUTH_REDIRECT_URI`、`Caddyfile` 默认值、
`caddy.service.d-blogroam.conf` 都已写入该域名，无需再替换。

| 位置 | 占位 | 换成 |
| --- | --- | --- |
| `env.example` → `/etc/blogroam.env` | `OAUTH_CLIENT_ID/SECRET` | 生产 GitHub OAuth App 凭据（回调逐字匹配） |
| 同上 | `SMTP_HOST/USERNAME/PASSWORD/FROM` | 465 隐式 SSL 的真实发信凭据 |
| 构建脚本 | `PUBLIC_CONTACT_EMAIL` | 条款 / 隐私页唯一联系邮箱（真实可收信） |
| DNS | — | `blogroam.sumora.cn` A/AAAA 指向本机；发信域 SPF / DKIM / DMARC |
| GitHub OAuth App | — | Homepage / callback 必须与上表域名逐字一致（外部系统，脚本改不到） |

替换后用 `bash deploy/production/check-config.sh /etc/blogroam.env blogroam.sumora.cn`
自检，避免域名三处不一致导致登录回调失败。

**不要**把本地 `.env.local`（含明文凭据）上传或打进产物。生产凭据只放 `/etc/blogroam.env`，
权限 `0640 root:blogroam`，`blogroam` 组可读是因为 `BLOGROAM_CONFIG` 会让应用自己再读一次。

## 3. 首次安装顺序

```bash
# 0) 前置：确认工作区里已完成的功能都已提交，再从 Git 构建产物。
#    用 build-release.sh 生成的 RELEASE_INFO.txt 会打印未提交变更数，便于上线前复核；
#    若非 0，先核对是不是会缺功能（例如某次迭代的迁移文件仍是未跟踪状态）。

# 1) 建用户、目录与权限
sudo useradd --system --home /opt/blogroam --shell /usr/sbin/nologin blogroam
sudo install -d -o blogroam -g blogroam -m 0750 /opt/blogroam /opt/blogroam/data
sudo install -d -o blogroam -g blogroam -m 0750 /var/backups/blogroam
sudo install -d -o caddy -g caddy -m 0750 /var/log/caddy

# 2) 产物（本机执行 deploy/production/build-release.sh 后，把 dist-release/ 上传）
sudo install -m 0755 dist-release/blogfeed /usr/local/bin/blogfeed
sudo cp -R dist-release/web /opt/blogroam/web
sudo cp -R dist-release/migrations /opt/blogroam/migrations
sudo cp -R dist-release/deploy /opt/blogroam/deploy
sudo chown -R blogroam:blogroam /opt/blogroam

# 3) 生产配置
sudo cp deploy/production/env.example /etc/blogroam.env   # 然后填真实值
sudo chown root:blogroam /etc/blogroam.env && sudo chmod 0640 /etc/blogroam.env

# 4) Caddy（caddy 用户需能绑定 80/443，发行版包已配好 cap_net_bind_service）
sudo cp deploy/production/Caddyfile /etc/caddy/Caddyfile
sudo install -d -m 0755 /etc/systemd/system/caddy.service.d
sudo install -m 0644 deploy/production/caddy.service.d-blogroam.conf \
  /etc/systemd/system/caddy.service.d/10-blogroam.conf
sudo systemctl daemon-reload
# 先校验语法再重载，避免配置写错直接把站点打挂
caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile
sudo systemctl reload caddy || sudo systemctl restart caddy

# 5) systemd：只装本目录这一套
sudo install -m 0644 deploy/production/systemd/* /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now blogfeed-serve.service
sudo systemctl enable --now blogfeed-crawl.timer
sudo systemctl enable --now blogfeed-backup.timer
# crawl / backup 两个 service 是 Type=oneshot，由 timer 触发，不要 enable。

# 6) 配置自检（域名一致性 / 占位残留 / 凭据缺失 / 产物齐备）
CHECK_ARTIFACTS=1 bash deploy/production/check-config.sh /etc/blogroam.env blogroam.sumora.cn
```

发布与回滚继续用 `deploy/release.sh` / `deploy/rollback.sh`（脚本默认路径与本套一致：
`/usr/local/bin/blogfeed`、`/opt/blogroam`、`/etc/blogroam.env`、健康检查 `127.0.0.1:8090`）。

## 4. 装完当场验证

```bash
curl -fsS https://blogroam.sumora.cn/healthz                 # {"status":"ok"}
curl -fsSI https://blogroam.sumora.cn/api/v1/feed           # 200 + X-Cache 头
curl -fsS -o /dev/null -w '%{http_code}\n' https://blogroam.sumora.cn/mock/feed.json   # 404
curl -sS -o /dev/null -w '%{http_code}\n' https://blogroam.sumora.cn/no-such-page      # 404（站点 404 页）
curl -sS https://blogroam.sumora.cn/no-such-page | grep -q '这个地址没有内容'          # 404 响应体正确
curl -sS -o /dev/null -w '%{http_code}\n' https://blogroam.sumora.cn/terms/            # 200（多页目录未被误判）
journalctl -u blogfeed-serve -n 50 --no-pager   # 无 panic / 无 config.Load 报错
systemctl list-timers blogfeed-crawl.timer blogfeed-backup.timer
sudo -u blogroam /usr/local/bin/blogfeed migrate status
sudo -u blogroam bash /opt/blogroam/deploy/backup.sh          # 生成快照
sudo -u blogroam bash /opt/blogroam/deploy/restore-check.sh <快照路径>
```

## 5. 上线前还要注意

- **清理种子假源**：`migrations/0002_seed_dev_sources.up.sql` 会插入 2 条 `*.invalid`
  开发假源，首次自动迁移后进生产库。用 `blogfeed list-abnormal` 查看并在后台下架，
  不要直接改已冻结的迁移文件。
- **回滚会删数据**：`migrations/*.down.sql` 是 `DROP TABLE`，`rollback.sh` 里的
  `migrate down` 在生产会丢表。上线前必须先做一次基于快照的恢复演练，回滚路径以
  「恢复快照」为主、`migrate down` 只用于预发环境。
- **假定值待实测**：`MemoryMax=512M` / `GOMEMLIMIT=400MiB` / 每小时整点抓取 /
  每日 03:10 备份都是文档给定或合理假定值，需在 2C2G 真机跑一轮后调整。
- **可观测**：`/healthz` 目前只返回状态、不查库；结构化日志能定位抓取失败、
  认证失败与 outbox 发送失败，但线上复核仍需按 `docs/验收/上线检查单.md` 逐条留痕。
- **XFF 口径（Caddy v2.11.9 实测，2026-11-15）**：默认 `reverse_proxy` 就会把伪造的
  `X-Forwarded-For` / `X-Forwarded-Proto` 覆盖为真实 TCP 对端与 scheme（伪造
  `6.6.6.6` / `https` 时上游收到 `127.0.0.1` / `http`）。配置里仍显式写了 `header_up`，
  Caddy 因此会报 `Unnecessary header_up` 警告——这是有意保留的跨版本安全契约，
  不影响 `caddy validate`（仍返回 `Valid configuration`）。若前面加 CDN，覆盖会把
  所有用户归到同一代理 IP，须改用 `trusted_proxies` 并同步改 Go 侧 `clientIP()`。
- **多页路由与 404**：静态根是 `/opt/blogroam/web`（发布包内 `web/` 直接就是 dist
  内容，**没有** 再套一层 `dist`）。catch-all 用 `try_files {path} {path}/index.html`
  两跳：少了第二跳会让 `/terms/` 这类目录页全站 404；**不要**再把 `/index.html`
  加回末项，那会让任意错路径以 200 返回首页（soft 404）。未命中时 `file_server`
  产生 404，交给 `handle_errors 404` 渲染 `web/404.html`，状态码保持 404。
  `/404.html` 不能写进 `try_files` 末项——那是 rewrite，`file_server` 会以 200 返回。
  `handle_errors` 只匹配 404：`/api/*` 上游返回的 JSON 4xx 不触发错误路由，5xx 也
  仍走 Caddy 默认错误响应。发布脚本与 `check-config.sh` 都会校验 `web/404.html`。
- **博客详情共享壳页**：`/blogs/*` 是单独一条 handle，末项回落到
  `/blogs/detail/index.html`（id 由运行时 API 决定，静态构建不枚举）。因此
  `/blogs/` 下的错路径仍会 200 返回详情壳页，这是该路由方案的已知例外，
  不是 404 规则失效；要收紧需按 id 合法性判断，属另案。

## 6. 本套能销账 / 不能销账的验收项

能销账（本地可交付）：正式域名落地与切换清单、生产 Caddy 站点配置、生产 env 模板、
一套定稿且含备份的 systemd 编排、Linux `CGO_ENABLED=0` 单二进制构建产物与留痕、
联系邮箱与站点地址的构建期强制注入、`/mock/*.json` 对外屏蔽、XFF 伪造防护、
发布产物独立 outDir（不受并行构建覆盖）、配置自检脚本、站点 404 页与正确的 404 状态码。

**已实测（2026-11-15）**：生产 Caddyfile 经 Caddy v2.11.9 `fmt` / `validate` 通过，
环境变量切到 `blogroam.com` 也通过；`check-config.sh` 正向 1 例 + 负向 2 例；
用真实发布包 + 生产等价 Caddy 配置起本机反代，17 页静态站各页 title 正确、
`/healthz` 与 `/api/v1/feed`、`/api/v1/blogs` 均 200、`/mock/*` 404、安全响应头齐备、
canonical 与 sitemap 均为 `https://blogroam.sumora.cn`、法务页邮箱为注入值、
管理端「加载更多」进入产物。发布脚本 `SCRIPT_EXIT=0`，占位邮箱 0 处。

**补充实测（2026-11-15 晚，本机 Caddy v2.11.9 + 等价配置）**：两份 Caddyfile 经
`validate` 通过；临时反代验证 10 项——首页、`/terms/`、`/terms`、`/blogs`、
`/blogs/detail` 与动态 `/blogs/<id>` 均 200，未知路径及多段未知路径 404 且响应体是
站点 404 页，`/404.html` 直访 200，`/api/*` 上游 404 仍原样返回 JSON。

仍需真实环境（本套不能替代）：域名与证书签发、OAuth App 与 SMTP 凭据注入及真实投递、
systemd 首次安装与 timer 触发、生产数据量恢复演练、发布/回滚实跑、P95 / 1000 源一轮 /
连续两周无 OOM 压测、106 条 UC 与上线检查单逐条留痕。

## 7. 切换域名到 blogroam.com

现在正式域名是 `blogroam.sumora.cn`，`blogroam.com` 尚未接入。切换按序做：

1. **DNS 先行**：给 `blogroam.com` 配 A/AAAA 指向本机，确认 80/443 可达（自动 HTTPS 前置）。
2. **改 4 处，缺一不可**：

   | 位置 | 改成 |
   | --- | --- |
   | `/etc/systemd/system/caddy.service.d/10-blogroam.conf` | `Environment=BLOGROAM_DOMAIN=blogroam.com` |
   | `/etc/blogroam.env` | `PUBLIC_BASE_URL=https://blogroam.com` |
   | `/etc/blogroam.env` | `OAUTH_REDIRECT_URI=https://blogroam.com/api/v1/auth/github/callback` |
   | GitHub OAuth App | Homepage URL 与 Authorization callback URL（**外部系统，脚本改不到**） |

   仓库侧同步 `deploy/production/caddy.service.d-blogroam.conf`、`env.example` 头部注释、
   `Caddyfile` 的默认值并**提交**，否则下次部署会把旧域名装回去。
3. **自检**：`bash deploy/production/check-config.sh /etc/blogroam.env blogroam.com`
4. **生效**：`sudo systemctl daemon-reload && sudo systemctl reload caddy`（Caddy 自动为
   新域名签发证书）；再 `sudo systemctl restart blogfeed-serve` 让新的 TrustedOrigins 生效。
5. **过渡期保留旧域名 301**：主站块此时已是新域名，在 Caddyfile 另加一段
   `blogroam.sumora.cn { redir https://blogroam.com{uri} permanent }`；旧域名证书继续续期，
   直到流量切完。注意两段站点块不能同名。
6. **验证**：`curl -fsS https://blogroam.com/healthz`；`/api/v1/auth/github/start` 302 里的
   `redirect_uri` 是否为新域名；真实走一遍登录回调拿回会话 cookie。

核对残留：`grep -rn 'blogroam.sumora.cn' deploy/production/`（应只剩 §7 的说明与过渡期示例）。
