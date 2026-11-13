# drafts/rssadapter · 抓取外呼 adapter 草稿（后端 B · 第 1 周）

> 交付物：**T-2.6 解析、T-2.9 HTTP 策略、T-2.10 SSRF** 的独立 adapter 草稿，
> 不依赖 `core/port`（A 在 T-1.2 冻结 port 前先落地行为）。
> 验收物：`demo-output.json` —— **10 个真实 feed 解析出 155 篇结构化文章**，
> 其中 6 个源第二轮命中 304。
> 依据：《需求文档 v0.2》4.2/4.3；《技术选型 v0.2》2.2/2.4；F-09/F-10；X-04 S-01。

## 1. demo 结果（2026-11-13 实跑）

| 指标 | 值 |
| --- | --- |
| 源 | 10/10 成功（Atom ×4、RSS ×4、JSON Feed ×2） |
| 结构化文章 | 155 篇，字段零缺失（title/url/normalized_url/published_at 必有） |
| 丢弃条目 | 0 |
| 摘要 | 全部纯文本、≤200 字（F-1.2） |
| 时间兜底 | 30 条（jvns.ca 的 Atom 无 `<published>`，`fallback_updated` 命中，E-10-04 真实案例） |
| 第二轮 304 | 6 个源（ruanyifeng / hnrss / github.blog / jvns / rust-lang / inessential）→ 跳过解析（E-09-09） |
| 重定向 | 美团 `/feed/` → `/rss.xml`（1 跳，逐跳过 SSRF 白名单） |
| robots | 10 个源的 robots.txt 全部放行；缓存每源一份（sspai 的 Disallow 规则被正确跳过 `/feed`） |

复跑：

```powershell
# 本仓库未装系统 Go：工具链在 .tools/（Node 下载的 zip，已 .gitignore）
$go = 'D:\junyudeng\blogRoam\.tools\go\bin\go.exe'
$env:GOPROXY='https://goproxy.cn,direct'; $env:GOTOOLCHAIN='local'; $env:CGO_ENABLED='0'
$env:GOCACHE='D:\junyudeng\blogRoam\.tools\gocache'; $env:GOMODCACHE='D:\junyudeng\blogRoam\.tools\gomodcache'
$env:GOPATH='D:\junyudeng\blogRoam\.tools\gopath'
cd drafts/rssadapter
& $go test ./...                                    # 离线单测（不发网络）
& $go run ./cmd/rssdemo -timeout 60s -out demo-output.json
# 生产口径单源超时是 10s（需求 4.3）；60s 只为在跨境网络跑完演示。
# 本机坑：go run 在此沙箱下退出码恒为 1（连空程序也是），判定成败请看
# stdout 汇总或退出码用编译产物（go build 后运行 exe，语义正常）。
```

## 2. 目录与合并路径

```
drafts/rssadapter/
├── go.mod / go.sum        # 独立模块（暂名 blogroam；合并时以 A 的根模块名为准全局替换）
├── feeds.txt              # 10 个真实源
├── demo-output.json       # 交付证据（结构化文章 JSON）
├── adapter/outbound/rss/  # ★ 将来整体拷到 <仓库根>/adapter/outbound/rss/
│   ├── doc.go  ssrf.go  client.go  robots.go  parse.go  text.go  urlnorm.go  timefallback.go
│   ├── *_test.go ×7      # 全部离线（httptest + fixture，不发网络，结构 §10.2 口径）
│   └── testdata/         # RSS/Atom/JSON/破损/空 五个 fixture
└── cmd/rssdemo/main.go    # demo 入口（只演示用，不合并进根模块）
```

- `core/**` 一行未写、零 import（本包只依赖标准库 + gofeed + errgroup）。
- 合并时需要 A 做的三件事：① 定根模块名后替换 import 前缀；② 把 `Article`/`FetchResult`
  对齐到 `core/model` 与 `core/port` 的冻结签名（字段名已按 X-02 §1.1 列命名，映射成本最低）；
  ③ 在组合根把 `rss.NewClient` 注入 fetcher 位置（F-06/F-07 的同步外呼复用同一实例，F-09 §6）。

## 3. 行为 ↔ 文档口径对照

| 行为 | 出处 |
| --- | --- |
| 三种格式统一解析，universal parser + KeepOriginalFeed | 选型 2.2、F-10 §1 |
| 字段映射（guid/url/title/author/published/summary/tags 逐列） | F-10 §4 映射表 |
| Atom `<content>` 仅 type=text 作摘要；JSON 取 summary/content_text；content_html 一律不取 | F-10 §4 + 需求 4.5（不缓存正文） |
| 摘要 HTML→纯文本、实体解码、按字截断 200 | F-1.2 / E-10-05（SUMMARY_MAX_CHARS） |
| tag 原样、条目内去重、不归一（大小写不同视为不同） | F-2.5 / E-10-09 / UC-10-06 |
| 发布时间兜底：published→updated→first_seen；未来时间（24h 容忍）→ first_seen；每条带原因枚举 | F-10 §4、T-2.7、X-05 TIME_FUTURE_TOLERANCE |
| 条目 URL 缺失/非法/内网字面量 → 丢弃该条 | E-10-03 |
| 0 篇有效条目 → 返回失败（空 feed 不算健康） | E-10-13 |
| normalized_url：去追踪参数、scheme/host 小写、去默认端口/fragment、参数排序；展示 URL 原样 | F-10 §4、E-10-12、X-02 C-06 |
| ETag/If-Modified-Since + 304 → 跳过解析不计失败 | T-2.9、F-09 B-09-02 / E-09-09 |
| 手动 gzip（可分别限制网络字节与解压字节） | E-09-07 |
| 明确 UA；robots.txt 每源缓存、最长匹配、空 Disallow=放行 | X-04 S-01 |
| 响应体双上限（默认 5MiB/8MiB）、重定向上限 5、单源超时 10s | X-04 S-01 / S-09、需求 4.3 |
| SSRF 三层校验：URL 层（协议/端口/userinfo/DNS 全记录）→ 重定向逐跳 → 拨号期按已校验 IP 连接（防 rebinding）；拒环回/私网/链路本地/CGNAT/云元数据/特殊段 | X-04 S-01、T-2.10、E-09-06 |
| 失败原因全部枚举化（`Reason(err)`），供 crawl_runs.error_summary 计数 | F-09 §4 |
| 代理强制关闭（Proxy=nil）：代理拨号会绕过拨号期校验 | X-04 S-01 的推论 |
| 日志 slog 字段：ts/level/msg/run_id/component/feature/source_id/duration_ms | X-03 §3 |

