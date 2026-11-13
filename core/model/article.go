package model

// Article 是文章元数据实体（ingest 写入；feed / search / claim 读取，§4.1）。
// 只含元数据：不抓正文、不缓存正文（需求 4.3 / 4.5）。
type Article struct {
	ID            ArticleID
	BlogID        BlogID
	GUID          string // feed 条目 GUID；可空；去重 GUID 优先（C-06）
	URL           string // 源原样值，展示与跳转用，不追加追踪参数（F-10）
	NormalizedURL string // 规范化去重回退键（C-06）
	Title         string
	Author        string // 空 = 回落 blog_name（F-01 §4）
	PublishedAt   int64  // unix 秒；兜底后必有值（C-07 / F-10）
	Summary       string // 纯文本、截断 200 字（总纲 F-1.2 / 配置键 SUMMARY_MAX_CHARS）；空 = 无摘要
	FirstSeenAt   int64
	Tags          []Tag // 原样、不归一（F-2.5）
}
