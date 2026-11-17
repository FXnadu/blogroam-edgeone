# 生产部署口径（deploy/production/）

这是本项目**唯一一套用于生产**的部署配置。它解决上线审计里发现的三个问题：
仓库里没有生产 Caddyfile、两套同名 systemd unit 配置互相冲突且都未定稿、
生产 env 文件没有模板。本目录是生产唯一口径；本地联调继续用原来的
`deploy/Caddyfile` 与 `deploy/local-dev.sh`。`deploy/blogfeed-crawl.service` 的
oneshot 重启语义已与生产版同步修正。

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
| 同上 | `SMTP_HOST/USERNAME/PASSWORD/FROM` | 465 隐式 SSL 的真实发信凭据（生产缺任一直接拒绝启动） |
| DNS | — | `blogroam.sumora.cn` A/AAAA 指向本机；发信域 SPF / DKIM / DMARC |
| GitHub OAuth App | — | Homepage / callback 必须与上表域名逐字一致（外部系统，脚本改不到） |

> 联系邮箱已固定为 `hello@blogroam.com`（`web/src/lib/legal.ts`），不再需要构建期注入；
> `build-release.sh` 会拒绝其他值，并校验产物里确实出现该地址。后端的反馈收件人
> `FEEDBACK_TO_EMAIL` 默认同址，一般无需在 `/etc/blogroam.env` 里另设。

`env.example` 的 `APP_ENV=production` 不要改成 `development`。生产模式启动时会校验
`PUBLIC_BASE_URL`、OAuth 三项、`COOKIE_SECURE` 与 SMTP，缺任一直接拒绝启动；只有
`development` 才豁免校验并允许日志邮件模式。

替换后用 `bash deploy/production/check-config.sh /etc/blogroam.env blogroam.sumora.cn`
自检，避免域名三处不一致导致登录回调失败。后续每次发布 `deploy/release.sh` 都会在停
服务前自动执行同一脚本，配置不合格不会动当前版本。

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
# 确认 APP_ENV=production；缺 SMTP / OAuth / PUBLIC_BASE_URL 时 serve 会拒绝启动。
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
# 两者都不设 Restart；单轮失败由下一轮 timer + backlog 补抓（systemd < 254 不接受
# Type=oneshot + Restart=on-failure，会拒绝启动）。

