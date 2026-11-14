package model

// BlogStatus 是 blogs.status 的枚举（X-02 §1.1；状态机归 F-07，本包只放值）。
type BlogStatus string

const (
	BlogStatusNormal   BlogStatus = "normal"
	BlogStatusAbnormal BlogStatus = "abnormal"
	BlogStatusOffline  BlogStatus = "offline"
)

// Blog 是博客实体的目录 / 详情 / 认领侧视图（F-03 / F-05 / F-06 / F-08 共用，§4.1）。
// 抓取与健康字段见 Source；两者映射同一张 blogs 表。
type Blog struct {
	ID            BlogID
	Name          string
	SiteURL       string
	Status        BlogStatus
	Description   string // 空 = 暂无简介
	IconURL       string // 站点图标绝对地址；空 = 未解析 / 无图标（前端回落首字头像）
	LastSuccessAt int64  // 最近一次抓取成功（含无新文章）；0 = 未知
	CreatedAt     int64
}

// BlogTagWindow 内聚合派生的博客维度 tag 不落库（F-03 §4），不在模型中体现。
