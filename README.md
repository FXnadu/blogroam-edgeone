# 博客漫游 · blogroam

> 中文名 **博客漫游**，英文标识 `BlogRoam`。代码模块名 `blogroam`、数据库文件
> `data/blogroam.db` 与抓取 UA `BlogRoamCrawler/0.1` 属于技术标识，不随中文名改动。

人工策展的博客文章聚合信息流：后台维护优质博主的 RSS，定时抓取元数据，
首页按天展示卡片，点击直达原文；博主可认领或入驻并自行维护 feed 地址。

> 四条总纲约束：① 单台 2 核 2G 稳定运行 ② 一个人能维护 ③ 试错阶段不绑定重装备
> ④ 结构支持后续用户共创（只约束代码边界，不增加运行时进程）。

## 文档地图

- 总纲（根目录）：[需求](需求文档v0.2.md) · [技术选型](技术选型v0.2.md) ·
  [项目结构设计](项目结构设计v0.2.md) · [开发任务拆分](开发任务拆分v0.2.md) ·
  [协作分工与排期](协作分工与任务切割v0.2.md)
- 详细规格：`docs/`（一个功能一份 F-xx，横切契约 X-xx，验收清单）——入口见
  [docs/README.md](docs/README.md)
- **已冻结契约**：API 契约 [X-01](docs/横切/X-01-API契约.md) v1.2（T-0.2 冻结 / F-13 增补）·
  数据模型 [X-02](docs/横切/X-02-数据模型与迁移.md) v1.2（T-0.3 冻结 / F-13 增补）·
  共享样例数据 `testdata/api/v1/`

## 快速开始

需要 Go ≥ 1.27（本机安装于 `D:\software\go`，GOPROXY 已配 goproxy.cn）。

```bash
go build ./...          # 全部包编译
go vet ./... && go test ./...
CGO_ENABLED=0 go build -ldflags="-s -w" -o blogfeed ./cmd/serve   # 单二进制
go run ./cmd/serve      # 组合根 A：HTTP + 后台发信 worker（T-2.4）+ API 响应缓存（T-3.6）→ :8090
go run ./cmd/crawl      # 组合根 B：同一装配，不注册发信 worker；跑完整一轮抓取
go run ./cmd/admin migrate status   # 运维 CLI（migrate / add-source / backup 已可用）
go run ./cmd/admin backup           # WAL 一致性快照（VACUUM INTO；保留 7 天，X-05 §4）
```

第三方依赖：`go-chi/chi/v5`（inbound/http）、`modernc.org/sqlite`（outbound/sqlite，
纯 Go 无 CGO）、`mmcdole/gofeed`（outbound/rss，T-2.6 已合入）、`wneessen/go-mail`
（outbound/mail，Q-09 已落地：SMTP 凭据齐备即真实发信，未配置回落 `LogNotifier` 日志版，
端口与 worker 不动）。

配置键与默认值见 [X-05](docs/横切/X-05-部署备份与发布.md) 第 1 节
（环境变量 > `BLOGROAM_CONFIG` 文件 > 默认值；secret 不硬编码不进 Git）。
本地联调的 Caddy 反代见 [deploy/Caddyfile](deploy/Caddyfile)。

## 目录结构（结构设计 §4）

```
cmd/            组合根（唯一装配点）：serve / crawl 两个，admin 复用装配
core/           核心：model / port / event / usecase/*（零框架依赖）
adapter/        inbound（http / cli / timer / crawlround）+ outbound（sqlite / rss / oauth / mail / memory / clock）
platform/       横切：config（X-05 键）、log（X-03 slog）、idgen（ULID）
migrations/     schema 版本化（0001 = X-02 v1.0 冻结基线，含 up/down）
testdata/api/   共享契约样例（后端接口测试与前端 mock 同源）
web/            前端：Astro 静态外壳 + 岛屿 CSR，运行时走 /api/v1/*（不参与 Go 依赖图）
deploy/         Caddyfile + systemd unit（serve / crawl.timer / backup.timer，X-05 §2）
```

