# deploy · 本地联调 / 历史运维交付物

> **口径声明（2026-11-15）**：本目录与 `deploy/systemd/` 的 systemd unit 均为**历史版**，
> **生产唯一口径是 [`production/README.md`](production/README.md)**，安装时只装 production 这一套。
> 三套 unit 文件名相同，EnvironmentFile / GOMEMLIMIT / backup 路径却各不相同，混装会互相覆盖。
> 下文的「生产版」「生产 Caddy」等均为当时的历史称谓，**不再作为安装依据**；本文保留的是
> 备份 / 恢复演练 / 发布回滚脚本的说明（production 流程仍复用 `release.sh` / `rollback.sh`）
> 与本地联调记录。`deploy/Caddyfile` 仅供本地联调（`auto_https off`、`:8080`、相对 root）。
> 账号注销（销户）的运维脚本在 `production/close-account.py`，说明见
> [`production/README.md` §8](production/README.md)；本目录不另放一份。

本目录是当时的运维交付物：systemd unit、备份/恢复演练脚本、发布/回滚脚本。
依赖形态：单二进制 `blogfeed`（`CGO_ENABLED=0 go build -ldflags="-s -w" -o blogfeed ./cmd/blogfeed`）
+ SQLite + Caddy 自动 HTTPS，2C2G 单机；三个进程分别是常驻的 `blogfeed serve`、
一次性的 `blogfeed crawl`（跑完退出、不注册发信 worker）、运维命令
`blogfeed <运维子命令>`（如 `backup` / `migrate`，统一入口按子命令分发、无 `admin` 前缀）。

## 文件清单

| 文件 | 用途 |
| --- | --- |
| `blogfeed-serve.service` | 常驻服务：Web API + 发信 worker + API 响应缓存 |
| `blogfeed-crawl.service` | 一次性抓取轮（由 timer 触发，不注册发信 worker） |
| `blogfeed-crawl.timer` | 每小时触发一轮 crawl |
| `backup.sh` | 每日一致性快照 + 按保留天数清理 |
| `restore-check.sh` | 恢复演练：校验指定快照 + 打印步骤与结论 |
| `release.sh` | 发布：配置自检 → 停服 → 备份 .prev → 替换 → migrate up → 启服 → 健康检查 |
| `rollback.sh` | 回滚：换回 .prev → migrate down → 启服 → 健康检查 |
| `README.md` | 本文件 |

脚本运行环境：Linux + bash + systemd + curl + coreutils（`install` / `realpath` /
`date` / `find` / `du`）；发布与回滚脚本需 root（`systemctl` 与替换 `/usr/local/bin` 下文件）。

## 1. 安装路径、用户与目录

| 项 | 值 | 说明 |
| --- | --- | --- |
| 二进制 | `/usr/local/bin/blogfeed` | 与两个 unit 的 `ExecStart` 一致；`.prev` 备份为 `/usr/local/bin/blogfeed.prev` |
| 安装/工作目录 | `/opt/blogroam` | unit 的 `WorkingDirectory`，放 `migrations/`、`web/dist/`、`data/`、本套脚本 |
| 数据库 | `/opt/blogroam/data/blogroam.db` | `DB_PATH` 默认 `data/blogroam.db`（相对工作目录解析） |
| 快照目录 | `/var/backups/blogroam` | `BACKUP_DIR` 默认值 |
| 配置文件 | `/etc/blogroam.env` | `BLOGROAM_CONFIG` 指向的 KEY=VALUE 文件 |
| 运行用户 | `blogroam:blogroam` | 两个 service 的 `User=` / `Group=`，系统账号无登录 shell |

```bash
# 系统用户（无 home、不可登录）
sudo useradd --system --no-create-home --shell /usr/sbin/nologin blogroam

# 目录布局与属主（data 与快照目录需对 blogroam 可写）
sudo mkdir -p /opt/blogroam/data /opt/blogroam/migrations /opt/blogroam/web/dist \
             /opt/blogroam/deploy /var/backups/blogroam
sudo chown -R blogroam:blogroam /opt/blogroam/data /var/backups/blogroam

# 上传后的安装动作
sudo install -m 0755 blogfeed /usr/local/bin/blogfeed
sudo cp -r migrations/* /opt/blogroam/migrations/
sudo cp -r web/dist/*   /opt/blogroam/web/dist/
sudo install -m 0755 deploy/backup.sh deploy/restore-check.sh \
                    deploy/release.sh deploy/rollback.sh /opt/blogroam/deploy/
```

## 2. 配置与密钥管理

