# X-01 API 契约 v1.5

> **定位**：所有 `/api/v1/*` 端点的**唯一总表**与通用约定。各 F-xx 只描述自己端点的业务语义，字段命名、分页、错误体、限流一律以本文为准。
> **上游依据**：《需求文档 v0.2》F-1–F-8、4.2；《技术选型 v0.2》2.1 / 2.6；《项目结构设计 v0.2》4（`adapter/inbound/http`）
> **变更影响**：全部 F-xx、X-03、X-04、验收清单
> **状态**：**v1.0 已冻结（T-0.2，2026-11-13）**；**v1.1（2026-11-14）** 按用户裁决增补 F-04 v0.2「登录态手动绑定」的两个入口与 `/auth/me` 身份标记，其余契约不变；**v1.2（2026-11-14）** 按用户增补新增 F-13 关注端点（全部需登录、不进缓存），并明确 `FOLLOW_MAX_COUNT` 上限口径；**v1.3（2026-11-14）** 按用户裁决增补 F-04 v0.4「邮箱验证码登录」端点 `POST /auth/magic-link/verify-code`；**v1.4（2026-11-14）** 按用户裁决收敛登录方式：**邮箱登录只保留验证码**，登录邮件不再含链接，`GET /auth/magic-link/verify` 仅作为绑定回调保留。前后端并行开发以本版为准；共享样例数据见 `testdata/api/v1/`（后端接口测试与前端 mock 同源，字段不一致两边都算缺陷）。｜ **v1.5（2026-11-15）** 按用户 11-14 裁决成套落地 F-14 隐藏博客：新增 3 个 `/api/v1/blocks*` 端点（全部需登录、用户态不进缓存），§1.1 列表包络纳入 `/blocks`，§3 登记 `BLOCK_MAX_COUNT`；**`/api/v1/feed` 与 `/following*` 对外契约一字不改**，折叠只发生在前端呈现层。

---

## 1. 通用约定

| 项 | 约定 |
| --- | --- |
| Base path | `/api/v1`；Caddy 反代到 `localhost`（端口见 X-05） |
| 渲染 | Astro 静态外壳 + 岛屿 CSR，数据运行时 fetch；**Go 不做服务端 HTML 渲染**（选型 2.6） |
| 认证 | Cookie session（`HttpOnly`/`Secure`/`SameSite`，X-04）；`GET /auth/me` 返回当前身份 |
| 字段命名 | `snake_case`；时间统一 ISO 8601 + 北京时间偏移（X-02） |
| 分页 | **cursor 不透明**，客户端不解析；复合键 `(published_at, id)`；`limit` 默认值见《需求文档 v0.2》F-1.4，上限见本文第 3 节 |
| 幂等 | 所有 `GET` 幂等；写操作在各自 F-xx 中标注，带幂等键的用条件更新实现 |
| 限流 | 按 IP + 端点分级；搜索 / 登录 / 提交为严格档，公开读为宽松档（阈值见本章第 3 节，可由 X-05 配置键覆盖） |
| CSRF | 写操作校验同源 + cookie 属性（X-04）；不依赖自定义 header 透传 |
| 错误体 | 统一结构，见 X-03 |

**请求 key 归一（供 F-12 缓存）**：`method + path + query`，其中 query 按参数名字典序排列、`q` 做 trim、去掉追踪类无关参数；**不含 cookie 与用户标识**。

### 1.1 通用响应包络（冻结）

- **列表端点**（`/feed`、`/search`、`/blogs`、`/blogs/{id}/articles`、`/following`、`/following/articles`、`/blocks`、`/submissions/mine`、`/notifications`、`/admin/queues`、`/admin/sources`）统一返回：

```json
{ "items": [ /* 条目对象，字段见各 F-xx */ ], "next_cursor": "…" }
```

- `next_cursor` 为 `string | null`：`null` 表示没有下一页；非空时原样回传到下一次请求的 `cursor` 参数。cursor **不透明**，客户端不解析、不拼接。
- **`/blocks` 是唯一不分页的列表端点**（F-14）：一次返回全部隐藏项，`next_cursor` 恒为 `null`，不接受 `cursor` / `limit`；上限由 `BLOCK_MAX_COUNT` 约束，附加自有字段 `total`。
- 各端点在包络之上附加的自有字段（如 `/search` 的 `total_capped`、`/feed` 的 `day_groups`、`/blogs` 与 `/blocks` 的 `total`）在对应 F-xx 定义，本文不重复。
- 单对象端点（如 `/blogs/{id}`）直接返回对象，不套 `items`。
- 空列表返回 `{"items": [], "next_cursor": null}`，**不返回 404**。

---

## 2. 端点总表

> 分组按功能文档；详细请求/响应/错误码见对应 F-xx。

### 公开读（匿名，可缓存）

