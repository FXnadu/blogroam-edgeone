# 博客漫游 · blogroam

> 中文名 **博客漫游**，英文标识 `BlogRoam`。代码模块名 `blogroam`、数据库文件
> `data/blogroam.db` 与抓取 UA `BlogRoamCrawler/0.1` 属于技术标识，不随中文名改动。

人工策展的博客文章聚合信息流：后台维护优质博主的 RSS，定时抓取元数据，
首页按天展示卡片，点击直达原文；博主可认领或入驻并自行维护 feed 地址。

> 四条总纲约束：① 单台 2 核 2G 稳定运行 ② 一个人能维护 ③ 试错阶段不绑定重装备
> ④ 结构支持后续用户共创（只约束代码边界，不增加运行时进程）。

## 文档地图

- 总纲（`docs/总纲/`）：[需求](docs/总纲/需求文档v0.2.md) · [技术选型](docs/总纲/技术选型v0.2.md) ·
  [项目结构设计](docs/总纲/项目结构设计v0.2.md) · [开发任务拆分](docs/总纲/开发任务拆分v0.2.md) ·
  [协作分工与排期](docs/总纲/协作分工与任务切割v0.2.md) · [进度看板](docs/总纲/开发进度计划.md)
- 详细规格：`docs/`（一个功能一份 F-xx，横切契约 X-xx，验收清单）——入口见
  [docs/README.md](docs/README.md)
- **已冻结契约**：API 契约 [X-01](docs/横切/X-01-API契约.md) v1.5（T-0.2 冻结 / F-13、F-14 增补）·
  数据模型 [X-02](docs/横切/X-02-数据模型与迁移.md) v1.3（T-0.3 冻结 / F-13、F-14 增补）·
  共享样例数据 `testdata/api/v1/`（11 份 fixtures）
- **生产部署唯一口径**：[deploy/production/README.md](deploy/production/README.md)
  （`deploy/` 根目录与 `deploy/systemd/` 的 unit 均为历史版，安装时只装 production 这一套）
- **本机 8.138.188.136 的部署口径**：[deploy/host-nginx/README.md](deploy/host-nginx/README.md)
  （该机 nginx 已独占 80/443 跑 5 个站，Caddy 换成 nginx 的覆盖层；
  含一键更新脚本、配置自检与 Windows 构建脚本）

## 快速开始

需要 Go ≥ 1.27（本机安装于 `D:\software\go`，GOPROXY 已配 goproxy.cn）。

```bash
go build ./...          # 全部包编译
go vet ./... && go test ./...
CGO_ENABLED=0 go build -ldflags="-s -w" -o blogfeed ./cmd/blogfeed   # 生产单二进制（按子命令分发）
APP_ENV=development ./blogfeed serve    # 常驻：HTTP + 发信 worker + API 响应缓存 → :8090
./blogfeed crawl                        # 跑完整一轮抓取（不注册发信 worker）
./blogfeed migrate status               # 运维：migrate / add-source / backup 等
APP_ENV=development go run ./cmd/serve  # 也可单独构建三个独立二进制（共用 internal/app 装配）
```

本地起服务必须显式带 `APP_ENV=development`（即上面 serve / go run 两行）：默认值是
`production`，会强制校验 `PUBLIC_BASE_URL` / OAuth 三项 / `COOKIE_SECURE` / SMTP，
缺任一项直接拒绝启动；`bash deploy/local-dev.sh` 已自动注入该变量。

生产 systemd unit 的 `ExecStart` 是 `blogfeed serve|crawl|backup …` 形态，**必须构建 `./cmd/blogfeed` 统一入口**；
`./cmd/serve` 产出的二进制不解析子命令，直接用于 unit 会让 crawl 跑成 serve。

第三方依赖：`go-chi/chi/v5`（inbound/http）、`modernc.org/sqlite`（outbound/sqlite，
纯 Go 无 CGO）、`mmcdole/gofeed`（outbound/rss，T-2.6 已合入）、`wneessen/go-mail`
（outbound/mail，Q-09 已落地：SMTP 凭据齐备即真实发信；生产未配置直接拒绝启动，
日志版仅在 `APP_ENV=development` 下可用且 outbox 记 failed）。

配置键与默认值见 [X-05](docs/横切/X-05-部署备份与发布.md) 第 1 节
（环境变量 > `BLOGROAM_CONFIG` 文件 > 默认值；secret 不硬编码不进 Git）。
本地联调的 Caddy 反代见 [deploy/Caddyfile](deploy/Caddyfile)。