配置优先级（由 `blogfeed` 的 `config.Load` 实现）：**环境变量 > `BLOGROAM_CONFIG`
指向的 KEY=VALUE 文件 > 默认值**。默认值：`DB_PATH=data/blogroam.db`、
`MIGRATIONS_DIR=migrations`、`HTTP_PORT=8090`；三者均为相对路径，依赖
`WorkingDirectory=/opt/blogroam`（脚本执行 admin 命令前也会 `cd` 到该目录）。

两个 service 同时设置：

- `EnvironmentFile=-/etc/blogroam.env`：systemd 把文件内 KEY=VALUE 注入为环境变量（含 secret）。
- `Environment=BLOGROAM_CONFIG=/etc/blogroam.env`：让 `config.Load` 也读取同一文件。

因此 `/etc/blogroam.env` **必须存在**（即使为空也要创建），否则 `config.Load` 读取
`BLOGROAM_CONFIG` 指向的文件会报错、服务无法启动。示例（占位值，不含真实密钥）：

```ini
# /etc/blogroam.env —— KEY=VALUE 每行一条，# 开头为注释
DB_PATH=data/blogroam.db
MIGRATIONS_DIR=migrations
APP_ENV=production
HTTP_PORT=8090
LOG_LEVEL=info
BACKUP_RETENTION_DAYS=7
OAUTH_CLIENT_ID=replace-me
OAUTH_CLIENT_SECRET=replace-me
# 邮件通道（Q-09 落地）：三者齐备即真实发信。生产缺任一拒绝启动；
# 只有 APP_ENV=development 才允许日志模式（且 outbox 记 failed，不记 sent）。
SMTP_HOST=smtp.example.com
SMTP_PORT=465
SMTP_USERNAME=replace-me
SMTP_PASSWORD=replace-me
# SMTP_FROM=replace-me        # 留空 = SMTP_USERNAME
# SMTP_FROM_NAME=博客漫游
```

```bash
sudo chown root:blogroam /etc/blogroam.env
sudo chmod 0640 /etc/blogroam.env
```

密钥管理口径：OAuth client secret、session/签名密钥、SMTP 凭据等**全部走环境变量或
`/etc/blogroam.env`，不进 Git**；不要把 env 文件放进仓库目录，也不要提交其明文。
systemd 以 root 读取 `EnvironmentFile`，`blogroam` 进程经 `BLOGROAM_CONFIG` 读同一文件，
故用 `0640 root:blogroam` 兼顾安全与可读。

## 3. systemd 安装与启用

```bash
sudo install -m 0644 deploy/blogfeed-serve.service deploy/blogfeed-crawl.service \
                    deploy/blogfeed-crawl.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now blogfeed-serve.service
sudo systemctl enable --now blogfeed-crawl.timer
```

- `blogfeed-crawl.service` 是 `Type=oneshot`，由 timer 的 `Unit=` 触发，**不要 enable**。
- 只有 `blogfeed-serve.service`（`Type=simple`）设 `Restart=on-failure`、`RestartSec=5`；
  `blogfeed-crawl.service` 是 `Type=oneshot`，**不设 Restart**，单轮失败由下一轮 timer 与
  backlog 补抓。`Type=oneshot` + `Restart=on-failure` 在 systemd < 254（Debian 12 /
  Ubuntu 22.04）上会被拒绝启动。
- 两个 service 都设：`MemoryMax=512M`、`Environment=GOMEMLIMIT=400MiB`、
  `StandardOutput/StandardError=journal`（日志交 journald）。
- 查看日志：`journalctl -u blogfeed-serve -f`、`journalctl -u blogfeed-crawl -f`。
- 与 `deploy/systemd/` 已有 unit 的关系：那套是开发期版本（`GOMEMLIMIT=448MiB`、
  `OnCalendar=hourly`、`EnvironmentFile=-/opt/blogroam/blogroam.env` 等），同名 unit
  只能安装一套；其 `blogfeed-backup.service` 调用 `blogfeed backup <目录>`（无 `admin` 前缀），
  与本目录 `backup.sh` 的签名一致；生产备份入口以本目录 `backup.sh` 为准。

## 4. Caddy 关系

生产 Caddy 负责自动 HTTPS：静态文件直发 `/opt/blogroam/web/dist`，
`/api/*` 与 `/healthz` 反代到 `127.0.0.1:HTTP_PORT`（默认 8090）。Caddy 与
`blogfeed-serve` 生命周期独立：发布时停的是 serve，Caddy 继续监听；发布/回滚脚本的
健康检查直接打后端 `127.0.0.1:8090`（可用 `HTTP_PORT` 覆盖），不依赖 Caddy 状态。