依赖铁律：`core/**` 只 import 标准库与 core 内部；adapter 可 import core/platform；
只有 `cmd/**` 知道全部具体实现。机器校验见下。

## 合入前校验（每个 PR 必过，协作分工 §6）

```bash
go vet ./... && go test ./...
go list -deps ./core/... | grep -E 'chi|modernc|gofeed|wneessen|adapter/|platform/'   # 应无输出
go list -deps ./core/model | grep usecase                                             # 应无输出
```

单 PR ≤ 400 行；契约 / schema 变更先改 X-01 / X-02 → 再改 `testdata/api/v1/` →
最后改实现。`core/port` 只有后端主程 A 可改。

## 任务状态（2026-11-14，后端主程 A）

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
| T-3.3 剩余 限流 + CSRF | ✅ 三档限流（10/60/300 每分钟，429 + `Retry-After`）+ 写操作同源校验（403 `E-90-04`） |
| T-3.5 前端 | ✅ Astro 外壳 + 岛屿 CSR；`api.ts` 已接真实 `/api/v1/*`（mock 需 PUBLIC_USE_MOCK=1 显式开启） |
| T-3.6 API 响应缓存 | ✅ LRU（2000 条 / 32MB）+ 45s TTL；`X-Cache: hit/miss`；四态日志 `cache=hit\|miss\|expired\|invalidated`（F-12 §9）；serve 轮询 crawl_runs 失效 |
| T-4.x 认领与入驻 | ✅ 入驻三项自动检查 / 审核流（通过即认领）/ `SingleOwnerPolicy` / 服务端验证码判定 / 定期复查解除 / feed 自改 / 通知入队 / 博主面板改资料 |
| T-5.1 管理员后台 | ✅ `/admin/*` 全组 `role=admin` 鉴权、统计四口径、审核队列、异常源处理；前端 `/admin` 已对齐真实接口 |
| T-5.2 备份 | ✅ `admin backup`（VACUUM INTO）+ 每日 timer + 保留 7 天；**本地恢复演练已完成并留痕**（`docs/验收/恢复演练记录.md`），生产环境演练待做 |
| T-5.5 运维 CLI | ✅ migrate / add-source / backup / verify-backup / verify-source / retry / list-abnormal / edit / set-role 九个子命令 |
| T-7.1 关注后端 | ✅ `follows` 表（0005）+ `follow` 用例 / 仓储 + 5 个 `/api/v1/following*` 端点（幂等、上限、下架边界、用户隔离）；`FOLLOW_MAX_COUNT` |
| T-7.2 关注前端 | ✅ `/following` 页（关注列表 + 按时间更新流 + 取关）、博客详情关注按钮、导航入口、mock / fixtures |
| T-7.3 关注验收 | ✅ UC-13-01~12 已登记；后端单测 / 仓储测试 / HTTP 测试 / 前端构建全绿 |

**尚未开始**：T-5.4（发布回滚预发演练）、T-6.x（发布验收 / 上线 / 运营看板）。
**仍需外部环境**：T-5.2 剩余（生产恢复演练）、T-5.3 剩余（生产安装 / HTTPS）、GitHub OAuth App 凭据、SMTP 凭据与发信域名 SPF/DKIM（Q-09 代码已落地）、部署二进制形态定夺、106 条 UC 发布验收（原 94 条 + F-13 关注 12 条）——详见《开发进度计划.md》「待确认例外」。

**验收记录（2026-11-14）**：`go build / vet / test ./...` 全绿；`go list -deps ./core/...`
不含 chi / modernc / gofeed / adapter / platform；`CGO_ENABLED=0` 出单文件；
serve 端到端冒烟：`/healthz` 200、`/api/v1/feed` 二次请求 `X-Cache: hit`、
mailworker 启动日志就位；魔法链接「申请 → 点链接 → `/auth/me` 200 → 注销 401 → 重放 `E-04-08`」跑通；
跨站写请求 403 `E-90-04`、搜索第 4 次请求 429；`admin backup` 快照生成成功；
`admin` 八个子命令可运行、`migrate status` 版本 5；前端 `npm run build` 16 页（含 `/following`）通过。
