# F-11 通知与 outbox v0.2

> **上游依据**：《需求文档 v0.2》F-4.5 / F-6.4 / 第 8 节第 5 项 / 5；《技术选型 v0.2》2.5 / 2.6；《项目结构设计 v0.2》6 / 7 / 8 / 12
> **下游依赖**：X-02（`notification_outbox`）、X-03（日志）、X-05（邮件通道凭据与配置键）、F-04（魔法链接）
> **变更影响**：F-04、F-05、F-06、F-07、F-08、X-02、X-05、验收清单、README 索引
> **状态**：已定稿 ｜ **对应任务**：T-2.4 / T-4.6

---

## 1. 功能定义与边界

**一句话**：所有站内提示与关键节点邮件都先写 `notification_outbox`，由 `serve` 进程内的后台 worker 异步发送；`crawl` 只入队、绝不发信。

**做**：站内提示；关键节点邮件（魔法链接、认领结果、审核结果、源异常与恢复）；outbox 入队、重试、退避、失败留痕；发送成功后的保留策略。v0.2 起同一套 outbox / worker 也承担 F-15 的「访客 → 站方邮箱」反馈投递（`kind=bug_report`、`channel=email`），不新增发信通路。

**明确不做**：

| 不做 | 由谁承担 / 归属 |
| --- | --- |
| 引入 MQ / Redis / 额外常驻进程 | 结构 12；worker 是 `serve` 内的 goroutine |
| 在领域事件订阅者里发邮件 / 发外部 HTTP | 结构 8：订阅者只做无网络 I/O 的进程内工作 |
| 同步发信（阻塞业务请求或抓取轮次） | 本功能的核心约束 |
| 通知模板运营后台、通知偏好设置 | v1 不做 |
| 短信 / 推送 / Webhook | 需求 8 第 5 项只定站内 + 邮件 |
| 独立的「通知中心」页面 | 站内提示以头部小红点/列表形式呈现，不做单独站点 |

**关键设计判断**：把 `OutboxWriter`（入队）与 `Notifier`（发送）拆成两个 `core/port` 接口，是「通知不阻塞抓取」的**结构前提**，而不是靠加 goroutine 打补丁（结构 6/8）。

---

## 2. 角色与前置条件

| 主体 | 能否入队 | 能否发送 | 前置条件 |
| --- | --- | --- | --- |
| `usecase/*`（业务用例） | 是 | 否 | 只依赖 `OutboxWriter` |
| 领域事件订阅者 | 是 | **否** | 只做进程内工作 |
| `crawl` 进程 | 是 | **否** | 组合根不注册发信 worker |
| `serve` 进程后台 worker | — | 是 | 注册 `Notifier` 实现；邮件通道凭据可用 |
| 读者（匿名） | 不接收 | — | 站内提示只对已登录用户 |

---

## 3. 可见行为

| 编号 | 触发 | 系统动作 | 用户看到 |
| --- | --- | --- | --- |
| B-11-01 | 魔法链接申请（F-04） | 写一条 `kind=magic_link` 的 outbox | 收到登录邮件 |
| B-11-02 | 认领通过 / 解除（F-05） | 站内提示 + 写邮件 outbox | 头部提示 + 邮件 |
| B-11-03 | 入驻审核通过 / 拒绝（F-06） | 同上 | 同上，拒绝原因在文案里 |
| B-11-04 | 源异常 / 恢复（F-07） | 同上 | 「源暂时不可用」/「源已恢复」 |
| B-11-05 | 邮件发送失败 | worker 退避重试，站内提示**照常可见** | 站内提示不受影响 |
| B-11-06 | 点击站内提示 | 标记已读 | 红点消失 |

---

## 4. 数据字段

`notification_outbox` / `notifications`（完整表结构见 X-02）：

