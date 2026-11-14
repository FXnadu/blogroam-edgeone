package port

import (
	"context"

	"blogroam/core/model"
)

// FetchedItem 是一条解析后的文章元数据（抓取侧的领域形态）。
// RSS / Atom / JSON Feed 的格式差异在 adapter/outbound/rss 内消化（gofeed universal
// parser，T-2.6），进入 core 后只有这一种形态；时间兜底规则见 F-10 / T-2.7。
type FetchedItem struct {
	GUID          string // feed 条目 GUID；可空（去重键优先级见 X-02 C-06）
	URL           string // 源原样值，展示与跳转用
	NormalizedURL string // 适配层规范化后的去重回退键（C-06）
	Title         string
	Author        string
	PublishedAt   int64       // unix 秒；兜底后必有值
	Summary       string      // 纯文本、截断 200 字（F-1.2）；空 = 无摘要
	Tags          []model.Tag // 条目自带 category/tag，原样不归一（F-2.5）
}

// FetchedFeed 是一次抓取解析的结果。
type FetchedFeed struct {
	Items []FetchedItem
	// IconURL 是 feed 级站点图标（RSS channel image / Atom logo / JSON Feed
	// icon 的绝对地址）；空 = feed 未声明，由 IconResolver 回落到首页解析。
	IconURL string
}

// IconResolver 是站点图标的可选解析能力（由抓取适配器实现，结构 §4.1）。
// ingest 仅在 blogs.icon_url 为空且 feed 未声明图标时调用；错误由调用方忽略。
type IconResolver interface {
	ResolveIcon(ctx context.Context, s *model.Source) (string, error)
}

// FeedFetcher 是抓取+解析端口：输入源，输出领域形态的元数据。
// 生产实现在 adapter/outbound/rss（含 X-04 S-01 的共用 HTTP 客户端与 SSRF 白名单，
// T-2.6 / T-2.9 / T-2.10）；单测用 fake（结构 §10 指标 2）。
// 304（未更新）由实现以空 Items + nil error 表达（F-07 E-07-10：不计失败）。
type FeedFetcher interface {
	Fetch(ctx context.Context, s *model.Source) (*FetchedFeed, error)
}
