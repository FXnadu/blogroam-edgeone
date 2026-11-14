# drafts/rssadapter · 第 1 周草稿（已合入主模块）

> **状态：代码已全部合入 `adapter/outbound/rss/`（对齐 A 冻结的 `core/port.FeedFetcher`），
> 本目录只保留第 1 周的 demo 证据，避免两份代码漂移。**

## 合入映射

| 草稿位置 | 主模块位置 | 备注 |
| --- | --- | --- |
| `adapter/outbound/rss/*.go` | `adapter/outbound/rss/`（同名文件） | 内部类型 `Article` 更名 `Item`；新增 `adapter.go`（`NewFetcher` 实现 `port.FeedFetcher`）；错误类型补 `Reason()` 方法供 `crawlround` 枚举化计数 |
| `cmd/rssdemo` | 已删除 | demo 由真实链路取代：`admin add-source` → `cmd/crawl` → `/api/v1/*` |
| `feeds.txt` | 保留（源清单参考） | 10 个真实源已通过 `admin add-source` 落入 dev 库 `data/blogroam.db` |
| `demo-output.json` | 保留（第 1 周验收证据） | 10/10 源、155 篇结构化文章、6×304 的原始记录 |

## 第 1 周 demo 结论（2026-11-13）

10 个真实 feed（Atom×4 / RSS×4 / JSON Feed×2）两轮抓取：
155 篇结构化文章字段零缺失；6 个源第二轮 304 跳过解析（T-2.9 完成条件）；
jvns.ca 无 `<published>` 命中 30 条时间兜底；摘要全部纯文本 ≤200 字。

## 现在怎么复跑（合并后的正式路径）

```powershell
$go = .tools\go\bin\go.exe   # 本地工具链；GOPROXY=goproxy.cn
& $go run ./cmd/admin add-source <名称> <站点URL> <feedURL>   # 加源（SSRF 预检 + C-05 查重）
& $go run ./cmd/crawl                                          # 跑一轮（worker pool + crawl_runs 留痕）
& $go run ./cmd/serve                                          # 起读 API（:8090）
```

详见主模块源码与各包 doc 注释（口径逐条回溯 F-09 / F-10 / X-01 / X-04 / X-02）。