| 字段 | 类型 | 来源 | 校验 / 归一 | 入库 | 说明 |
| --- | --- | --- | --- | --- | --- |
| `id` | TEXT | 系统 | 主键 | 是 | 幂等键为 `(kind, ref_id, recipient)` |
| `kind` | TEXT | 调用方 | 枚举：`magic_link` / `claim_result` / `submission_result` / `source_unhealthy` / `source_recovered` / `bug_report`（0020 新增；前五种是「站方 → 用户」，`bug_report` 方向相反，是「访客 → 站方邮箱」，见 F-15） | 是 | 决定模板 |
| `ref_id` | TEXT NULL | 调用方 | 关联业务实体 id | 是 | 排障与幂等 |
| `recipient` | TEXT | F-04 / 业务 | `user:<id>` 或 `email:<小写地址>`，幂等键；日志脱敏 | 是 | 发送时按前缀解析 |
| `payload` | JSON | 调用方 | **不含正文、不含 token 明文**（登记例外：`magic_link` **绑定**凭证的 `link` 必须携带一次性 token，否则邮件无法投递；登录凭证只含派生 `code`，F-04 v0.5。**第二个例外**：`bug_report` 的 `content` / `contact` / `page_url` / `user_agent` 必须进 payload，否则邮件没有正文可发，见 F-15 §4） | 是 | 模板变量 |
| `channel` | TEXT | 系统 | `inbox` / `email` / `both` | 是 | 需求 8 第 5 项 |
| `status` | TEXT | 状态机 | 见第 5 节 | 是 | — |
| `attempts` / `next_retry_at` | INT / TS | worker | 退避策略见 X-05 配置键 | 是 | — |
| `last_error` | TEXT NULL | worker | 枚举化，不含密钥 | 是 | — |
| `sent_at` / `created_at` | TS | 系统 | 北京时间（X-02） | 是 | 保留策略见 X-05 `OUTBOX_RETENTION_DAYS` |

**幂等**：同一 `(kind, ref_id, recipient)` 只入队一次（条件插入），避免审核重复点击或事件重复分发导致重复邮件。

**`notifications` 是站内提示表**（`user_id, kind, ref_id, payload, read_at, created_at`），与 `notification_outbox` 分离：已读状态只存这里，outbox 只负责发送。

---

## 5. 状态机

```
S-11-1 待发送 ──worker 取走并成功──> S-11-3 已发送（终态，保留期见 X-05 `OUTBOX_RETENTION_DAYS`）
     │
     ├──发送失败且未达上限──> S-11-2 重试中（next_retry_at 退避）──> S-11-1
     │
     └──达到重试上限────────> S-11-4 失败（终态，保留待人工处理）
```

| 状态 | 进入条件 | 允许动作 | 持久化 |
| --- | --- | --- | --- |
| S-11-1 待发送 | 业务用例入队 | worker 扫描 | `status=pending` |
| S-11-2 重试中 | 发送失败 | 等待退避时间 | `next_retry_at` |
| S-11-3 已发送 | 成功 | 站内提示标记可展示 | `sent_at` |
| S-11-4 失败 | 达上限 | 人工查看 | `last_error` |

**并发与幂等**：

- worker 用条件更新 `WHERE status='pending' AND next_retry_at <= now` 领取记录，多个 worker（若未来加）不会重复发送。
- 入队与业务写库在**同一短事务**内完成，保证「状态变了但没通知」不会发生；事务不包含任何网络 I/O。
- 事件订阅者只调 `OutboxWriter.Enqueue`，**不调 `Notifier.Send`**（结构 8）。

---

## 6. 接口契约

| 端点 | 方法 | 鉴权 | 请求 | 成功 | 主要错误码 | 幂等 | 副作用 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `GET /api/v1/notifications` | GET | 需登录 | `?cursor=` | 200 `{items:[...], unread_count}` | `E-11-04` | 是 | 无 |
| `POST /api/v1/notifications/{id}/read` | POST | 本人 | 无 | 200 | `E-11-04` | 是 | 标记已读 |

| 内部入口 | 形式 | 说明 |
| --- | --- | --- |
| `OutboxWriter.Enqueue(ctx, msg)` | `core/port/notify.go` | 用例与订阅者唯一可调用的通知接口 |
| `Notifier.Send(ctx, msg)` | 同文件 | **只有 `cmd/serve` 组合根注入实现**（`adapter/outbound/mail`） |
| `mailworker.Run(ctx, outbox, notifier)` | serve 内 goroutine | 扫描 pending、发送、重试、留痕 |
| `cmd/crawl` 组合根 | 装配 | **不注册** `mailworker`，不注入 `Notifier` |

- 没有「手动发通知」的管理端点：所有通知由业务状态变化触发，避免绕过幂等键。
- 字段命名、错误码格式见 X-01 / X-03。

---

## 7. 与其他功能的交互

| 方向 | 对象 | 内容 |
| --- | --- | --- |
| 依赖 | F-04 | 收件人身份与邮箱；魔法链接 token 由 F-04 生成，本文只传引用 |
| 依赖 | X-05 | 邮件通道凭据、SPF/DKIM、重试次数与退避配置键 |
| 产出 | F-05 / F-06 / F-07 / F-08 | 关键节点通知 |
| 产出 | X-03 | 发送失败、重试、限流日志 |
| 不做 | — | 不判业务状态、不抓取、不写 `sessions` |

---

## 8. 异常与边界