| 端点 | 方法 | 归属 | 说明 |
| --- | --- | --- | --- |
| `/api/v1/feed` | GET | F-01 | 按天分组的信息流，`?cursor=&limit=&tag=` |
| `/api/v1/search` | GET | F-02 | 标题 + tag 搜索，`?q=&tag=&cursor=&limit=` |
| `/api/v1/blogs` | GET | F-03 | 博客目录；`?cursor=&limit=&tag=`（`tag` 为博客维度派生 tag，与 `/search` 的文章级 tag 不同） |
| `/api/v1/blogs/{id}` | GET | F-03 | 博客详情（含派生 tag / claimed） |
| `/api/v1/blogs/{id}/articles` | GET | F-03 | 该博客文章列表 |

### 认证（回调与申请匿名；`/auth/me`、`/auth/logout` 需登录，用户态响应不可缓存）

| 端点 | 方法 | 归属 | 说明 |
| --- | --- | --- | --- |
| `/api/v1/auth/github/start` | GET | F-04 | 302 → GitHub |
| `/api/v1/auth/github/callback` | GET | F-04 | 302 + `Set-Cookie` |
| `/api/v1/auth/magic-link` | POST | F-04 | 申请登录验证码（邮件只含 6 位验证码；v1.4） |
| `/api/v1/auth/magic-link/verify` | GET | F-04 | **仅绑定回调**：只接受带绑定意图的凭证，登录凭证一律 400（v1.4） |
| `/api/v1/auth/magic-link/verify-code` | POST | F-04 | 邮箱验证码登录（唯一邮箱登录入口）；200 JSON + `Set-Cookie`（v1.3） |
| `/api/v1/auth/logout` | POST | F-04 | 注销当前会话 |
| `/api/v1/auth/me` | GET | F-04 | 当前身份；v1.1 追加 `email` / `has_github` / `has_email` |
| `/api/v1/auth/github/bind/start` | GET | F-04 v0.2 | 需登录；302 → GitHub（绑定意图） |
| `/api/v1/auth/email/bind` | POST | F-04 v0.2 | 需登录；发带绑定意图的一次性链接 |

- `/auth/me`、`/auth/logout`、`/auth/github/bind/start`、`/auth/email/bind` 需登录；未登录返回 401（F-04 E-04-10）。
- **绑定意图复用两个既有回调**（`/auth/github/callback`、`/auth/magic-link/verify`）：凭证由服务端在已认证会话下签发，回调时核对当前会话的 `user_id` 与凭证目标一致，不一致 401；命中绑定意图时**不建会话、不下发 `Set-Cookie`**，只重定向 `/account?bind=<kind>&ok=1`。字段与异常语义见 F-04 §6 / §8（E-04-16 / E-04-17）。
- **验证码登录（v1.3，v1.4 起为唯一邮箱登录方式）**：`POST /auth/magic-link/verify-code`，body `{"email":"...","code":"123456"}`；验证码由服务端从凭证派生（6 位数字，同一 `magic_links` 记录、同一 TTL、用后即焚）。成功 200 `{"ok":true,"redirect_to":"/"}` + `Set-Cookie`；凭证带绑定意图时同样不下发 cookie，`redirect_to` 为 `/account?bind=email&ok=1`。错误码复用 E-04-05/08/09/10。
- **链接登录已移除（v1.4）**：登录邮件不再含链接，只含验证码；`GET /auth/magic-link/verify` 保留但**只接受带绑定意图的凭证**（GitHub 账号绑定邮箱的第二步），普通登录凭证命中该入口一律 400 `E-04-08` 并消费作废。

### 博主功能

| 端点 | 方法 | 归属 | 说明 |
| --- | --- | --- | --- |
| `/api/v1/blogs/{id}/claims` | POST | F-05 | 发起认领 |
| `/api/v1/claims/{id}` | GET | F-05 | 查看自己的认领 |
| `/api/v1/claims/{id}/abandon` | POST | F-05 | 放弃认领 |
| `/api/v1/submissions` | POST | F-06 | 提交入驻 |
| `/api/v1/submissions/{id}` | PATCH | F-06 | 修改草稿/被拒申请 |
| `/api/v1/submissions/{id}/resubmit` | POST | F-06 | 修改后重提 |
| `/api/v1/submissions/mine` | GET | F-06 | 我的申请 |
| `/api/v1/blogs/{id}/feed` | PATCH | F-07 | feed 自改（即时验证） |
| `/api/v1/blogs/{id}` | PATCH | F-03 | 改资料（名称 / 站点 / 简介；**不含 tag**；feed 走 `/feed`） |
| `/api/v1/notifications` | GET | F-11 | 站内通知列表 |
| `/api/v1/notifications/{id}/read` | POST | F-11 | 标记已读 |

