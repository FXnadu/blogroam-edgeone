# X-01 API 契约 v1.18

> **定位**：所有 `/api/v1/*` 端点的**唯一总表**与通用约定。各 F-xx 只描述自己端点的业务语义，字段命名、分页、错误体、限流一律以本文为准。
> **上游依据**：《需求文档 v0.2》F-1–F-8、4.2；《技术选型 v0.2》2.1 / 2.6；《项目结构设计 v0.2》4（`adapter/inbound/http`）
> **变更影响**：全部 F-xx、X-03、X-04、验收清单
> **状态**：**v1.0 已冻结（T-0.2，2026-11-13）**；**v1.1（2026-11-14）** 按用户裁决增补 F-04 v0.2「登录态手动绑定」的两个入口与 `/auth/me` 身份标记，其余契约不变；**v1.2（2026-11-14）** 按用户增补新增 F-13 关注端点（全部需登录、不进缓存），并明确 `FOLLOW_MAX_COUNT` 上限口径；**v1.3（2026-11-14）** 按用户裁决增补 F-04 v0.4「邮箱验证码登录」端点 `POST /auth/magic-link/verify-code`；**v1.4（2026-11-14）** 按用户裁决收敛登录方式：**邮箱登录只保留验证码**，登录邮件不再含链接，`GET /auth/magic-link/verify` 仅作为绑定回调保留。前后端并行开发以本版为准；共享样例数据见 `testdata/api/v1/`（后端接口测试与前端 mock 同源，字段不一致两边都算缺陷）。｜ **v1.5（2026-11-15）** 按用户 11-14 裁决成套落地 F-14 隐藏博客：新增 3 个 `/api/v1/blocks*` 端点（全部需登录、用户态不进缓存），§1.1 列表包络纳入 `/blocks`，§3 登记 `BLOCK_MAX_COUNT`；**`/api/v1/feed` 与 `/following*` 对外契约一字不改**，折叠只发生在前端呈现层。｜ **v1.6（2026-11-15）** 按用户裁决增补 F-04 v0.6「密码登录」：§2 认证表新增 `POST /auth/password/login`（匿名，200 + `Set-Cookie`）与 `POST /auth/password`（需登录，设置 / 修改密码），`/auth/me` 追加 `has_password`；§3 两个密码端点纳入严格档。既有端点路径、字段、状态码不改。｜ **v1.7（2026-11-15）** 按用户裁决落地**前后台入口隔离**：认证入口统一带 `scope`（`reader` / `console`，缺省 reader），`/auth/me` 追加 `scope` 字段；`redirect_to` 白名单按 scope 分化（reader 不含 `/admin*`，console 只放行 `/admin` 与 `/admin/login`）；管理端一律 `role=admin && scope=console`。既有端点路径不删，只追加请求参数与响应字段。｜ **v1.10（2026-11-16）** 补齐 F-05 前台认领入口时，把后端已实现但未登记的 `POST /api/v1/claims/{id}/verify` 补进 §2 博主功能表并写明「判定只在服务端」；**不新增端点、不改既有路径与字段**，只是把实现与总表对齐。前台入口条件、验证方式二选一与认领后的资料维护见 F-05 v0.2 / F-03 v0.6。｜ **v1.11（2026-11-16）** 按迁移 0016 收敛博客分类：彻底删除 `blog_type`，只保留 `blog_tags`（新写入最多 6 项、每项最多 40 字）；公开目录改用 `?blog_tag=` 整项匹配自填标签，`?tag=` 仍筛文章派生标签，二者与 `q` 可叠加；API 请求 / 响应与前端 TS 均移除 `blog_type`，不提供旧 `?type=` 兼容层。`icon_url`、文章 `tags` / `article_tags` 与管理队列 `type=submission|claim` 不变。｜ **v1.12（2026-11-16）** 按「前台没有的字段后台也不需要」原则收敛后台加源：`POST /admin/sources` 请求体删除 `author_name` / `contact`（此前仅声明、后端不落库、前台也不展示），保留 `description` 并补 ≤500 字校验，与入驻申请同一口径；§3 长度约束表把 `blog_name` 与 `author_name` 拆开标注归属。公开读契约与其余端点一字不改。｜ **v1.13（2026-11-16）** 按用户裁决实施**单一登录入口**：删除 `/admin/login`，全站只保留 `/login`；`/auth/github/start`、`/auth/magic-link`、`/auth/password/login` 不再接受 `redirect_to` / `scope`（传入即忽略）；登录成功后由服务端按 `users.role` 决定会话与落点（`admin` → `scope=console` + `/admin`，其他账号 → `scope=reader` + `/`），E-04-22 / E-04-23 / E-04-12 随入口与白名单下线且编号不复用。**管理端 `requireAdmin` 仍同时校验 `role=admin && scope=console`，权限边界不变。**｜ **v1.14（2026-11-17）** 随 F-06 v0.5 补上入驻域名归属验证：博主功能表登记 `POST /api/v1/submissions/{id}/ownership`、`POST /api/v1/submissions/{id}/ownership/verify` 与早已实现但漏表的 `GET /api/v1/submissions/{id}`；`/submissions*` 整体（含两个新端点）在 §3 严格档标注清楚；§2「归属校验的触发路径」由两条扩为三条（申请阶段按 `submissions.site_url` / `feed_url` 直接抓取，与认领侧同一个判定函数）；§2 收录来源只读契约的「已认证」口径改为**包含收录当时的归属验证**、仍与 `claimed` 互不蕴含。**除这两个新端点外不改任何既有路径与字段，公开读契约一字未动。**｜ **v1.15（2026-11-17）** 按「1000 人同时打开」复核调整 §3 限流分档：公开搜索从严格档拆出为独立**搜索档 60 次/分**；公开读宽松档 **300→1200**、写端点中等档 **60→120**；严格档 10 次/分不变。新增配置键 `RATE_LIMIT_SEARCH`（X-05 §1.2）。**端点、字段、状态码、错误体一字未改**，只改各档阈值与分档归属。｜ **v1.16（2026-11-17）** 按实测补上**单 IP 总量闸** `RATE_LIMIT_IP_AGGREGATE`（默认 12000 次/分）：原四档桶按「IP + 具体路径」计数，换路径即多领一份配额，实测同一 IP 打 1500 个不同 `/api/v1/blogs/{id}` 零条 429，压不住路径枚举与全站抓取；新桶只按 IP 计数、与四档并联判定，拒绝时 `class=ip_total`、错误码沿用横切 `E-90-03`。**端点、字段、状态码、错误体仍一字未改。**｜ **v1.17（2026-11-17）** 登记 F-15 问题反馈：新增匿名端点 `POST /api/v1/feedback`（严格档 10 次/分，`/feedback` 进严格档），一条反馈入队 `notification_outbox.kind=bug_report`、收件人 `email:<FEEDBACK_TO_EMAIL>`、通道 `email`；成功 200 `{accepted:true, feedback_id}`，错误码 E-15-01~05 见 X-03。**不建业务表、不写站内通知、不进缓存**；其余端点与公开读契约一字不改。｜ **v1.18（2026-11-21）** 目录改页码分页：`GET /api/v1/blogs` 由 `?cursor=` 换成 **`?page=`**（从 1 起，缺省第一页），响应 `next_cursor` 恒为 `null` 并附加 `page` / `matched` 两个自有字段，`total` 口径不变；`cursor` 参数传入即忽略、不报错，旧链接不带 `page` 即第一页，故无兼容层。**只动这一个端点**：`/feed`、`/search`、`/blogs/{id}/articles`、`/following*` 等时间序列表的 cursor 语义、卡片字段、状态码与错误体一字未改。理由、排序键与 OFFSET 漂移代价见 F-03 §6 / §8 / §9，缓存 key 影响见 §3 / §4 与 F-12。