## 4. 实现取舍与已知限制（合并时请 A 复核）

1. **robots 子集**：只实现 User-agent 分组 + Allow/Disallow 前缀最长匹配（同长 Allow 优先）
   + UA 产品 token 前缀匹配；不支持 `*`/`$` 通配与 Crawl-delay。robots.txt 获取失败
   （网络错误/5xx）按放行 + warn 处理 —— robots 是礼貌约束，安全边界在 SSRF；
   404/410/4xx 按 REP 放行。
2. **条目 URL 的内网检查只查 IP 字面量**（E-10-03）：逐条 DNS 解析的代价在
   1000 源 × 数十条目下不可接受；域名型条目 URL 本站从不抓取（无正文页）。
3. **Content-Length 预检**：超限直接拒绝不下载（截断的 XML 必然解析失败，E-09-07 选「拒绝」）。
4. **只手动处理 gzip/identity**：出现 br/deflate 返回 unsupported_encoding 计失败
   （我们不请求 br，服务器强发视为故障）。
5. **时间兜底在 adapter 层**（草稿决定）：正式架构里「first_seen」语义来自 clock 端口，
   合并时可整体上移到 `usecase/ingest`，规则函数 `ResolvePublished` 可原样搬走。
6. **追踪参数名单是草稿常量**（utm_* + fbclid/gclid/msclkid/spm/scm）：越短越保守，
   最终名单需产品拍板（见第 5 节）。
7. gofeed v1.5.0 开了 `DisableContentImageScan`（不消费条目图片，省每条一次 HTML 解析）。

## 5. 发现的缺口（阻塞 T-2.9 验收，需 A 处理）

1. **X-02 `blogs` 表缺验证器列**：T-2.9 完成条件「未更新源返回 304 时不重复解析入库」
   需要跨轮持久化 ETag/Last-Modified，而 `crawl` 是一次性进程（选型 2.4），内存态存不住。
   X-02 v1.0 冻结的 blogs 列清单里没有 `etag`/`last_modified`（demo 里只能在进程内暂存）。
   → 建议 X-02 §1.1 `blogs` 增补 `etag TEXT NULL`、`last_modified TEXT NULL` 两个可空列
   （走「先改文档 → 迁移 → 实现」流程）。
2. **X-05 §1.2 待登记键**（本草稿引入的参数，按 docs/README 规则 1 应登记）：
   `CRAWL_UA`、`MAX_BODY_BYTES`（5MiB）、`MAX_DECOMPRESSED_BYTES`（8MiB）、
   `REDIRECT_MAX`（5）、`ROBOTS_CACHE_TTL`（1h）。本草稿未动任何 docs 文件，留给 A 定稿。
3. **追踪参数名单**（见 4.6）需产品拍板后写进 F-10。

## 6. 单测 ↔ 验收用例对照（全部离线）

| 测试 | 覆盖 |
| --- | --- |
| `parse_test.go` | UC-10-01（三格式映射）、UC-10-03（时间兜底）、UC-10-04（摘要纯文本+截断）、UC-10-05（全文型 feed 不取正文）、UC-10-06（tag 原样去重）、UC-10-08（展示 URL 原样）、E-10-01/02/03/13 |
| `ssrf_test.go` | T-2.10：环回/私网/链路本地/CGNAT/元数据/端口/协议/userinfo/主机名黑名单；DNS 混合记录（rebinding）；拨号期校验 |
| `client_test.go` | T-2.9：200→304（UC-09-05）、gzip、双上限（含 gzip 炸弹）、重定向上限与逐跳拦截（重定向到 169.254.169.254 被拒）、robots 禁止、超时、4xx 分类、生产口径下环回被拒 |
| `robots_test.go` | 分组解析、最长匹配、空 Disallow=放行、同长 Allow 优先、无条目=放行 |
| `text/urlnorm/timefallback_test.go` | E-10-05、F-1.2 截断、normalized_url 全规则、E-10-04 兜底四分支 |

## 7. 交付物清单

- `adapter/outbound/rss/`：8 个源文件 + 7 个测试文件 + 5 个 fixture（≈1300 行）
- `cmd/rssdemo/main.go` + `feeds.txt`：可复跑 demo
- `demo-output.json`：10 源 155 篇结构化文章 + 两轮抓取记录
- 本 README：合并路径、口径对照、缺口清单