| 编号 | 触发 | 系统行为 | 用户看到 | 日志 | 回滚 |
| --- | --- | --- | --- | --- | --- |
| E-11-01 | 邮件通道不可用 / 超时 | 退避重试，站内提示照常 | 站内提示正常 | `error` + outbox id | 业务状态不回滚 |
| E-11-02 | 达到重试上限 | 置 S-11-4，保留记录 | 站内提示仍在 | `error` | 不丢记录 |
| E-11-03 | 重复入队（同一事件分发两次） | 幂等键命中，不新增 | 只收到一封 | `info` | — |
| E-11-04 | 越权读/标记他人通知 | 403 | 「无权操作」 | `warn` | — |
| E-11-05 | 入队与业务写库不在同一事务 | 禁止；代码评审拦截 | — | — | **整事务回滚** |
| E-11-06 | `crawl` 进程试图发送 | 组合根未注入 `Notifier`，编译期/装配期就不可能 | — | — | — |
| E-11-07 | 模板变量缺失 / `payload` 非法 | 拒绝发送，置失败 | 站内提示仍可显示 | `error` | — |
| E-11-08 | 邮件服务商限流 | 退避并降低扫描频率 | 邮件稍晚到达 | `warn` | — |
| E-11-09 | `serve` 重启时存在 pending | 重启后 worker 继续扫描，不丢 | 无感知 | `info` | — |
| E-11-10 | 站内提示未登录用户 | 不创建 | 无 | `debug` | — |

---

## 9. 非功能约束

- **性能**：通知发送**不在**需求 4.2 的首页/搜索 P95 口径内；worker 扫描走索引、批量有上限，不得吃满 CPU 或写锁。
- **资源**：不新增常驻进程、不引入 MQ（结构 12）；`crawl` 进程零邮件 I/O。
- **安全/合规**：邮箱不对外展示、日志脱敏、token 明文不进 `payload`、密钥不进日志（X-04 / 需求 4.5）。
- **可靠性**：失败不丢、可重入、幂等；发送成功后按 X-05 `OUTBOX_RETENTION_DAYS` 保留，不在本文复述数值。

---

## 10. 验收用例

```
UC-11-01 入队不阻塞业务
Given  邮件通道人为挂起
When   完成一次认领通过
Then   认领接口正常返回、claim 状态正确、outbox 有 1 条 pending

UC-11-02 crawl 进程零邮件 I/O
Given  跑一轮 crawl 且期间业务产生了待发通知
When   检查 crawl 进程日志与网络连接
Then   crawl 无任何发信行为；通知由 serve worker 发送

UC-11-03 失败重试与退避
Given  worker 首次发送失败
When   经过退避时间
Then   attempts 增加、next_retry_at 后移、站内提示始终可见

UC-11-04 达到上限保留记录
Given  连续失败达 X-05 上限
When   检查 outbox
Then   status=failed、last_error 有值、记录未被删除

UC-11-05 幂等不重复发信
Given  同一审核决定被重复分发两次
When   检查 outbox 与收件箱
Then   只有 1 条记录、只收到 1 封邮件

UC-11-06 serve 重启不丢 pending
Given  存在 pending 记录时重启 serve
When   worker 恢复
Then   该记录最终被发送，状态变 S-11-3

UC-11-07 站内与邮件渠道独立
Given  邮件发送失败
When   用户登录查看通知
Then   站内提示与 unread_count 正常

UC-11-08 越权被拒
Given  用户 A 的会话
When   请求标记用户 B 的通知已读
Then   403，B 的通知状态不变
```

**本功能共 8 条用例，汇总索引见《docs/验收/发布验收清单.md》。**

---

## 11. 关联任务与未决问题

| 任务 | 本文对应章节 |
| --- | --- |
| T-2.4 outbox 表 + 端口 + serve 后台 worker（crawl 不注册） | 1 / 4 / 5 / 6 / 7 |
| T-4.6 认领/审核/源异常通知接入 | 3 / 4 / 7 |

**未决问题**：Q-09（邮件通道与 SPF/DKIM 配置）。详见 `docs/README.md` 第 7 节。

**变更记录**：v0.1 初稿 · 2026-11-13 · 依据四份 v0.2 定稿总纲。｜ **v0.2 · 2026-11-17 · F-15 问题反馈接入**：§1「做」补一句「同一套 outbox / worker 也承担访客反馈投递」；§4 `kind` 枚举补 `bug_report`（0020 新增，方向与既有五种相反：访客 → 站方邮箱）；`payload` 的登记例外由「唯一（`magic_link` 绑定 link）」改为「两个」——新增 `bug_report` 的正文 / 联系方式 / 页面地址 / UA 必须进 payload，否则邮件无正文可发（F-15 §4）。outbox 状态机、重试、保留与 worker 口径一字未改；`notifications` 仍只写 `user:` 收件人，反馈不产生站内提示。