---

## 1. 通用约定

| 项 | 约定 |
| --- | --- |
| Base path | `/api/v1`；Caddy 反代到 `localhost`（端口见 X-05） |
| 渲染 | Astro 静态外壳 + 岛屿 CSR，数据运行时 fetch；**Go 不做服务端 HTML 渲染**（选型 2.6） |
| 认证 | Cookie session（`HttpOnly`/`Secure`/`SameSite`，X-04）；`GET /auth/me` 返回当前身份 |
| 字段命名 | `snake_case`；时间统一 ISO 8601 + 北京时间偏移（X-02） |
| 分页 | 两套并存（v1.18）。**时间序列列表**（`/feed`、`/search`、`/blogs/{id}/articles`、`/following*`、`/claims/mine`、`/notifications`）用 **cursor 不透明**，客户端不解析；复合键 `(published_at, id)`。**`/blogs` 目录**用**页码 `?page=`**（从 1 起，缺省第一页）——目录要能直接跳页、页码能分享，游标做不到。`limit` 默认值见《需求文档 v0.2》F-1.4，上限见本文第 3 节 |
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
- **`/blogs` 走页码而不是游标（v1.18）**：请求参数是 `?page=`（缺省 1），响应 `next_cursor` 恒为 `null`，`cursor` 传入即忽略、不报错；在包络之上附加 `page`（服务端收敛后的**真实页码**）与 `matched`（当前筛选命中的条数，分页器算总页数用）。页码非法 / 越界的收敛口径与排序键见 F-03 §6 / §8。
- 各端点在包络之上附加的自有字段（如 `/search` 的 `total_capped`、`/feed` 的 `day_groups`、`/blogs` 的 `page` / `matched` / `total`、`/blocks` 的 `total`）在对应 F-xx 定义，本文不重复。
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
| `/api/v1/blogs` | GET | F-03 | 博客目录；`?page=&limit=&q=&tag=&blog_tag=`（**v1.18 起按页码翻页**，`page` 从 1 起、缺省第一页，`cursor` 不再被读取；`q` 为目录关键词；`tag` 为文章派生 tag；`blog_tag` 为博客自填标签整项精确匹配；四者可叠加，均进缓存 key）。响应附 `page` / `total` / `matched`、`next_cursor` 恒 `null`；条目含 `icon_url`（网站头像）、`tags[]`（派生）、`blog_tags[]`（自填）、`origin`（收录来源，只读，v1.9 / 0012） |
| `/api/v1/blogs/{id}` | GET | F-03 | 博客详情（含派生 `tags[]` / `claimed`；`blog` 含 `icon_url` / `blog_tags[]` / `origin`） |
| `/api/v1/blogs/{id}/articles` | GET | F-03 | 该博客文章列表 |

> **博客自填标签契约（v1.11，唯一定义处）**：`blog_type` 已从 API 请求、响应和前端 TS 类型中彻底删除，不为旧字段或旧目录 `?type=` 提供兼容映射。`blog_tags[]` 是唯一的博客自填标签投影；`?blog_tag=` 按逗号边界整项精确匹配，`?tag=` 仍按文章派生标签筛选，`q` 是目录关键词条件，三者可叠加并全部进入缓存 key。网站头像 `icon_url` 保留；文章 `tags` / `article_tags` 与管理队列 `?type=submission|claim` 不属于本次删除范围。

> **收录来源只读契约（v1.9 立，v1.14 改「已认证」口径，唯一定义处）**：`blog.origin` 只有 `curated`（系统订阅：管理员人工挑选添加）与 `submitted`（博主本人申请、**归属验证** + 自动检查 + 人工审核通过后收录）两个值，展示分别为「系统订阅」/「已认证」。自 F-06 v0.5 起，「已认证」**包含**服务端做过的 F-05 同款归属验证，但那是**收录当时**的归属：F-05 定期复查连续未命中会解除认领，`origin` 不随之改写；它同样不代表本站内容背书（与 `terms` 免责同口径）。它是**只读投影**：任何写接口（加源、改资料、入驻 / 审核）的请求体出现 `origin` 一律忽略——加源结构体没有该字段、PATCH 的列白名单没有该列，来源只能由服务端写入入口决定，故不新增错误码、也不提供 `?origin=` 筛选。`origin` 不进缓存 key，随响应体一起进 F-12 缓存（按天失效即可，不产生用户态串号）；前端对空 / 非法值一律回落 `curated`。**与 `claimed` 划界**：`claimed` 是**当前**归属状态，系统订阅被认领后同样为 true，不能反推来源；「已认证」也不保证此刻仍 `claimed`。两者可同时出现，互不蕴含。赋值点与迁移见 X-02 C-18 / 0012，展示规则见 F-03。