### 关注（F-13；全部需登录，用户态响应不可缓存）

| 端点 | 方法 | 归属 | 说明 |
| --- | --- | --- | --- |
| `/api/v1/following` | GET | F-13 | 我的关注列表；`?cursor=&limit=`，含每博客 `latest_article` |
| `/api/v1/following/articles` | GET | F-13 | 关注更新流（发布时间倒序）；`?cursor=&limit=` |
| `/api/v1/following/{blog_id}` | GET | F-13 | 当前用户对某博客的关注状态 + 全局 `follower_count` |
| `/api/v1/following/{blog_id}` | POST | F-13 | 关注（幂等；下架 409 `E-13-02`、超上限 409 `E-13-01`） |
| `/api/v1/following/{blog_id}` | DELETE | F-13 | 取消关注（幂等；允许清理已下架博客） |

- 关注目标是 `blogs`（发布源）而不是账号，字段与业务语义见 F-13 §4 / §6。
- 全部端点未登录 401 `E-04-10`；写操作过同源校验（`E-90-04`）。
- `/following*` **不进入 F-12 缓存**（用户态，E-12-06），见本文 §4。

### 隐藏（F-14；全部需登录，用户态响应不可缓存）

| 端点 | 方法 | 归属 | 说明 |
| --- | --- | --- | --- |
| `/api/v1/blocks` | GET | F-14 | 我的隐藏清单；不分页，`next_cursor` 恒 `null`，附加 `total` |
| `/api/v1/blocks/{blog_id}` | POST | F-14 | 隐藏（幂等；下架 409 `E-14-02`、超上限 409 `E-14-01`、不存在 404 `E-03-01`） |
| `/api/v1/blocks/{blog_id}` | DELETE | F-14 | 取消隐藏（幂等；允许清理已下架博客） |

- 隐藏目标是 `blogs`（发布源），不是账号，也不是 `articles.author` 自由文本；关注 / 中性 / 隐藏三态语义见 F-14 §5。
- 全部端点未登录 401 `E-04-10`；写操作过同源校验（`E-90-04`）。
- `/blocks*` **不进入 F-12 缓存**（用户态，E-12-06），见本文 §4。
- **不改变 `/api/v1/feed`**：被隐藏源的文章仍照常返回，前端按天折叠属呈现层行为（F-14 §4.1），接口条目集合、排序与游标对所有读者一致。

### 管理端（一律 `role=admin`，服务端鉴权）

| 端点 | 方法 | 归属 | 说明 |
| --- | --- | --- | --- |
| `/api/v1/admin/stats` | GET | F-08 | 4 项基础统计 |
| `/api/v1/admin/sources` | GET / POST | F-07 / F-08 | 异常源列表 / 手动加源 |
| `/api/v1/admin/sources/{id}` | PATCH | F-08 | 编辑资料（**不含 tag**） |
| `POST /api/v1/admin/sources/{id}/retry` | POST | F-07 | 手动重试 |
| `POST /api/v1/admin/sources/{id}/offline` | POST | F-07 | 下架（不物理删） |
| `/api/v1/admin/queues` | GET | F-08 | 入驻 / 认领审核队列 |
| `POST /api/v1/admin/submissions/{id}/decide` | POST | F-06 / F-08 | 审核决定 |
| `POST /api/v1/admin/claims/{id}/decide` | POST | F-05 / F-08 | 认领人工兜底 |

### 无 HTTP 端点（内部能力）

F-09 抓取调度、F-10 解析入库、F-12 缓存：只有子命令 / 内部用例 / 数据表，**不暴露 HTTP**（见各自文档第 6 节）。

### 运维

| 端点 | 说明 |
| --- | --- |
| `/healthz` | 存活探针，返回 200（T-1.6） |

---

## 3. 限流与输入约束

| 档位 | 适用 | 约束（按 IP + 端点，窗口 1 分钟） |
| --- | --- | --- |
| 严格 | `/auth/magic-link`、`/auth/magic-link/verify-code`、`/auth/email/bind`、`/auth/*/verify`、`/submissions`、`/search` | 10 次/分 |
| 中等 | 其余写端点、管理端 | 60 次/分 |
| 宽松 | 公开读 | 300 次/分 |

| 输入约束 | 值 | 说明 |
| --- | --- | --- |
| `limit` 默认值 | 30 | 与需求 F-1.4 一致 |
| `limit` 上限 | 100 | 超上限收敛到 100，不报 5xx |
| 搜索 `q` 长度 | 2–50 字符 | 空 `q` 视为未指定；超长按 E-02-02 |
| 搜索结果上限 | 200 条 | 超出置 `total_capped=true` |
| `display_name` 长度 | ≤ 40 | F-04 |
| `blog_name` / `author_name` 长度 | ≤ 100 | F-06 / F-08 |
| `description` 长度 | ≤ 500 | F-03 / F-06 |
| `contact` 长度 | ≤ 200 | F-06 |
| 单用户关注上限 | `FOLLOW_MAX_COUNT` | F-13；默认值见 X-05 §1.2，超上限 409 `E-13-01` |
| 单用户隐藏上限 | `BLOCK_MAX_COUNT` | F-14；默认值见 X-05 §1.2，超上限 409 `E-14-01`；与关注数各自独立计数 |

