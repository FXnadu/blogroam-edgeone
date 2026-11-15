# testdata/api/v1 · 共享契约样例（T-0.2 冻结配套）

> **用途**：后端接口测试与前端 mock **同源引用**这批 JSON（《协作分工与任务切割 v0.2》第 6 节）。
> 字段以《docs/横切/X-01-API契约.md》v1.5 与对应 F-xx 为准；**改契约的顺序是 X-01 → 本目录 fixtures → 两边实现**，跳过任何一步，联调必炸。

| 文件 | 对应端点 | 响应形态出处 |
| --- | --- | --- |
| `feed.get.json` | `GET /api/v1/feed` | F-01 §4/§6 |
| `search.get.json` | `GET /api/v1/search` | F-02 §4/§6 |
| `blogs.get.json` | `GET /api/v1/blogs` | F-03 §4/§6 |
| `blog.get.json` | `GET /api/v1/blogs/{id}` | F-03 §6 |
| `blog.articles.get.json` | `GET /api/v1/blogs/{id}/articles` | F-03 §6（卡片投影复用 F-01 §4） |
| `notifications.get.json` | `GET /api/v1/notifications` | F-11 §6 |
| `auth.me.get.json` | `GET /api/v1/auth/me` | F-04 §6（401 时返回 `error.json` 形态） |
| `following.get.json` | `GET /api/v1/following` | F-13 §6.1（关注列表 + latest_article） |
| `following-articles.get.json` | `GET /api/v1/following/articles` | F-13 §6.2（卡片投影复用 F-01） |
| `blocks.get.json` | `GET /api/v1/blocks` | F-14 §6（隐藏清单；不分页） |
| `error.json` | 所有端点的错误响应体 | X-03 §1 |

## 冻结口径速记

- 时间字段：ISO 8601 带北京时间偏移（`2026-11-13T18:30:00+08:00`）；X-02 §1.2 落库为 unix 秒，转换只在输出层。
- 列表包络：`{"items": [...], "next_cursor": string|null}`（X-01 §1.1）；空列表 `items=[]`、`next_cursor=null`，不 404。
- 卡片投影（`feed` / `search` / `blog.articles` 共用同一 `items[]` 形态，含 `day_group`）。
- `day_groups`：北京时间 `YYYY-MM-DD` 字符串数组，倒序，仅本页覆盖的日期（F-01 §6）。
- 公开博客投影**不含 `feed_url`**（可缓存端点不暴露 feed 地址；博主读取自己 feed 的端点随认领/入驻功能扩展，见 F-03 §6 备注）。
- `claimed` 与博客维度 `tags[]` 都是派生值，不落库（F-03 §4）。
- 关注列表的 `latest_article` 可为 `null`（博客无可展示文章或已下架）；`follower_count` 是全局聚合值（F-13 §4）。
- 错误体统一 `{"error": {code, message, request_id, details}}`（X-03 §1）。
- 隐藏清单（`blocks.get.json`）是 X-01 §1.1 里唯一不分页的列表端点：仍返回 `next_cursor: null`，附加 `total`；按 `state_changed_at` 倒序，不返回 `state` 字段（清单本身即隐含 `blocked`）。样例复用了 `following.get.json` 的虚构 blog_id，便于前端 mock 对照。
- 样例中的 id、URL、博客名均为虚构，不含任何真实源数据。