### 认证（回调与申请匿名；`/auth/me`、`/auth/logout` 需登录，用户态响应不可缓存）

| 端点 | 方法 | 归属 | 说明 |
| --- | --- | --- | --- |
| `/api/v1/auth/github/start` | GET | F-04 | 302 → GitHub；**无入参**（v1.13 起不接受 `redirect_to` / `scope`，传入即忽略） |
| `/api/v1/auth/github/callback` | GET | F-04 | 302 + `Set-Cookie`；作用域与落点按 `users.role` 决定，与 state 里记录的值无关 |
| `/api/v1/auth/magic-link` | POST | F-04 | 申请登录验证码（邮件只含 6 位验证码；v1.4）；body 只有 `email`（v1.13） |
| `/api/v1/auth/magic-link/verify` | GET | F-04 | **仅绑定回调**：只接受带绑定意图的凭证，登录凭证一律 400（v1.4） |
| `/api/v1/auth/magic-link/verify-code` | POST | F-04 | 邮箱验证码登录（唯一邮箱登录入口）；200 JSON + `Set-Cookie`；`redirect_to` 由服务端按角色给出固定值，客户端在申请阶段传什么都不参与判定（v1.13） |
| `/api/v1/auth/password/login` | POST | F-04 v0.6 | 邮箱 + 密码登录；失败统一 401 `E-04-18`（防枚举）；200 JSON + `Set-Cookie`；body 只有 `email` / `password`（v1.13） |
| `/api/v1/auth/password` | POST | F-04 v0.6 | 需登录；设置 / 修改密码（修改须校验旧密码 `E-04-20`；强度不足 `E-04-19`） |
| `/api/v1/auth/logout` | POST | F-04 | 注销当前会话 |
| `/api/v1/auth/me` | GET | F-04 | 当前身份；v1.1 追加 `email` / `has_github` / `has_email`，v1.6 追加 `has_password`，**v1.7 追加 `scope`**，v1.8 追加 `avatar_url`（空串 = 无头像） |
| `/api/v1/auth/me` | PATCH | F-04 v0.7 | 需登录；修改昵称（空 / 超 40 字符 `E-04-21`）；头像只由 GitHub 带入，不接受手动填写（v0.10） |
| `/api/v1/auth/github/bind/start` | GET | F-04 v0.2 | 需登录；302 → GitHub（绑定意图，回调不签发会话，故无作用域判定） |
| `/api/v1/auth/email/bind` | POST | F-04 v0.2 | 需登录；发带绑定意图的一次性链接（不签发会话） |
| `/api/v1/auth/email/change/code` | POST | F-04 v0.11 | 需登录；向**当前邮箱**发 6 位验证码（无密码账号换绑前的旧身份证明；严格限流档） |
| `/api/v1/auth/email/change` | POST | F-04 v0.11 | 需登录；旧身份校验（当前密码 `E-04-20` 或旧邮箱验证码）通过后，向新邮箱发换绑确认链接；占用 `E-04-16`；严格限流档 |

- **单一登录入口与角色分流（v1.13，唯一定义处）**：全站只有 `/login` 一个登录页，`/admin/login` 已彻底删除、不保留跳转别名。三种登录方式（GitHub / 验证码 / 密码）成功后，由服务端在签发会话时按 `users.role` 一次性决定**会话作用域与落点**：`role=admin` → `scope=console` + `redirect_to="/admin"`；其他角色 → `scope=reader` + `redirect_to="/"`。判定只看数据库里的角色，**公开登录端点不再接受 `redirect_to` / `scope`**（请求体或 query 里出现即忽略），因此既不存在开放重定向，也不存在「从哪个入口登录」这类越权面。落点是固定路径常量，不来自客户端输入。**账号表、会话表、认证端点仍只有一套，共用同一个数据库，不新建账号体系。**原按 `scope × role` 拒签的 403 `E-04-22` / `E-04-23` 随入口下线，**编号不复用**（X-03）。
- `/auth/me`、`/auth/logout`、`/auth/github/bind/start`、`/auth/email/bind`、`/auth/email/change`、`/auth/email/change/code` 需登录；未登录返回 401（F-04 E-04-10）。
- **绑定意图复用两个既有回调**（`/auth/github/callback`、`/auth/magic-link/verify`）：凭证由服务端在已认证会话下签发，回调时核对当前会话的 `user_id` 与凭证目标一致，不一致 401；命中绑定意图时**不建会话、不下发 `Set-Cookie`**，只重定向 `/account?bind=<kind>&ok=1`（`kind`：`github` / `email` / `email_change`）。字段与异常语义见 F-04 §6 / §8（E-04-16 / E-04-17）。`email_change` 由换绑接口专用，普通 `/auth/email/bind` 不能覆盖已有邮箱。
- **验证码登录（v1.3，v1.4 起为唯一邮箱登录方式）**：`POST /auth/magic-link/verify-code`，body `{"email":"...","code":"123456"}`；验证码由服务端从凭证派生（6 位数字，同一 `magic_links` 记录、同一 TTL、用后即焚）。成功 200 `{"ok":true,"redirect_to":"/"}` + `Set-Cookie`，`redirect_to` 是服务端按账号角色给出的固定值（管理员为 `/admin`，其他账号为 `/`；v1.13）；凭证带绑定意图时同样不下发 cookie，`redirect_to` 为 `/account?bind=email&ok=1`。错误码复用 E-04-05/08/09/10。
- **链接登录已移除（v1.4）**：登录邮件不再含链接，只含验证码；`GET /auth/magic-link/verify` 保留但**只接受带绑定意图的凭证**（GitHub 账号绑定邮箱的第二步），普通登录凭证命中该入口一律 400 `E-04-08` 并消费作废。