## 目录结构（结构设计 §4）

**根目录只有三类东西，看目录名就能判断该不该进发布包。**

### 1. 项目代码——部署要用到的全部

```
cmd/            4 个 main 薄壳：serve / crawl / admin / blogfeed（统一入口，生产 unit 用）
internal/app/   ★ 唯一装配层：RunServe / RunCrawl / RunAdmin，可 import 一切
core/           核心：model / port / event / usecase/*（零框架依赖、能力包互不 import）
                usecase 含 ingest / feed / search / directory / health / claim / submission /
                account / notify / follow（F-13）/ relation（F-14）/ cocreation（空占位）
adapter/        inbound（http / cli / timer / crawlround）+ outbound（sqlite / rss / oauth / mail / memory / clock）
platform/       横切：config（X-05 键）、log（X-03 slog）、idgen（ULID）
migrations/     schema 版本化 0001~0017（0001 = X-02 冻结基线；0017 = 四条热路径索引）
web/            前端：Astro 静态外壳 + 岛屿 CSR，运行时走 /api/v1/*（不参与 Go 依赖图）
deploy/         本地联调与历史版；**生产唯一口径 deploy/production/**（见 production/README.md）
go.mod go.sum   依赖清单
```

`testdata/api/v1/` 归进这一类：它虽名为 testdata，但被 `adapter/inbound/http` 的
生产代码按路径读取，是后端接口测试与前端 mock 的**同源契约 fixtures**，不能挪走。

### 2. 测试代码——就地放着，不单独建目录

Go 的 `*_test.go` 必须和被测源码同目录同包，本仓库大量白盒测试
（`package claim` 等）直接访问未导出符号，拆出去 `go test`、覆盖率、`go vet` 全废。
所以测试文件不集中摆放，按包散在源码目录里；跑法见下节「合入前校验」。

### 3. 文档与设计资产——不参与构建，一个字节都不进发布包

```
docs/
├── 总纲/       6 份定稿总纲（需求 / 选型 / 结构 / 任务拆分 / 分工 / 进度看板）
├── 功能/       F-01~F-14 一功能一份
├── 横切/       X-01~X-06 全站契约（接口 / 数据 / 错误码 / 安全 / 部署 / 前端呈现）
├── 验收/       发布验收清单、上线检查单、恢复演练记录、v1.1 迭代清单
├── 设计/       设计语言文档 + brand/ 子目录（LOGO、三种母形矢量与字体母版）
└── _模板/      新建文档模板
```

另有**已被 `.gitignore` 挡住、只在本地磁盘上的缓存与运行数据**，不属于仓库内容，
也永远不需要部署：`.tools/`（Go 工具链与模块缓存）、`.npm-cache/`、`data/`（SQLite 库与
WAL）、`web/node_modules/`、`web/dist/`、`dist-release/`、`drafts/`、`debug.log`、
`.env.local`、IDE 本地产物 `.trae/` `.workbuddy/` `.screenshots/` `tmp_verifydb/`。

### 部署到底带哪些文件

不用手工挑——跑 `bash deploy/production/build-release.sh`，它产出的 `dist-release/`
就是完整发布包，脚本末尾会自检产物完整性（缺 `blogfeed` 或 `web/index.html` 直接失败退出）。

```
dist-release/
├── blogfeed              CGO_ENABLED=0 单二进制（cmd/blogfeed，按子命令分发）
├── web/                  Astro 构建产物（17 页静态站 + 岛屿 JS）
├── migrations/           0001~0017 up/down
├── deploy/production/    Caddyfile、systemd unit、check-config.sh、运维 py 脚本
└── deploy/*.sh           release.sh / rollback.sh / backup.sh / restore-check.sh
```

服务器侧再单独准备 `.env`（键名见 `deploy/production/env.example`，值不进 Git）。
安装与首次上线步骤见 [deploy/production/README.md](deploy/production/README.md)。

依赖铁律：`core/**` 只 import 标准库与 core 内部；`core/usecase/*` 各能力包互不 import；
adapter 可 import core/platform；装配只在 `internal/app`，`cmd/**` 只做分发。机器校验见下。

## 合入前校验（每个 PR 必过，协作分工 §6）

