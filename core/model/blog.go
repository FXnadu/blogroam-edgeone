package model

// BlogStatus 是 blogs.status 的枚举（X-02 §1.1；状态机归 F-07，本包只放值）。
type BlogStatus string

const (
	BlogStatusNormal   BlogStatus = "normal"
	BlogStatusAbnormal BlogStatus = "abnormal"
	BlogStatusOffline  BlogStatus = "offline"
)

// BlogOrigin 是 blogs.origin 的枚举（迁移 0012）：**收录来源**的唯一事实字段，
// 记录这条博客是从哪条入口进来的，入库后不再变化。
//   - Curated：系统订阅，管理员在后台 / CLI 人工挑选添加（含开发种子）；
//   - Submitted：博主本人提交入驻，自动检查 + 人工审核通过后收录。
//
// 与两个易混概念划清界限：
//   - Source / sourceCols 指「抓取源」视图，不是来源枚举；
//   - claims(status='claimed') 是「归属状态」，系统订阅的博客被认领后同样有，
//     不能拿来反推来源（F-06 §9「通过即已认领」）。
//
// 名称用 origin 而非 source，正是为了避免与前者撞义。
type BlogOrigin string

const (
	BlogOriginCurated   BlogOrigin = "curated"
	BlogOriginSubmitted BlogOrigin = "submitted"
)

// Blog 是博客实体的目录 / 详情 / 认领侧视图（F-03 / F-05 / F-06 / F-08 共用，§4.1）。
// 抓取与健康字段见 Source；两者映射同一张 blogs 表。
type Blog struct {
	ID            BlogID
	No            int64 // 对外公开编号（类 QQ 号，迁移 0009）；0 = 未分配
	Name          string
	SiteURL       string
	Status        BlogStatus
	Origin        BlogOrigin // 收录来源（迁移 0012）；空串只可能来自未迁移库 / 手工构造
	Description   string     // 空 = 暂无简介
	IconURL       string     // 站点图标绝对地址；空 = 未解析 / 无图标（前端回落首字头像）
	BlogTags      string     // 自填博客标签，规范化后的逗号分隔纯文本（迁移 0016）；空 = 未填写
	LastSuccessAt int64      // 最近一次抓取成功（含无新文章）；0 = 未知
	CreatedAt     int64
	// ArchivedAt 非零表示该博客已归档（通常因账号注销）：旧文章保留可访问，
	// 但不再抓取更新，也不进入信息流与搜索。
	ArchivedAt int64
}

// BlogTagWindow 内聚合派生的博客维度 tag 不落库（F-03 §4），不在模型中体现。
// 注意区分：BlogTags 是**博客自填标签**（落库、迁移 0016），
// 与 F-03 由文章 tag 聚合派生的 tags[] 是两套数据，互不覆盖。
