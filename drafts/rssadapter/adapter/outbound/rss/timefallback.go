package rss

import "time"

// timefallback.go 实现 F-10 §4「发布时间兜底规则」（任务 T-2.7 的
// 规则本体；调度归属 F-09，判定归属这里）：
//
//  1. PublishedParsed 存在且合法 → 采用；
//  2. 缺失 → 依次回落 UpdatedParsed → first_seen（本次抓取时间）；
//  3. 未来时间（超过容忍窗口，X-05 TIME_FUTURE_TOLERANCE，默认 24h）
//     → 回落 first_seen，避免首页出现「来自未来」的分组（F-01）；
//  4. 时区缺失 / 异常格式 → gofeed best-effort 已经给了结果，本层
//     统一以 time.Time 保存（落库转 unix 秒，X-02 §1.2）。
//
// 每次兜底都带回原因枚举（X-03 §4「解析时间兜底」warn 日志的载荷）。

// 兜底原因枚举（E-10-04 的机器可读形态）。
const (
	FallbackNone      = ""                    // published 正常采用
	FallbackUpdated   = "fallback_updated"    // published 缺失 → updated
	FallbackFirstSeen = "fallback_first_seen" // published/updated 均缺失 → 首见时间
	FallbackFuture    = "fallback_future"     // 未来时间 → 首见时间
)

// DefaultFutureTolerance 是「未来时间」容忍窗口默认值
// （X-05 §1.2 键 TIME_FUTURE_TOLERANCE）。
const DefaultFutureTolerance = 24 * time.Hour

// ResolvePublished 按 F-10 §4 的顺序兜底。now 即 first_seen 语义
// （正式系统里来自 clock 端口；草稿由调用方传入，测试传固定值）。
func ResolvePublished(published, updated, now time.Time, futureTolerance time.Duration) (time.Time, string) {
	if futureTolerance <= 0 {
		futureTolerance = DefaultFutureTolerance
	}
	// 被采纳的时间若落在未来容忍窗口之外，一律回落 first_seen（规则 3）。
	if !published.IsZero() {
		if published.After(now.Add(futureTolerance)) {
			return now, FallbackFuture
		}
		return published, FallbackNone // 规则 1：合法发布时间
	}
	if !updated.IsZero() {
		if updated.After(now.Add(futureTolerance)) {
			return now, FallbackFuture
		}
		return updated, FallbackUpdated // 规则 2：回落 updated
	}
	return now, FallbackFirstSeen // 规则 2 尽头：回落 first_seen
}