`deploy/Caddyfile` 是本地联调版（`auto_https off`、监听 `:8080`、root `../web/dist`），
生产需另配站点配置；本次交付不改动该文件。

## 5. 备份与恢复演练

规则（X-05 §4）：**每日一份、保留 `BACKUP_RETENTION_DAYS` 天（默认 7）**；用 WAL
一致性快照（`blogfeed backup` 内部 `VACUUM INTO`），**禁止直接复制 `.db` 主文件**——
WAL 下主文件不含未 checkpoint 的事务，且 serve / crawl 是两个写者，直接复制会丢数据
或读到撕裂状态。

`backup.sh`：

- `BACKUP_DIR` 默认 `/var/backups/blogroam`，`BACKUP_RETENTION_DAYS` 默认 7，均可用环境变量覆盖。
- 真实签名 `blogfeed backup <目录>`：CLI 内部 `VACUUM INTO` 生成
  `blogroam-YYYYMMDD-HHMMSS.db`（按秒命名，同一秒内重复由 CLI 拒绝、不覆盖当日快照），
  并按 `BACKUP_RETENTION_DAYS` 以文件名日期清理过期快照；脚本不自拼目标文件名、不自行清理
  （与 §8 表格及实际 `backup.sh` 一致）。
- 每日触发示例（cron；也可自建 systemd timer 调用本脚本）：

```cron
# 每日 03:10 生成一份一致性快照，错开整点抓取
10 3 * * * /opt/blogroam/deploy/backup.sh >> /var/log/blogroam-backup.log 2>&1
```

恢复演练（**上线前 + 每季度各一次**，T-5.2）：

1. `sudo bash /opt/blogroam/deploy/restore-check.sh /var/backups/blogroam/blogroam-YYYYMMDD-HHMMSS.db`
   调用 `blogfeed verify-backup <快照文件>` 校验，并打印演练步骤与结论。
2. 把快照**恢复到独立新库**，切勿覆盖生产库。
3. 校验数据完整（关键表行数与抽样内容）、约束/索引齐全（`integrity_check` /
   `foreign_key_check` / 索引清单）。
4. 校验**迁移版本一致**：对恢复库执行 `blogfeed migrate status`，确认与当前二进制 /
   schema 兼容矩阵一致（X-05 §4、§5），版本错配先补齐迁移再切换。
5. 登记演练记录：日期、快照文件、校验结论、迁移版本号。

恢复后必须重跑迁移版本校验，避免二进制与 schema 版本错配。

## 6. 发布与回滚