### 博主功能

| 端点 | 方法 | 归属 | 说明 |
| --- | --- | --- | --- |
| `/api/v1/blogs/{id}/claims` | POST | F-05 | 发起认领 |
| `/api/v1/claims/{id}` | GET | F-05 | 查看自己的认领 |
| `/api/v1/claims/mine` | GET | F-05 | 我认领的博客（个人中心，`?cursor=&limit=`） |
| `/api/v1/claims/{id}/verify` | POST | F-05 | **主动触发一次归属校验**（v1.10 补登记）；请求体为空，由服务端按 `method` 现场抓 feed / 首页判定，不接受客户端「已验证」声明；200 返回最新 `claimToJSON` |
| `/api/v1/claims/{id}/abandon` | POST | F-05 | 放弃认领 |
| `/api/v1/submissions` | POST | F-06 | 提交入驻（同步自动检查）；请求体含 `icon_url` / `blog_tags`，**出现 `tags` 即 400 E-06-01**；`site_url` 与 `feed_url` 不同主域名 → 400 `E-06-12`；检查通过返回 `status=pending_ownership`，**不直接入人工队列** |
| `/api/v1/submissions/{id}` | GET | F-06 | 单对象查看（本人 / 管理员）；`challenge` **仅本人在响应里可见** |
| `/api/v1/submissions/{id}` | PATCH | F-06 | 修改草稿 / 待验证归属 / 被拒申请；白名单含 `icon_url` / `blog_tags`，不含 `tags`；改过 `site_url` / `feed_url` 会**作废归属凭证** |
| `/api/v1/submissions/{id}/resubmit` | POST | F-06 | 修改后重提（重跑自动检查 → `pending_ownership`，凭证作废） |
| `/api/v1/submissions/{id}/ownership` | POST | F-06 v0.5 | **发起归属验证**：`{method:"rss_challenge"\|"meta_tag"}`（缺省 rss_challenge）；同方式幂等返回既有码、换方式轮换；200 带 `challenge` 与 `instructions` |
| `/api/v1/submissions/{id}/ownership/verify` | POST | F-06 v0.5 | **服务端现场抓取判定**（v1.14 登记）；请求体不读，命中 → `pending_review` 入人工队列；`200 {verified:false}` = 未命中可重试，抓取失败 → 400 `E-06-14` |
| `/api/v1/submissions/mine` | GET | F-06 | 我的申请；条目含 `icon_url` / `blog_tags[]` / `ownership_method` / `challenge`（本人）/ `ownership_verified_at` |
| `/api/v1/blogs/{id}/feed` | PATCH | F-07 | feed 自改（即时验证） |
| `/api/v1/blogs/{id}` | PATCH | F-03 | 改资料（名称 / 站点 / 简介 / `blog_tags`；**不含文章 `tags`**；feed 走 `/feed`） |
| `/api/v1/notifications` | GET | F-11 | 站内通知列表 |
| `/api/v1/notifications/{id}/read` | POST | F-11 | 标记已读 |

> **归属校验的触发路径（v1.10 立，v1.14 扩到入驻，唯一定义处）**：`POST /api/v1/claims/{id}/verify` 是博主在详情页点「我已完成，立即校验」时的**即时触发**；`crawl` 轮次与首页校验是**后台定期触发**（F-09 / F-10 / F-05 §5 复查）。**v1.14 新增第三条**：`POST /api/v1/submissions/{id}/ownership/verify` 是**申请阶段**的即时触发——博客此时还不存在，没有 `blogs` / `claims` 行可解析，判定按 `submissions.site_url` / `feed_url` 直接抓取（`internal/app/serve.go` 的 `feedProbe.verifyOwnershipAt`，与认领侧同一个函数）。三条路径共用同一份服务端判定，**都不接受客户端「已验证」声明**，差异只是触发时机与 URL 取值来源。认领的两个未登记别名（`POST /api/v1/claims` 与 `POST /api/v1/claims/{id}/decide`）供后台兼容使用，**前端只走本表已登记路径**。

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

### 问题反馈（F-15；匿名可提，严格档限流）

| 端点 | 方法 | 归属 | 说明 |
| --- | --- | --- | --- |
| `/api/v1/feedback` | POST | F-15 | 提交问题反馈；**无需登录**，请求体 `{category, content, contact?, page_url?}`，成功 200 `{accepted:true, feedback_id}` |

- `category` 只能是 `bug` / `content` / `account` / `other`；`content` 去首尾空白后 10–2000 字（`\n` / `\t` 有效，其余控制字符拒绝）；`contact` 选填、≤200 字节，填了就按全站邮箱口径校验；`page_url` 选填、≤500 字，只限长不抓取（正文里的线索，本站不会去请求它）。
- 副作用只有一条：`notification_outbox` 插入 `kind=bug_report`、`recipient=email:<FEEDBACK_TO_EMAIL>`、`channel=email`、`ref_id=feedback_id`。**不写 `notifications`、不建 feedback 表、不进 F-12 缓存**；发信与重试全部由 F-11 worker 承担。
- `feedback_id` 是访客回信时的引用编号，同时是 outbox 的 `ref_id`；每次提交都新生成，不做「同正文去重」。
- 错误：E-15-01 类别非法 / E-15-02 正文不合法 / E-15-03 联系邮箱不合法 / E-15-04 页面地址超长（均 400）；E-15-05 站方收件邮箱未配置（503，装配故障）；入队失败 E-90-02（500）；写操作同源失败 E-90-04（403）；严格档限流 E-90-03（429）。
- `user_agent` **不是请求体字段**：入口层只从 `User-Agent` 请求头取，截断 200 字后进 payload；客户端无法自报。

### 管理端（一律 `role=admin && scope=console`，服务端鉴权）

