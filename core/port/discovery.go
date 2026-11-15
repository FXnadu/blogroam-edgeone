package port

// FeedCandidate 是自动重新发现的一个候选 feed 地址（F-07 F-6.3 / T-2.13）。
// From 取 "homepage_link" / "common_path"，优先级由 health 用例按出现顺序判定。
type FeedCandidate struct {
	URL  string
	From string
}

// FeedCheckResult 是入驻/加源自动检查的三项结果（F-06 F-5.2 / F-08 §4）。
// Reason 为枚举化的失败原因；三项全通过时为空串。
type FeedCheckResult struct {
	SiteReachable  bool
	FeedParseable  bool
	ArticleCount   int
	NormalizedFeed string
	Reason         string
}

// Passed 报告三项是否全通过（站点可达 / feed 可解析 / 至少 1 篇有效条目）。
// 这是「通过口径」的唯一定义处：入口层的即时提示与 submission 的入库
// 判定都委托本方法，避免两处三条件各写一份后漂移（F-06 F-5.2）。
func (r FeedCheckResult) Passed() bool {
	return r.SiteReachable && r.FeedParseable && r.ArticleCount > 0
}