交叉编译并上传（构建机执行）：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o blogfeed ./cmd/blogfeed
scp blogfeed user@host:/tmp/blogfeed.new
```

产物为静态单文件；`serve` / `crawl` / `admin` 由同一二进制按子命令分发（统一入口
`./cmd/blogfeed` 现已落地，`blogfeed serve|crawl|backup|migrate …` 即真实形态）。三种构建入口
都可用：统一入口 `go build -o blogfeed ./cmd/blogfeed`（单一二进制、按子命令分发，供 unit 与
脚本使用），以及三个独立二进制 `go build ./cmd/serve`、`./cmd/crawl`、`./cmd/admin`（各自只跑
对应组合根，行为与统一入口一致）。构建入口以项目 `cmd/` 实际装配为准。

发布（X-05 §5 / T-5.3、T-5.4）：

```bash
sudo systemctl stop blogfeed-crawl.timer          # 发布窗口可暂停一轮抓取
sudo bash /opt/blogroam/deploy/release.sh /tmp/blogfeed.new
sudo systemctl start blogfeed-crawl.timer         # 恢复抓取
```

`release.sh` 会在停服务前自动执行 `deploy/production/check-config.sh`（检查
`/etc/blogroam.env`、域名一致性、占位残留、OAuth/SMTP 凭据与产物），配置不合格直接退出，
当前版本继续提供服务。可用 `CHECK_CONFIG=/path/to/check-config.sh` 覆盖脚本路径，
用 `BLOGROAM_DOMAIN=blogroam.com` 覆盖域名。

`release.sh <新二进制路径>` 内部流程：执行 `check-config.sh`（失败即退出、旧服务不动）→
停 `blogfeed-serve` → 备份当前二进制为 `/usr/local/bin/blogfeed.prev` → 替换新二进制 →
`blogfeed migrate up` → 启 `blogfeed-serve` → 校验 `/healthz` 与一次公开读 `/api/v1/feed`。
任一步失败**只打印回滚
提示，不自动回滚**。发布后确认 `crawl_runs` 无 `running` 残留（X-02 C-12），并恢复 timer。

回滚：

```bash
sudo systemctl stop blogfeed-crawl.timer
sudo bash /opt/blogroam/deploy/rollback.sh 2      # 参数即 migrate down 的目标版本
sudo systemctl start blogfeed-crawl.timer
```

`rollback.sh <迁移目标版本>` 流程：停 serve → 换回 `.prev` 二进制 →
`blogfeed migrate down <版本>` → 启 serve → 健康检查；结尾提示必要时用最近一次
快照恢复（先 `restore-check.sh` 校验）。前提：每个迁移都有配套 down 脚本；二进制与
schema 版本兼容矩阵在发布记录留痕。

## 7. 假定值登记（文档未给具体值，故采用假定值，需按实测调整）

| 项 | 采用值 | 落在何处 | 文档现状 | 调整建议 |
| --- | --- | --- | --- | --- |
| `GOMEMLIMIT` | `400MiB` | 两个 service 的 `Environment=GOMEMLIMIT=400MiB` | X-05 §2 只要求设 `GOMEMLIMIT`，**未给具体数值** | 取整略低于 `MemoryMax=512M`，让 GC 先于 cgroup OOM kill 生效；须按 2C2G 实测 RSS / GC 表现调整 |
| crawl timer 的 `OnCalendar` | `*-*-* *:00:00` | `blogfeed-crawl.timer` | X-05 §2 / 需求 4.3 只说每小时触发一次，**未给具体表达式** | 取每小时整点；须按抓取节奏与负载实测调整 |

这两处均为「文档未给具体值故采用的假定值」，上线前请实测确认。
`deploy/systemd/` 下已有 unit 分别取 `448MiB` 与 `OnCalendar=hourly`，属另一套（开发期）
取值，不要与本套混用。

## 8. 脚本依赖的 admin 子命令

`cmd/admin` 的真实调用是 `<bin> <子命令>`（usage 里的 `admin` 只是命令组名，不是 `argv[1]`）。
2026-11-14 已把四个脚本统一对齐到真实签名：

| 脚本 | 调用 |
| --- | --- |
| `backup.sh` | `blogfeed backup <目录>` |
| `restore-check.sh` | `blogfeed verify-backup <快照文件>` |
| `release.sh` | `blogfeed migrate up` |
| `rollback.sh` | `blogfeed migrate down <版本>` |

- `backup` 用 `VACUUM INTO` 生成 `blogroam-YYYYMMDD-HHMMSS.db` 并按 `BACKUP_RETENTION_DAYS` 清理；
  `verify-backup` 只读打开快照做 `integrity_check` / `foreign_key_check`、校验关键表与迁移版本，
  已由 T-5.2 恢复演练实测通过（见下节记录）。
- `migrate up` / `migrate down` / `migrate status` 已在 CLI 可用；`cmd/admin` 对
  `migrate` 子命令不会自动 `MigrateUp`，所以 down 之后不会被启动逻辑重新推上去。
- 四个脚本都默认 `cd /opt/blogroam` 后再调用（相对路径默认值依赖该工作目录），
  并遵循环境变量 > `BLOGROAM_CONFIG` 文件 > 默认值的配置优先级。
- `deploy/systemd/blogfeed-backup.service` 的 `ExecStart` 已同步去掉 `admin` 前缀；
  `deploy/` 根目录与 `deploy/systemd/` 两套编排都保留、不合并（既有约定），本次已对齐到
  同一统一入口 `/usr/local/bin/blogfeed`（见第 6 节）。

## 恢复演练记录（T-5.2 / T-5.4）

- 本地恢复演练已完成（2026-11-14），逐步命令、输出摘要、耗时与结论见 [恢复演练记录](../docs/验收/恢复演练记录.md)。
- 结论：**本地演练通过 / 生产环境演练仍待做**（上线前 + 每季度各一次，X-05 §4）。
- 脚本已对齐 `cmd/admin` 真实签名 `<bin> <子命令>`（不带 `admin` 前缀）：`backup.sh` → `backup <目录>`（VACUUM INTO，保留 7 天）；`restore-check.sh` → `verify-backup <快照文件>` 并把静止快照复制到独立恢复库再校验一次；`rollback.sh` 复用前者作回滚前置检查。
- `deploy/` 根目录与 `deploy/systemd/` 两套编排都保留、不合并，本次已统一对齐到真实可用的统一入口 `/usr/local/bin/blogfeed`（`./cmd/blogfeed` 构建，按 `serve` / `crawl` / `backup` 等子命令分发）；`deploy/systemd/blogfeed-backup.service` 的 `ExecStart` 为 `blogfeed backup data/backups`（无 `admin` 前缀）。
