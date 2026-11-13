# blogroam · 博客发现站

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
- **已冻结契约**：API 契约 [X-01](docs/横切/X-01-API契约.md) v1.0（T-0.2）·
  数据模型 [X-02](docs/横切/X-02-数据模型与迁移.md) v1.0（T-0.3）·
  共享样例数据 `testdata/api/v1/`

## 快速开始

需要 Go ≥ 1.27（本机安装于 `D:\software\go`，GOPROXY 已配 goproxy.cn）。

```bash
go build ./...          # 全部包编译
go vet ./... && go test ./...
CGO_ENABLED=0 go build -ldflags="-s -w" -o blogfeed ./cmd/serve   # 单二进制
go run ./cmd/serve      # 组合根 A：自动迁移 → /healthz + /api/v1/*（501 占位）→ :8090
go run ./cmd/crawl      # 组合根 B：同一装配，不注册发信 worker（rss 适配器 T-2.6 合入前为骨架）
go run ./cmd/admin migrate status   # 运维 CLI（migrate up/down/status 已可用）
```

第三方依赖：`go-chi/chi/v5`（随 T-1.6 引入，inbound/http）、`modernc.org/sqlite`
（随 T-1.4 引入，outbound/sqlite，纯 Go 无 CGO）；`gofeed` / `go-mail` 分别随
T-2.6 / T-2.4 引入。

配置键与默认值见 [X-05](docs/横切/X-05-部署备份与发布.md) 第 1 节
（环境变量 > `BLOGROAM_CONFIG` 文件 > 默认值；secret 不硬编码不进 Git）。
本地联调的 Caddy 反代见 [deploy/Caddyfile](deploy/Caddyfile)。

## 目录结构（结构设计 §4）

```
cmd/            组合根（唯一装配点）：serve / crawl 两个，admin 复用装配
core/           核心：model / port / event / usecase/*（零框架依赖）
adapter/        inbound（http / cli / timer）+ outbound（sqlite / rss / oauth / mail / memory / clock）
platform/       横切：config（X-05 键）、log（X-03 slog）
migrations/     schema 版本化（0001 = X-02 v1.0 冻结基线，含 up/down）
testdata/api/   共享契约样例（后端接口测试与前端 mock 同源）
web/            前端：Astro 静态外壳 + 岛屿 CSR（前端 C 负责，不参与 Go 依赖图）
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

## 任务状态（2026-11-13，后端主程 A）

| 任务 | 状态 |
| --- | --- |
| T-0.2 API 契约冻结 | ✅ X-01 v1.0 + `testdata/api/v1/`（8 份共享 fixtures） |
| T-0.3 schema 冻结 | ✅ X-02 v1.0 + `migrations/0001_init.{up,down}.sql`（sqlite3 校验通过） |
| T-1.1 目录骨架 | ✅ 三入口可运行、依赖校验零命中 |
| T-1.2 port + 用例 + 单测 | ✅ ingest / feed 只依赖 port；fake 单测（无库无网络）全绿 |
| T-1.3 组合根装配 | ✅ serve / crawl 手写装配 + 事件订阅一行注册；crawl 无发信 worker |
| T-1.4 sqlite 数据访问层 | ✅ 读写池分离（写 1 / 读 4）、PRAGMA 走 DSN（per-connection 实测生效） |
| T-1.5 迁移与种子 | ✅ 版本化执行器（幂等 / 可回滚 / 并发安全）+ 0002 种子源；`admin migrate` |
| T-1.6 最小 inbound | ✅ chi 路由、`/healthz` 200、`/api/v1/*` 501 占位（E-90-01 + task 提示） |

**验收记录**：`go build / vet / test ./...` 全绿；`go list -deps ./core/...` 不含
chi / modernc / adapter / platform；`CGO_ENABLED=0` 出单文件（serve 10.8MB）；
serve 启动自动迁移 `[1 2]` 并过读路径自检；`/api/v1/feed` 返回 501 + E-90-01。
crawl 侧 rss 适配器（T-2.6，B）合入前不跑轮——装配已就绪，合入后一行换 fetcher。