```bash
go vet ./... && go test ./...
go list -deps ./core/... | grep -E 'chi|modernc|gofeed|wneessen|adapter/|platform/'   # 应无输出
go list -deps ./core/model | grep usecase                                             # 应无输出
for p in $(go list ./core/usecase/...); do \
  go list -deps "$p" | grep 'blogroam/core/usecase/' | grep -v "^$p$"; \
done                                                                                  # 应无输出
```

前三行是原有校验（`go vet/test`、core 零框架 / 零 adapter、公共模型不反向依赖能力包），
第 4 行新增 **各能力包互不 import（铁律 3）**：此前 `claim` / `submission` 曾为复用
`notify.UserRecipient` 横向 import `notify`，因校验缺失长期未被发现；现该 helper 已上移
`core/model`（`model.UserRecipient`），这条命令把它固化成机器校验，防止回潮。

单 PR ≤ 400 行；契约 / schema 变更先改 X-01 / X-02 → 再改 `testdata/api/v1/` →
最后改实现。`core/port` 只有后端主程 A 可改。

## 任务状态（2026-11-14 历史快照，后端主程 A）

| 任务 | 状态 |
| --- | --- |
| T-0.2 API 契约冻结 | ✅ X-01 v1.2 + `testdata/api/v1/`（10 份共享 fixtures，含 F-13 关注 2 份） |
| T-0.3 schema 冻结 | ✅ X-02 v1.2 + `migrations/0001_init.{up,down}.sql`（0001 为冻结基线；0005 为 F-13 关注表） |
| T-1.1 目录骨架 | ✅ 三入口可运行、依赖校验零命中 |
| T-1.2 port + 用例 + 单测 | ✅ ingest / feed 只依赖 port；fake 单测（无库无网络）全绿 |
| T-1.3 组合根装配 | ✅ serve / crawl 手写装配 + 事件订阅一行注册；crawl 无发信 worker |
| T-1.4 sqlite 数据访问层 | ✅ 读写池分离（写 1 / 读 4）、PRAGMA 走 DSN（per-connection 实测生效） |
| T-1.5 迁移与种子 | ✅ 版本化执行器（幂等 / 可回滚 / 并发安全）+ 0002 种子源；`admin migrate` |
| T-1.6 最小 inbound | ✅ chi 路由、`/healthz` 200、`/api/v1/*` 契约占位（E-90-01 + task 提示） |
| T-2.1 GitHub OAuth | ✅ state + PKCE、固定 redirect_uri、5s 熔断、token 不入日志；凭据未配置时 503 `E-04-04` |
| T-2.2 邮箱魔法链接 | ✅ 一次性 token 只存哈希、15m TTL、用后即焚、防枚举、outbox 发信；日志脱敏 |
| T-2.3 session 与 role | ✅ sessions 只存哈希、30 天、HttpOnly/Secure/SameSite=Lax、注销只 revoke 当前会话、`Principal` 注入 context |
| T-2.4 通知基础设施 | ✅ outbox 幂等入队（C-13）+ serve 后台发信 worker（重试/退避/留痕/清理）；邮件通道 `SmtpNotifier`（SMTP，wneessen/go-mail，Q-09 已落地，`user:<id>` 经 `EmailOf` 解析）+ 未配凭据回落 `LogNotifier`；crawl 不注册 |
| T-2.5 crawl 轮执行器 | ✅ worker pool（20/10s/重试1/25m deadline）+ backlog + crawl_runs + 防重入（C-12） |
| T-2.6 / T-2.7 / T-2.9 / T-2.10 rss 适配器 | ✅ gofeed universal、时间兜底、HTTP 策略、SSRF 白名单 |
| T-2.8 幂等入库 | ✅ GUID 优先 + 规范化 URL 回退（C-06，ON CONFLICT DO NOTHING） |
| T-2.11 防重入 | ✅ crawl_runs 未完成轮次检查（E-09-01） |
| T-2.12 / T-2.13 健康状态机 / 自动发现 | ✅ 连续失败 5 次转 abnormal / 恢复 / 通知入队；同站 `<link rel=alternate>` + 常见路径重新发现，共用唯一外呼 Client |
| T-2.14 systemd unit | ✅ `deploy/systemd/`（两个 unit 均 MemoryMax=512M + GOMEMLIMIT；生产安装待 T-5.3） |
| T-3.1 / T-3.3 / T-3.4 读 API | ✅ feed / search / blogs* 全部 200，fixture 对齐 X-01 |
| T-3.3 剩余 限流 + CSRF | ✅ 四档限流 + 单 IP 总量闸（严格 10 / 搜索 60 / 中等 120 / 宽松 1200 每分钟；另单 IP 跨端点 12000/分；429 + `Retry-After`）+ 写操作同源校验（403 `E-90-04`） |
| T-3.5 前端 | ✅ Astro 外壳 + 岛屿 CSR；`api.ts` 已接真实 `/api/v1/*`（mock 需 PUBLIC_USE_MOCK=1 显式开启） |
| T-3.6 API 响应缓存 | ✅ LRU（2000 条 / 32MB）+ 45s TTL；`X-Cache: hit/miss`；四态日志 `cache=hit\|miss\|expired\|invalidated`（F-12 §9）；serve 轮询 crawl_runs 失效 |
| T-4.x 认领与入驻 | ✅ 入驻三项自动检查 / 审核流（通过即认领）/ `SingleOwnerPolicy` / 服务端验证码判定 / 定期复查解除 / feed 自改 / 通知入队 / 博主面板改资料 |
| T-5.1 管理员后台 | ✅ `/admin/*` 全组 `role=admin` 鉴权、统计四口径、审核队列、异常源处理；前端 `/admin` 已对齐真实接口（**2026-11-15 补注**：鉴权升级为 `role=admin && scope=console` 双校验，前台零后台入口。**2026-11-16 订正**：登录入口收敛为唯一 `/login`，原 `/admin/login` 已删除、不保留跳转别名；管理员登录后由服务端按角色签发 `scope=console` 会话直接落 `/admin`，双校验一字未改；见 `docs/横切/X-01 §2` / `X-04 S-11`） |
| T-5.2 备份 | ✅ `admin backup`（VACUUM INTO）+ 每日 timer + 保留 7 天；**本地恢复演练已完成并留痕**（`docs/验收/恢复演练记录.md`），生产环境演练待做 |
| T-5.5 运维 CLI | ✅ migrate / add-source / backup / verify-backup / verify-source / retry / list-abnormal / edit / set-role 九个子命令 |
| T-7.1 关注后端 | ✅ `follows` 表（0005）+ `follow` 用例 / 仓储 + 5 个 `/api/v1/following*` 端点（幂等、上限、下架边界、用户隔离）；`FOLLOW_MAX_COUNT` |
| T-7.2 关注前端 | ✅ `/following` 页（关注列表 + 按时间更新流 + 取关）、博客详情关注按钮、导航入口、mock / fixtures |
| T-7.3 关注验收 | ✅ UC-13-01~12 已登记；后端单测 / 仓储测试 / HTTP 测试 / 前端构建全绿 |

