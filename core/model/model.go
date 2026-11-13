// Package model 只放跨能力共用、语义一致的领域实体（《项目结构设计 v0.2》§4.1）：
// Source、Article、Blog、Tag、Principal、OutboxMessage。
// 能力专属类型（Claim / Submission / FeedQuery / SearchQuery 等）不放在这里。
//
// 约定：时间字段一律 int64 unix 秒（UTC，X-02 §1.2），0 表示「无值」；
// 可空字符串字段用空串表示 NULL；id 为 TEXT 主键，生成形式（ULID 等）由适配层决定。
package model

// BlogID 是 blogs 表主键（目录 / 认领侧视图，见 Blog）。
type BlogID string

// SourceID 是 blogs 表主键（抓取 / 健康侧视图，见 Source）。
// 与 BlogID 同源同值：Source 和 Blog 是同一存储实体的两个能力视图（§4.1）。
type SourceID string

// ArticleID 是 articles 表主键。
type ArticleID string

// UserID 是 users 表主键。
type UserID string

// String 转回裸字符串（用于日志、URL 路径参数等边界处）。
func (id BlogID) String() string     { return string(id) }
func (id SourceID) String() string   { return string(id) }
func (id ArticleID) String() string  { return string(id) }
func (id UserID) String() string     { return string(id) }