| 端点 | 方法 | 归属 | 说明 |
| --- | --- | --- | --- |
| `/api/v1/admin/stats` | GET | F-08 | 4 项基础统计 |
| `/api/v1/admin/sources` | GET / POST | F-07 / F-08 | 异常源列表 / 手动加源 |
| `/api/v1/admin/sources/{id}` | PATCH | F-08 | 编辑资料（**不含文章 tag**；含 `blog_tags`） |
| `POST /api/v1/admin/sources/{id}/retry` | POST | F-07 | 手动重试 |
| `POST /api/v1/admin/sources/{id}/offline` | POST | F-07 | 下架（不物理删） |
| `/api/v1/admin/queues` | GET | F-08 | 入驻 / 认领审核队列；`?type=submission\|claim&cursor=&limit=`（参数语义不变） |
| `POST /api/v1/admin/submissions/{id}/decide` | POST | F-06 / F-08 | 审核决定；可选 `blog_tags` 覆盖自填标签（指针区分未提交与清空）；**通过必须有 `ownership_verified_at`，否则 409 `E-06-13`** |
| `POST /api/v1/admin/claims/{id}/decide` | POST | F-05 / F-08 | 认领人工兜底 |

> **双校验（v1.7 立、v1.13 一字不改）**：`requireAdmin` 同时校验 `role=admin` 与会话 `scope=console`，缺一返回 403 `E-08-01`。单一登录入口后，正常流程里管理员必然拿到 console 会话，因此这条不再是「入口隔离」，而是**纵深防御**：`scope` 随会话入库，历史遗留或库内被改动的 reader 会话即便角色是 admin 也拿不到后台数据。**这是服务端权限边界，前端展示层门控（X-06 §3）只是辅助，不能替代它；本次改动没有放宽任何后台接口。**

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
| 严格 | `/auth/magic-link`、`/auth/magic-link/verify-code`、`/auth/email/bind`、`/auth/password/login`、`/auth/password`、`/auth/*/verify`、`/submissions*`（含 `{id}/ownership` 与 `{id}/ownership/verify` 两个归属验证端点）、`/feedback` | 10 次/分 |
| 搜索 | `/search`（公开读，独立档） | 60 次/分 |
| 中等 | 其余写端点、管理端 | 120 次/分 |
| 宽松 | 公开读 | 1200 次/分 |
| **总量（v1.16）** | 全部 `/api/v1/*`，**只按 IP 计数、不分端点**，与上四档并联判定 | 12000 次/分 |

| 输入约束 | 值 | 说明 |
| --- | --- | --- |
| `limit` 默认值 | 30 | 与需求 F-1.4 一致 |
| `limit` 上限 | 100 | 超上限收敛到 100，不报 5xx |
| 目录 `page`（v1.18） | 缺省 1 | 非数字 / 小于 1 回落第一页；大于最后一页由服务端收敛到最后一页——分享出去的深链在目录缩小后也不该是一页空白。两种收敛都不报 4xx，见 F-03 E-03-04 |
| 搜索 `q` 长度 | 2–50 字符 | 空 `q` 视为未指定；超长按 E-02-02 |
| 搜索结果上限 | 200 条 | 超出置 `total_capped=true` |
| `display_name` 长度 | ≤ 40 | F-04 |
| `blog_name` 长度 | ≤ 100 | F-06 / F-08 |
| `author_name` 长度 | ≤ 100 | F-06（仅入驻申请；后台加源无此字段） |
| `description` 长度 | ≤ 500 | F-03 / F-06 / F-08 |
| `contact` 长度 | ≤ 200 | F-06 |
| `icon_url` | http(s) 绝对地址，≤ 500 字 | F-06；网站头像，留空由抓取流程自动发现 |
| `blog_tags` 个数 / 单标签长度 | 新写入 ≤ 6 个 / 单个 ≤ 40 字；分隔符切分后去空、按完全同值去重，不做同义归一 | 迁移 0016；历史类型合并不截断 |
| 单用户关注上限 | `FOLLOW_MAX_COUNT` | F-13；默认值见 X-05 §1.2，超上限 409 `E-13-01` |
| 单用户隐藏上限 | `BLOCK_MAX_COUNT` | F-14；默认值见 X-05 §1.2，超上限 409 `E-14-01`；与关注数各自独立计数 |
| 反馈正文 / 联系邮箱 / 页面地址 | 10–2000 字 / ≤200 字节 / ≤500 字 | F-15；正文按字符计，联系邮箱选填且格式校验，页面地址只限长 |

- 限流按 `IP + 端点` 计数，另有一道只按 `IP` 计数的总量闸（v1.16）；阈值可由环境变量覆盖，键名见 X-05，默认值以本表为准。
- **v1.15 分档依据（2026-11-17）**：搜索从严格档拆出、公开读 300→1200、写端点 60→120。搜索是公开读但单次为 `LIKE` 扫描、成本远高于信息流，既不该走公开读的 1200/分，也不能与登录共用 10/分——移动网络 CGNAT 下一个公网 IP 常承载上百真实读者，5 rps 会把正常流量打成 429。公开读 1200/分 = 20 rps 的依据是 2C2G 实测（缓存命中路径 ~29k rps）。配置键 `RATE_LIMIT_SEARCH` 见 X-05 §1.2。
- **v1.16 单 IP 总量闸（2026-11-17 实测后新增）**：上表前四档的桶 key 是**客户端 IP + 具体路径**，因此它们约束的是「同一 IP 打同一个端点的速率」，**不构成单 IP 总速率**——每换一个路径就多领一份配额。补一道只按 IP 计数、不分端点的总量闸 `RATE_LIMIT_IP_AGGREGATE`（默认 **12000 次/分 = 单 IP 200 rps**），与前四档**并联判定**：总量闸先判（对全部 `/api/v1` 请求计数，含随后被分端点桶拒掉的那些），拒时 `class=ip_total`、错误码走横切 `E-90-03`。
  - **实测（本机临时 serve，127.0.0.1，阈值除标注外全为默认；`data/bench/main.go` + curl，逐条统计 `rate_limit_exceeded` 的 `class`）**：

    | 场景 | 请求 | 结果 |
    | --- | --- | --- |
    | 同 IP 同端点 `/api/v1/feed` 1800 次 | 通过 1200 | **601 × `class=loose`**（第 1201 次起，边界与阈值一致） |
    | 同 IP 打 1500 个**不同** `/api/v1/blogs/{id}` | — | **0 × 429**（默认总量闸 12000 未撞；这就是分端点桶管不住路径枚举的原始症状：每换一条路径多领一份 1200/分） |
    | 同 IP 打 1500 个不同路径，`RATE_LIMIT_IP_AGGREGATE=1000` | 通过 1000 | **500 × `class=ip_total`**，`class=loose` 0 条——总量闸独立生效 |
    | 同 IP 同端点 1800 次，总量闸 1500 | 通过 1200 | **300 × `class=loose` + 301 × `class=ip_total`**——两道桶按「总量先判」串联拒绝，顺序符合设计 |
    | 1000 人 NAT 同步首屏：同 IP 4 个端点各 1000 次 = **4003 次/分** | 全部通过 | **0 × 429**（阈值 12000 留约 3 倍余量；每端点 1000 < 宽松档 1200） |

  - 为什么取 12000：正常读者的突发（上表最后一行）离阈值还有 3 倍，而按页 ID 递增遍历的扫描 / 枚举必然撞闸；对 2C2G 而言单 IP 200 rps 也已在缓存命中路径（实测 ~29k rps）的无害区间内。
  - 本地压测注意：所有请求同源于 `127.0.0.1`，压测会被总量闸打成 `class=ip_total` 的 429。跑压测时用 `RATE_LIMIT_IP_AGGREGATE` 临时调大阈值（如 `100000000`）——限流开关不可配置（`internal/app/serve.go` 恒传 `Enabled: true`），别把限流误读成性能瓶颈。