**尚未开始**：T-5.4（发布回滚预发演练）、T-6.x（发布验收 / 上线 / 运营看板）。
**仍需外部环境**：T-5.2 剩余（生产恢复演练）、T-5.3 剩余（生产安装 / HTTPS）、GitHub OAuth App 凭据、SMTP 凭据与发信域名 SPF/DKIM（Q-09 代码已落地）、部署二进制形态定夺、106 条 UC 发布验收（原 94 条 + F-13 关注 12 条）——详见《开发进度计划.md》「待确认例外」。

> **口径校正（2026-11-15）**：上表是 2026-11-14 的历史快照，版本号与计数已落后于实现：
> X-01 现为 **v1.5**、X-02 现为 **v1.3**（F-13 / F-14 增补），共享 fixtures **11 份**，
> 迁移已到 **0006**（`migrate status` 版本 6），前端构建 **17 页**（含 `/following` / `/blocks`；2026-11-16 `/ops` 并入 `/admin` 后为 18 页，含跳转别名）。
> 后续进展以《开发进度计划.md》与 `docs/README.md` 为准；上表不回改，保留当日验收留痕。

**验收记录（2026-11-14）**：`go build / vet / test ./...` 全绿；`go list -deps ./core/...`
不含 chi / modernc / gofeed / adapter / platform；`CGO_ENABLED=0` 出单文件；
serve 端到端冒烟：`/healthz` 200、`/api/v1/feed` 二次请求 `X-Cache: hit`、
mailworker 启动日志就位；魔法链接「申请 → 点链接 → `/auth/me` 200 → 注销 401 → 重放 `E-04-08`」跑通；
跨站写请求 403 `E-90-04`、搜索第 4 次请求 429；`admin backup` 快照生成成功；
`admin` 八个子命令可运行、`migrate status` 版本 5；前端 `npm run build` 16 页（含 `/following`）通过。
