package model

// Source 是博客实体的抓取 / 健康侧视图（ingest、health、feed、admin 共用，§4.1）。
// 目录资料字段见 Blog；两者映射同一张 blogs 表（X-02 §1.1）。
type Source struct {
	ID                  SourceID
	Name                string
	SiteURL             string
	FeedURL             string // 规范化值；只有验证通过才写入（F-07）
	PendingFeedURL      string // 非空 = feed 自改验证进行中（F-07 S-07-4）
	Status              BlogStatus
	Description         string
	IconURL             string // 站点图标绝对地址；空 = 未解析 / 无图标（迁移 0004）
	ConsecutiveFailures int    // 成功或 304 即清零（F-07 E-07-10）
	LastSuccessAt       int64  // unix 秒；0 = 未知
	LastCheckedAt       int64
	LastFailureReason   string // 枚举：404 / timeout / parse_error / dns_error（F-07）
	DiscoveredFrom      string // homepage_link / common_path；空 = 非自动发现
	CreatedAt           int64
	ETag                string // 条件请求验证器（迁移 0003，T-2.9 剩余）；空 = 无
	LastModified        string // 同上；200 回填、304 沿用上一轮值
	// ArchivedAt 非零时跳过抓取（见 Repository.ListDue），通常因账号注销归档。
	ArchivedAt int64
}

// FeedURL 与 status 的变更规则由 F-07 的状态机约束，本类型只承载数据。