- `GET /blocks` 与 `GET /following*` 同属用户态读，沿用宽松档；`POST` / `DELETE /blocks/{blog_id}` 属「其余写端点」，走中档（F-13 §6.3 先例）。
- **登录落点是服务端常量，不存在跳转白名单（v1.13）**：v1.7 的 `redirect_to` 白名单（`sanitizeRedirectFor`）连同前端镜像 `lib/auth.ts normalizeRedirectTo` 已整体删除——公开登录端点不读客户端的 `redirect_to`，成功落点只有 `/` 与 `/admin` 两个硬编码值（X-01 §2「单一登录入口与角色分流」），开放重定向面因此从「靠白名单过滤」变成「无输入可过滤」。`E-04-12` 随之下线，**编号不复用**。**仍然保留的约束**：绑定意图前缀 `/account/bind/<kind>/<user_id>` 是服务端在已认证会话下构造的内部编码，写入 `oauth_states.redirect_to` / `magic_links.redirect_to`，公开入口无法伪造（公开入口只写死 `/`）；回调阶段对带前缀但格式不合法的凭证一律明确拒绝，绝不降级成普通登录。`tags` 字段禁止写入见 F-08 §6 / §8。
- 所有 URL 类入参过 X-04 的 SSRF 白名单。

---

## 4. 缓存白名单（与 F-12 对齐）

| 可缓存 | 不可缓存 |
| --- | --- |
| 第 2 节「公开读」5 个端点 | `/auth/*`、`/admin/*`、`/notifications*`、**`/following*`**、**`/blocks*`**、所有写操作、`/healthz` |

理由：用户态响应一旦进缓存会造成串号（F-12 E-12-06）。白名单在中间件层强制，不靠调用方自觉。F-13 的 `/following*` 与 F-14 的 `/blocks*` 额外登记为显式黑名单（`uncacheablePrefixes`），即使将来放宽可缓存前缀也不会被误缓存。`/api/v1/feed` 仍留在白名单，折叠不发生在服务端。`blog.origin`（v1.9）是公开读响应里的常驻只读字段，随响应体整体进缓存、不单独进 key，也不需要新增失效规则。目录的 `page`（v1.18）与 `q` / `tag` / `blog_tag` / `limit` 一样是 key 的组成参数，**逐页各存一条**：key 里漏掉 `page` 等于把第 1 页的响应发给第 2 页的请求，所以中间件的参数名白名单与 F-12 §6.1 的浏览器会话副本必须同时收录它。

---

## 5. 契约变更规则

- 端点路径、字段命名、错误体、分页语义变更 → **先改本文**，再检查第 2 节列出的所有 F-xx。
- 只改某端点的业务语义（例如认领多一种验证方式）→ 只改对应 F-xx，本文不动。
- 前端与后端并行开发以本文冻结版本为准（T-0.2）；契约变更需同步 `docs/README.md` 版本号。
- **共享样例数据**：`testdata/api/v1/` 下的 JSON 与本文冻结字段一一对应，后端接口测试与前端 mock 必须同源引用；改契约的顺序是「本文 → fixtures → 两边实现」（《协作分工与任务切割 v0.2》第 6 节）。

---

## 6. 未决问题

无。Q-08 已于 2026-11-13 定案（统一升 v0.2）。详见 `docs/README.md` 第 7 节。