- 限流按 `IP + 端点` 计数；阈值可由环境变量覆盖，键名见 X-05，默认值以本表为准。
- `GET /blocks` 与 `GET /following*` 同属用户态读，沿用宽松档；`POST` / `DELETE /blocks/{blog_id}` 属「其余写端点」，走中档（F-13 §6.3 先例）。
- `redirect_to` 白名单、`tags` 字段禁止写入：见 F-04 / F-08 各自第 6、8 节。
- 所有 URL 类入参过 X-04 的 SSRF 白名单。

---

## 4. 缓存白名单（与 F-12 对齐）

| 可缓存 | 不可缓存 |
| --- | --- |
| 第 2 节「公开读」5 个端点 | `/auth/*`、`/admin/*`、`/notifications*`、**`/following*`**、**`/blocks*`**、所有写操作、`/healthz` |

理由：用户态响应一旦进缓存会造成串号（F-12 E-12-06）。白名单在中间件层强制，不靠调用方自觉。F-13 的 `/following*` 与 F-14 的 `/blocks*` 额外登记为显式黑名单（`uncacheablePrefixes`），即使将来放宽可缓存前缀也不会被误缓存。`/api/v1/feed` 仍留在白名单，折叠不发生在服务端。

---

## 5. 契约变更规则

- 端点路径、字段命名、错误体、分页语义变更 → **先改本文**，再检查第 2 节列出的所有 F-xx。
- 只改某端点的业务语义（例如认领多一种验证方式）→ 只改对应 F-xx，本文不动。
- 前端与后端并行开发以本文冻结版本为准（T-0.2）；契约变更需同步 `docs/README.md` 版本号。
- **共享样例数据**：`testdata/api/v1/` 下的 JSON 与本文冻结字段一一对应，后端接口测试与前端 mock 必须同源引用；改契约的顺序是「本文 → fixtures → 两边实现」（《协作分工与任务切割 v0.2》第 6 节）。

---

## 6. 未决问题

无。Q-08 已于 2026-11-13 定案（统一升 v0.2）。详见 `docs/README.md` 第 7 节。

**变更记录**：v0.1 初稿 · 2026-11-13 · 依据四份 v0.2 定稿总纲。｜ v1.0 冻结 · 2026-11-13 · T-0.2：新增 §1.1 通用响应包络；修正第 2 节博主功能表方法列重复；登记共享 fixtures 位置 `testdata/api/v1/`。此后契约变更先改本文再改实现。｜ **v1.1 · 2026-11-14 · F-04 v0.2 登录态绑定**：§2 认证表新增 `/auth/github/bind/start` 与 `/auth/email/bind`、`/auth/me` 追加三个身份标记字段；§3 严格档纳入 `/auth/email/bind`；明确两个既有回调在绑定意图下不签发会话。不新增编号、不改既有端点语义。｜ **v1.2 · 2026-11-14 · F-13 关注**：§1.1 列表包络纳入 `/following` 与 `/following/articles`；§2 新增「关注」端点组（5 个，全部需登录）；§3 登记 `FOLLOW_MAX_COUNT` 上限；§4 不可缓存清单显式加入 `/following*`。不改任何既有端点的字段与语义。｜ **v1.3 · 2026-11-14 · F-04 v0.3 验证码登录**：§2 认证表新增 `POST /auth/magic-link/verify-code`；§3 严格档纳入该端点。｜ **v1.4 · 2026-11-14 · F-04 v0.4 收敛登录方式**：邮箱登录只保留验证码，登录邮件不再含链接；`GET /auth/magic-link/verify` 仅作绑定回调，普通登录凭证一律 400 `E-04-08`。（v1.3 / v1.4 此前只记在状态行，本次一并补入变更记录。）｜ **v1.5 · 2026-11-15 · F-14 隐藏博客**：§1.1 列表包络纳入 `/blocks` 并写明它是唯一不分页的列表端点（`next_cursor` 恒 `null`）；§2 新增「隐藏」端点组（3 个，全部需登录）；§3 登记 `BLOCK_MAX_COUNT` 与两档限流；§4 显式黑名单加入 `/blocks*`。**`/api/v1/feed` 与 `/following*` 的路径、字段、状态码一字不改**，首页折叠只在前端呈现层。文首版本由 v1.3 对齐到 v1.5。
