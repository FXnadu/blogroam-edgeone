// Package rss 是抓取外呼的 adapter 草稿（后端 B · 第 1 周独立交付物）。
//
// 覆盖任务（见《开发任务拆分 v0.2》阶段 2）：
//   - T-2.6  gofeed universal parser → 结构化文章元数据（F-10 §4 映射表）
//   - T-2.9  HTTP 客户端策略：ETag/304、gzip、明确 UA、robots、
//     响应体大小上限、重定向上限（X-04 S-01 / F-09 §7）
//   - T-2.10 SSRF 防护：环回 / 内网 / 云元数据地址一律拒绝（X-04 S-01）
//
// 为什么不依赖 core/port：core 的 port 接口由主程 A 在 T-1.2 冻结，
// 本草稿先以自包含类型落地行为，等 port 冻结后把包整体拷到
// <仓库根>/adapter/outbound/rss/ 并对齐签名（见 drafts/rssadapter/README.md
// 的「合并路径」）。因此本包：
//   - 不 import 任何 core/**（core 尚不存在，也不代写）；
//   - 类型（Article/FeedInfo/FetchResult）按 X-02 §1.1 列与 F-10 §4
//     字段表命名，将来映射到 core/model 的成本最低；
//   - 参数默认值全部回溯总纲：摘要 200 字（需求 F-1.2）、单源 10s
//     （需求 4.3）、未来时间容忍 24h（X-05 TIME_FUTURE_TOLERANCE）、
//     允许端口 80/443（X-05 ALLOWED_PORTS）。
//
// 文档引用约定（与 docs/README.md 一致）：
//
//	`需求 4.3` = 需求文档章节；`F-10 §4` = 功能文档章节；
//	`X-04 S-01` = 横切条款；`E-09-06` = X-03 错误码段内编号。
package rss