**变更记录**：v0.1 初稿 · 2026-11-13 · 依据四份 v0.2 定稿总纲。｜ v1.0 冻结 · 2026-11-13 · T-0.2：新增 §1.1 通用响应包络；修正第 2 节博主功能表方法列重复；登记共享 fixtures 位置 `testdata/api/v1/`。此后契约变更先改本文再改实现。｜ **v1.1 · 2026-11-14 · F-04 v0.2 登录态绑定**：§2 认证表新增 `/auth/github/bind/start` 与 `/auth/email/bind`、`/auth/me` 追加三个身份标记字段；§3 严格档纳入 `/auth/email/bind`；明确两个既有回调在绑定意图下不签发会话。不新增编号、不改既有端点语义。｜ **v1.2 · 2026-11-14 · F-13 关注**：§1.1 列表包络纳入 `/following` 与 `/following/articles`；§2 新增「关注」端点组（5 个，全部需登录）；§3 登记 `FOLLOW_MAX_COUNT` 上限；§4 不可缓存清单显式加入 `/following*`。不改任何既有端点的字段与语义。｜ **v1.3 · 2026-11-14 · F-04 v0.3 验证码登录**：§2 认证表新增 `POST /auth/magic-link/verify-code`；§3 严格档纳入该端点。｜ **v1.4 · 2026-11-14 · F-04 v0.4 收敛登录方式**：邮箱登录只保留验证码，登录邮件不再含链接；`GET /auth/magic-link/verify` 仅作绑定回调，普通登录凭证一律 400 `E-04-08`。（v1.3 / v1.4 此前只记在状态行，本次一并补入变更记录。）｜ **v1.5 · 2026-11-15 · F-14 隐藏博客**：§1.1 列表包络纳入 `/blocks` 并写明它是唯一不分页的列表端点（`next_cursor` 恒 `null`）；§2 新增「隐藏」端点组（3 个，全部需登录）；§3 登记 `BLOCK_MAX_COUNT` 与两档限流；§4 显式黑名单加入 `/blocks*`。**`/api/v1/feed` 与 `/following*` 的路径、字段、状态码一字不改**，首页折叠只在前端呈现层。文首版本由 v1.3 对齐到 v1.5。｜ **v1.6 · 2026-11-15 · F-04 v0.6 密码登录**：§2 认证表新增 `POST /auth/password/login`（匿名）与 `POST /auth/password`（需登录），`/auth/me` 追加 `has_password`；§3 严格档纳入两个密码端点（压制爆破与改密旧密码试错）。既有端点与错误码不改，密码登录错误语义（E-04-18 统一口径）见 F-04 §6/§8。｜ **v1.7 · 2026-11-15 · 前后台入口隔离（用户裁决）**：§2 认证表为 `github/start`、`magic-link`、`password/login` 追加 `scope` 入参说明，为 `github/callback` / `verify-code` 补「scope 锁定在服务端凭证」口径，`/auth/me` 追加 `scope` 响应字段；认证表后新增「登录入口隔离」唯一定义段（`NormalizeScope`、`scope × role` 拒签 E-04-22/23、三入口同校验、共库不建第二套账号）；管理端标题与表后说明改为 `role=admin && scope=console` 双校验；§3 把单行 `redirect_to` 白名单说明替换为按 scope 分化的两张白名单与回落值，并登记前端镜像必须同步。既有端点路径、字段、状态码不删不改，只追加。文首版本由 v1.6 升 v1.7。｜ **v1.8 · 2026-11-15 · F-2.6 博客自填分类**：§2 博客目录条目补 `?type=` 参数（自填类型精确匹配，与派生 `tag` 可叠加、均进缓存 key）与响应字段 `blog_type` / `blog_tags[]`；博客详情 `blog` 同步两字段；入驻 `POST /submissions` 请求体与 `PATCH` 白名单、`GET /submissions/mine` 条目增加 `blog_type` / `blog_tags`；`PATCH /blogs/{id}` 与后台 `PATCH /admin/sources/{id}` 白名单纳入两字段、加源表单可带两字段；审核决定 `decide` 可携带修正后的分类。**防绕过契约不变**：任何写接口出现 `tags` 字段仍一律 400（E-06-01 / E-08-04）。既有端点路径与其余字段不动。文首版本由 v1.7 升 v1.8。｜ **v1.9 · 2026-11-15 · 收录来源（用户裁决）**：§2 公开读的 `/blogs` 与 `/blogs/{id}` 响应追加只读 `origin`（`curated` / `submitted`，迁移 0012 / X-02 C-18），表后新增「收录来源只读契约」唯一定义段（两值含义、「已认证」= 审核通过的免责口径、写接口出现即忽略、无 `?origin=` 筛选、不进缓存 key、与 `claimed` 划界）；§4 补一句随响应体整体缓存。共享 fixtures `blogs.get.json` / `blog.get.json` 同步加字段。**`tags` 写接口一律 400 的防绕过契约不变，端点路径与状态码一字不改**。文首版本由 v1.8 升 v1.9。｜ **v1.10 · 2026-11-16 · F-05 前台认领入口补齐**：§2 博主功能表补登记后端早已实现、此前只在 `server.go` 注册的 `POST /api/v1/claims/{id}/verify`（请求体为空、服务端现场抓取判定）；表后新增「归属校验的两条触发路径」唯一定义段，说明即时触发与 `crawl` 后台轮次共用同一份判定逻辑，并点明两个未登记别名不供前端使用；§1 状态行补 v1.10。**不新增端点、不改任何既有路径 / 字段 / 状态码 / 错误码**，`/auth/*` 与公开读契约一字不动，§4「所有写操作不可缓存」已覆盖该端点故无需追加。文首版本由 v1.9 升 v1.10。｜ **v1.11 · 2026-11-16 · 博客主类型合并进自填标签（迁移 0016）**：当前 API 请求 / 响应与前端 TS 删除 `blog_type`，只保留 `blog_tags`；入驻与后台白名单同步收敛，标签新写入上限改为 6 项、每项 40 字。公开目录以 `?blog_tag=` 按完整逗号边界整项匹配自填标签，原 `?tag=` 继续筛文章派生标签，`q` 可与二者叠加，三者均进缓存 key；不提供旧 `?type=` 或旧字段兼容层。网站头像 `icon_url` 保留，文章 `tags` / `article_tags` 与管理队列 `type=submission|claim` 不动。文首版本由 v1.10 升 v1.11。｜ **v1.13 · 2026-11-16 · 单一登录入口（用户裁决）**：删除 `/admin/login`，全站只保留 `/login`，项目未上线故不留跳转别名。§2 认证表把 `github/start` / `magic-link` / `password/login` 的 `scope` 与 `redirect_to` 入参说明改为「无入参、传入即忽略」，`github/callback` / `verify-code` 改为「按角色给出固定落点」，两个绑定入口去掉「scope 恒为当前会话值」；原「登录入口隔离」唯一定义段替换为「单一登录入口与角色分流」（签发会话时按 `users.role` 一次性决定 `scope` 与落点：admin → `console` + `/admin`，其他 → `reader` + `/`）；§3 的按 scope 分化 `redirect_to` 白名单整段删除，改为说明落点是服务端常量、开放重定向面已不存在，并保留绑定意图前缀不可外部伪造的约束。`E-04-12` / `E-04-22` / `E-04-23` 随之下线且编号不复用（X-03 同步）。**管理端 `requireAdmin` 的 `role=admin && scope=console` 双校验一字未改，本次没有放宽任何后台接口。**文首版本由 v1.12 升 v1.13。｜ **v1.14 · 2026-11-17 · 入驻补上域名归属验证（F-06 v0.5 / 用户裁决「肯定要补」）**：§2 博主功能表新增 `POST /api/v1/submissions/{id}/ownership`（发起验证、签发一次性凭证，同方式幂等 / 换方式轮换）与 `POST /api/v1/submissions/{id}/ownership/verify`（无请求体、服务端现场抓取判定），并补登记此前只在 `server.go` 注册、一直没进总表的 `GET /api/v1/submissions/{id}`；`POST /submissions` 的成功返回补 `status=pending_ownership` 与 `E-06-12`，`PATCH` / `resubmit` 写明作废凭证，管理端 `decide` 写明 `E-06-13` 前置。§2「归属校验的两条触发路径」改为三条（新增申请阶段按 `submissions` 两个 URL 直接抓取，与认领共用 `verifyOwnershipAt`）。§2 收录来源只读契约的「已认证」含义随之改写：包含收录当时的归属验证，但不保证此刻仍 `claimed`。§3 严格档把 `/submissions*` 前缀（含两个新端点）写明。**公开读五个端点、认证端点、错误体与分页语义一字未改**；新错误码编号见 X-03 v0.7，凭证明文的存储与回显例外见 X-04 v0.4。文首版本由 v1.13 升 v1.14。｜ **v1.15 · 2026-11-17 · 限流分档调整（1000 人同时在线复核）**：§3 表格新增「搜索」档（60 次/分），`/search` 从严格档移出；宽松档 300→1200、中等档 60→120，严格档 10 次/分不动。理由见 §3 新增说明：搜索单次是 `LIKE` 扫描、成本高于信息流，但与登录共桶会被 CGNAT 误伤；1000 人并发复核实测 2C2G 缓存命中 ~29k rps，公开读放到 20 rps 对服务器仍是无害量级。新增 `RATE_LIMIT_SEARCH` 配置键（X-05 §1.2 同步登记）。**不改任何端点、字段、状态码与错误码。**「三档」在实现与验收中一律改称「四档」。｜ **v1.16 · 2026-11-17 · 单 IP 总量闸（用户裁决「加单 IP 总量闸」）**：§3 表格新增「总量」行 `RATE_LIMIT_IP_AGGREGATE`（默认 12000 次/分 = 单 IP 200 rps），只按客户端 IP 计数、不分端点，与前四档**并联判定**且**先判**。起因是实测：分端点桶按「IP + 具体路径」计数，同一 IP 打 1500 个不同 `/api/v1/blogs/{id}` 得到 **0 条 429**（每换一条路径多领一份 1200/分），这类路径枚举此前不受任何单 IP 约束；补上总量闸后同一场景在阈值 1000 下 **500 条 `class=ip_total`**、同端点场景则 1200 后转 `class=loose`（两道桶顺序符合设计）。1000 人 NAT 同步首屏实测 4003 次/分**零 429**，默认阈值留约 3 倍余量。拒绝时 `details.class=ip_total`、错误码沿用横切 `E-90-03`（不新增编号）。代码改动仅 `adapter/inbound/http/security.go` 的一趟桶检查 + `platform/config` 一个键 + X-04 §10.3 观测口径 + X-05 §1.2 键表。**端点、字段、状态码、错误体一字未改。**｜ **v1.17 · 2026-11-17 · F-15 问题反馈**：§2 新增「问题反馈」小节，登记匿名端点 `POST /api/v1/feedback`（请求 `{category, content, contact?, page_url?}`，成功 200 `{accepted:true, feedback_id}`，副作用仅插入 `notification_outbox.kind=bug_report`，收件人 `email:<FEEDBACK_TO_EMAIL>`、通道 `email`；不建业务表、不写站内通知、不进缓存）；§3 严格档补 `/feedback`，输入约束表补正文 / 联系邮箱 / 页面地址长度；错误码 E-15-01~05 见 X-03。**除新增该端点外，既有端点、字段、状态码、错误体一字未改。**｜ **v1.18 · 2026-11-21 · 目录改页码分页（用户裁决「加分页，而不是加载更多」）**：`GET /api/v1/blogs` 的翻页参数由 `cursor` 换成 **`page`**（从 1 起，缺省第一页，不带参数即第一页以保持 URL 干净）。§1 分页行改为「两套并存」并点明目录为何独走页码；§1.1 新增一条写清 `/blogs` 的 `next_cursor` 恒 `null`、`cursor` 传入即忽略、附加 `page` / `matched`；§2 公开读表该行参数串与响应自有字段同步；§3 输入约束表新增「目录 `page`」行（非法回落第一页、越界收敛到最后一页，均不报 4xx）；§4 补一句 `page` 必须进缓存 key。服务端实现：`adapter/inbound/http/handlers.go`（`parsePage` + 收敛在查询之前，顺带把 OFFSET 上界钉死）、`adapter/outbound/sqlite/blogs.go`（列表与 COUNT 共用同一份 `blogFilter`，避免卡片和「共 N 页」各说各话）、`cache.go` 参数名白名单加 `page`。**代价（明确接受）**：页码用 `LIMIT/OFFSET`，同一目录在两次翻页之间被 `crawl` 改写了 `last_success_at` 排序时，条目可能在一页里重复或漏掉一次——原游标按 `(published_at, id)` 定位因此免疫，页码换到可跳、可分享的地址栏位置，这是它的对价（F-03 §9）。共享样例 `testdata/api/v1/blogs.get.json` 与前端 mock 同步。**`/feed`、`/search`、`/blogs/{id}/articles`、`/following*` 的 cursor 语义、卡片字段、状态码与错误体一字未改。**文首版本由 v1.17 升 v1.18。
