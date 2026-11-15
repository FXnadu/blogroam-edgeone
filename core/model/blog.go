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
	No            int64 // 对外公开编号（类 QQ 号，迁移 0009）；0 = 未分配
	Name          string
	SiteURL       string
	Status        BlogStatus
	Description   string // 空 = 暂无简介
	IconURL       string // 站点图标绝对地址；空 = 未解析 / 无图标（前端回落首字头像）
	BlogType      string // 自填博客类型（自由文本，迁移 0010）；空 = 未填写
	BlogTags      string // 自填博客标签，规范化后的逗号分隔纯文本（迁移 0010）；空 = 未填写
	LastSuccessAt int64  // 最近一次抓取成功（含无新文章）；0 = 未知
	CreatedAt     int64
}

// BlogTagWindow 内聚合派生的博客维度 tag 不落库（F-03 §4），不在模型中体现。
// 注意区分：BlogType / BlogTags 是**博客自填分类**（落库、迁移 0010），
// 与 F-03 由文章 tag 聚合派生的 tags[] 是两套数据，互不覆盖。