# 6) 首次安装的配置自检（域名一致性 / 占位残留 / 凭据缺失 / 产物齐备）。
# 后续 release.sh 会自动执行；首次安装仍需手动跑一次。
CHECK_ARTIFACTS=1 bash deploy/production/check-config.sh /etc/blogroam.env blogroam.sumora.cn
```

发布与回滚继续用 `deploy/release.sh` / `deploy/rollback.sh`（脚本默认路径与本套一致：
`/usr/local/bin/blogfeed`、`/opt/blogroam`、`/etc/blogroam.env`、健康检查 `127.0.0.1:8090`）。
`release.sh` 默认找同目录下的 `production/check-config.sh`；若服务器上只上传了
`release.sh`，请一并上传该脚本，或用 `CHECK_CONFIG=/path/to/check-config.sh` 指定。

## 4. 装完当场验证

```bash
curl -fsS https://blogroam.sumora.cn/healthz                 # {"status":"ok"}
curl -fsSI https://blogroam.sumora.cn/api/v1/feed           # 200 + X-Cache 头
curl -fsS -o /dev/null -w '%{http_code}\n' https://blogroam.sumora.cn/mock/feed.json   # 404
curl -sS -o /dev/null -w '%{http_code}\n' https://blogroam.sumora.cn/no-such-page      # 404（站点 404 页）
curl -sS https://blogroam.sumora.cn/no-such-page | grep -q '这个地址没有内容'          # 404 响应体正确
curl -sS -o /dev/null -w '%{http_code}\n' https://blogroam.sumora.cn/terms/            # 200（多页目录未被误判）
# 传输压缩与缓存头（1000 人同时在线时决定带宽，X-05 §2.1）。
# 注意用 GET + -D - 看响应头：HEAD（curl -I）不带响应体，Caddy 不会给它加
# Content-Encoding，用 -I 检查压缩会得到假阴性（本机 caddy v2.11 实测）。
curl -fsS -o /dev/null -D - -H 'Accept-Encoding: gzip' https://blogroam.sumora.cn/ | grep -i 'content-encoding: gzip'
asset=$(curl -fsS https://blogroam.sumora.cn/ | grep -o '/_astro/[^"]*\.js' | head -1)
curl -fsSI "https://blogroam.sumora.cn$asset" | grep -i 'cache-control: public'   # 静态资源 immutable 长缓存（这条 HEAD 可以，Cache-Control 与 body 无关）
journalctl -u blogfeed-serve -n 50 --no-pager   # 无 panic / 无 validate config 报错
systemctl list-timers blogfeed-crawl.timer blogfeed-backup.timer
sudo -u blogroam /usr/local/bin/blogfeed migrate status      # 库落后于二进制时列出待应用迁移并以 1 退出（X-05 §6）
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
- **证书监控**：Caddyfile 里的 `email` 只作为 ACME 账户联系方式，Caddy 不会在续期
  失败时主动告警；Let's Encrypt 也已停止证书到期提醒邮件。请用外部监控检查证书
  剩余天数，并关注 `journalctl -u caddy` 的续期失败日志，不要依赖 `email` 通知。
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
联系邮箱与站点地址的构建期校验、`/mock/*.json` 对外屏蔽、XFF 伪造防护、
发布产物独立 outDir（不受并行构建覆盖）、配置自检脚本、站点 404 页与正确的 404 状态码。

**已实测（2026-11-15）**：生产 Caddyfile 经 Caddy v2.11.9 `fmt` / `validate` 通过，
环境变量切到 `blogroam.com` 也通过；`check-config.sh` 正向 1 例 + 负向 2 例；
用真实发布包 + 生产等价 Caddy 配置起本机反代，17 页静态站各页 title 正确（当时基线；2026-11-16 `/ops` 并入 `/admin` 后构建为 18 页，含跳转别名）、
`/healthz` 与 `/api/v1/feed`、`/api/v1/blogs` 均 200、`/mock/*` 404、安全响应头齐备、
canonical 与 sitemap 均为 `https://blogroam.sumora.cn`、法务页邮箱为 `hello@blogroam.com`、
管理端「加载更多」进入产物。发布脚本 `SCRIPT_EXIT=0`，占位邮箱 0 处。

**补充实测（2026-11-15 晚，本机 Caddy v2.11.9 + 等价配置）**：两份 Caddyfile 经
`validate` 通过；临时反代验证 10 项——首页、`/terms/`、`/terms`、`/blogs`、
`/blogs/detail` 与动态 `/blogs/<id>` 均 200，未知路径及多段未知路径 404 且响应体是
站点 404 页，`/404.html` 直访 200，`/api/*` 上游 404 仍原样返回 JSON。

仍需真实环境（本套不能替代）：域名与证书签发、OAuth App 与 SMTP 凭据注入及真实投递、
证书到期/续期失败监控、systemd 首次安装与 timer 触发、生产数据量恢复演练、发布/回滚实跑、
P95 / 1000 源一轮 / 连续两周无 OOM 压测、106 条 UC 与上线检查单逐条留痕。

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
   新域名签发证书）。Caddyfile 不要写 `admin off`：reload 依赖默认的本机
   `127.0.0.1:2019` admin 端点。再 `sudo systemctl restart blogfeed-serve` 让新的
   TrustedOrigins 生效（生产启动会重新做配置校验）。
5. **过渡期保留旧域名 301**：主站块此时已是新域名，在 Caddyfile 另加一段
   `blogroam.sumora.cn { redir https://blogroam.com{uri} permanent }`；旧域名证书继续续期，
   直到流量切完。注意两段站点块不能同名。
6. **验证**：`curl -fsS https://blogroam.com/healthz`；`/api/v1/auth/github/start` 302 里的
   `redirect_uri` 是否为新域名；真实走一遍登录回调拿回会话 cookie。

核对残留：`grep -rn 'blogroam.sumora.cn' deploy/production/`（应只剩 §7 的说明与过渡期示例）。

## 8. 账号注销（销户）的运维闭环

服务条款与隐私政策都写了「不想用了可以联系我们注销」，**本站没有自助销户按钮**：
`F-04` 契约里没有删除账号端点，`/account` 也不放入口。这条承诺靠人工执行，
落地脚本是 `deploy/production/close-account.py`（Python 3 标准库，无需 sqlite3
CLI、无需停服；前置条件是服务器上有 `python3`，Debian / Ubuntu 默认自带）。
注意「注销账号」与「退出登录」不是一回事：后者是 `POST /api/v1/auth/logout`，
只 revoke 当前会话。

### 处理流程

1. **核对身份**：确认来信邮箱与账号登录邮箱一致。GitHub-only 账号没有邮箱时，
   请用户先在账号设置里绑定邮箱，或由维护者按 `users.id` 定位后人工核验。
2. **预演**（默认，只读、不改数据）：输出账号 id、role、status 与每张表将受影响的行数。

   ```bash
   sudo -u blogroam python3 /opt/blogroam/deploy/production/close-account.py \
     --email user@example.com
   ```

3. **执行**：核对无误后加 `--apply`。脚本先在 `data/backups/` 生成一份一致性快照
   （`sqlite3.Connection.backup()`，含 WAL 内容），再在单个 `BEGIN IMMEDIATE`
   事务里完成清理，提交后逐项复核并打印 `[OK]`；任一步失败整体回滚。

   ```bash
   sudo -u blogroam python3 /opt/blogroam/deploy/production/close-account.py \
     --email user@example.com --apply
   ```

   GitHub-only 账号用 `--user-id <users.id>`。脚本幂等：对已注销账号再执行只提示
   「此前已注销」，不重复改动、不重复生成快照。
4. **回信**：告知已注销、原邮箱 / GitHub 可重新建号、历史备份最多 7 天内过期。

`--db` 默认 `<安装根>/data/blogroam.db`，由脚本所在目录推断（生产为
`/opt/blogroam/data/blogroam.db`，本地为仓库 `data/blogroam.db`），也可用
环境变量 `BLOGROAM_DB` 覆盖。

### 脚本做了什么 / 没做什么

| 动作 | 表 | 说明 |
| --- | --- | --- |
| 删除 | `sessions` | 该账号全部会话（含 console），立即失效 |
| 删除 | `magic_links` | 该邮箱未消费的一次性凭证 |
| 删除 | `notifications` / `notification_outbox` | 站内通知，以及发信队列里 `user:<id>` / `email:<邮箱>` 的记录 |
| 置状态 | `claims` | 未终态认领置 `revoked`、覆盖 `challenge` 明文，名下博客归属回到「未认领」 |
| 清空 | `submissions.contact` | 只清表单里的联系方式，审核记录本身保留 |
| 匿名化 | `users` | `status=disabled`、`role=blogger`，清空 `github_id` / `password_hash` / `avatar_url`，昵称改「已注销用户」，邮箱改 `closed-<id>@example.invalid` |

**不是物理删 `users` 行**：当前 schema 有 5 张表外键引用 `users(id)`，且 `users`
上有 `CHECK (github_id IS NOT NULL OR email IS NOT NULL)`，两个身份都清空过不了
约束。保留一行占位既满足约束，又释放了 `email` / `github_id` 的唯一约束——用户
日后可用原身份重新建号；`Me()` 与 `issueSession()` 按 `status != active` 拒签，
账号随即不可用。

按隐私政策与 `F-13 B-13-23` 的既有口径**保留**：`submissions` 主体、`claims`
历史行、`user_blog_states`（关注 / 隐藏关系）、`blogs` 与 `articles`。这些行不含
账号身份信息。若要连关系行一起清除，需先改 `F-13` 的边界决策，别只改脚本。

### 注意

- **别直接 `DELETE FROM users`**（撞外键），也**别只把 `status` 改成 `disabled`**：
  邮箱与 GitHub ID 仍占唯一约束，用户用原身份登录会命中旧行、随后又被拒签，
  等于永久无法重新建号，而身份数据一点没删。
- 执行期间应用仍在跑，`BEGIN IMMEDIATE` 会短暂占用写锁，避开抓取整点；执行后
  无需重启服务。
- 注销 `role=admin` 的账号前，确认还有其它管理员账号（注销后用 `/login` 登录即可进
  后台——2026-11-16 起登录入口只有一个，管理员登录后服务端直接把他带回 `/admin`）。
- 快照命名 `pre-close-account-<id 前 8 位>-<UTC 时间>.db`，落在 `data/backups/`，
  与每日快照同属 7 天口径；回信里要如实说明历史快照的残留窗口。
- `/privacy` 与 `/terms` 的注销段落、登录方式描述必须与本脚本保持一致；改脚本的
  处理范围时要同步改这两页（2026-11-16 已把「没有密码 / 邮箱魔法链接」的过时
  描述改成 GitHub 授权 + 邮箱验证码 + 邮箱密码三条路）。

**实测（2026-11-16，本地库一致副本）**：预演 / 执行 / 重复执行三跑通过；6 个
账号只动目标 1 个，原邮箱占用归 0；`sessions` 3 行、`magic_links` 3 行、
`notifications` 1 行、`outbox` 5 行、`claims` 1 行、`submissions.contact` 1 行
按要求处理，10 项复核全 OK；快照可还原出注销前的账号状态；`py_compile` 通过。
