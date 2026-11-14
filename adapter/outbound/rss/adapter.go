package rss

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"blogroam/core/model"
	"blogroam/core/port"
)

// adapter.go 把 T-2.6 / T-2.9 / T-2.10 的实现接到 A 冻结的 port.FeedFetcher 上
//（core/port/fetcher.go：输入 *model.Source，输出 port.FetchedFeed）。
//
// 端口语义对照：
//   - 304（未更新）→ 空 Items + nil error（F-07 E-07-10：不计失败）；
//   - 200 且解析出 0 篇有效条目 → ErrNoValidItems（E-10-13：空 feed 不算健康）；
//   - 其余失败原样上抛，由调用方（ingest / crawl 轮）决定 MarkFailure。

// Fetcher 实现 port.FeedFetcher；组合根装配：
//
//	fetcher, err := rss.NewFetcher(rss.FetcherOptions{...})
//	uc := ingest.New(repo, fetcher, repo, bus, clk)
type Fetcher struct {
	client          *Client
	summaryMaxChars int
	futureTolerance time.Duration
	clock           port.Clock
	log             *slog.Logger

	// notModified 记录每个源最近一次 Fetch 是否 304，供 crawl 轮统计
	// skipped_304（F-09 §4）。仅在单轮进程内有意义（crawl 是一次性进程，
	// 选型 2.4）；不需要跨源顺序，只做并发安全的按源记录。
	mu          sync.Mutex
	notModified map[model.SourceID]bool
	validators  map[model.SourceID]Validators // 本轮响应验证器，供 crawl 轮持久化（T-2.9 剩余）
}

// FetcherOptions 是 NewFetcher 的参数。零值字段取默认值（口径回溯总纲：
// 摘要 200 字 / 容忍窗口 24h / 单源 10s，见 doc.go）。
type FetcherOptions struct {
	// Client 是 HTTP 策略参数（T-2.9 / T-2.10）。
	Client Options
	// SummaryMaxChars 默认 200（需求 F-1.2；X-05 键 SUMMARY_MAX_CHARS）。
	SummaryMaxChars int
	// FutureTolerance 默认 24h（X-05 键 TIME_FUTURE_TOLERANCE）。
	FutureTolerance time.Duration
	// Clock 供发布时间兜底的 first_seen 语义；nil = 系统时钟
	//（组合根应注入 adapter/outbound/clock 便于测试）。
	Clock port.Clock
	// Logger 结构化日志（X-03 §3）；nil = slog.Default()。
	Logger *slog.Logger
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

// NewFetcher 构造端口实现。
func NewFetcher(opts FetcherOptions) (*Fetcher, error) {
	if opts.SummaryMaxChars <= 0 {
		opts.SummaryMaxChars = DefaultSummaryMaxChars
	}
	if opts.FutureTolerance <= 0 {
		opts.FutureTolerance = DefaultFutureTolerance
	}
	if opts.Clock == nil {
		opts.Clock = systemClock{}
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Client.Logger == nil {
		opts.Client.Logger = opts.Logger
	}
	client, err := NewClient(opts.Client)
	if err != nil {
		return nil, err
	}
	return &Fetcher{
		client:          client,
		summaryMaxChars: opts.SummaryMaxChars,
		futureTolerance: opts.FutureTolerance,
		clock:           opts.Clock,
		log:             opts.Logger,
		notModified:     make(map[model.SourceID]bool),
		validators:      make(map[model.SourceID]Validators),
	}, nil
}

// Fetch 抓取并解析一个源（port.FeedFetcher）。
func (f *Fetcher) Fetch(ctx context.Context, s *model.Source) (*port.FetchedFeed, error) {
	// 验证器由 Source 携带（迁移 0003 blogs.etag / last_modified，T-2.9 剩余）：
	// 上一轮的值在这里组装成条件请求；本轮响应值由 ValidatorsOf 交还调用方持久化。
	v := Validators{ETag: s.ETag, LastModified: s.LastModified}
	res, err := f.client.Fetch(ctx, s.FeedURL, v)
	f.recordNotModified(s.ID, err == nil && res != nil && res.NotModified)
	if err != nil {
		return nil, err
	}
	// 304 时 Client 沿用传入值；200 时取本轮响应头（可能为空，表示源不再提供验证器）。
	f.recordValidators(s.ID, Validators{ETag: res.ETag, LastModified: res.LastModified})
	if res.NotModified {
		return &port.FetchedFeed{}, nil // 304：空 Items + nil error（E-09-09）
	}

	pr, err := Parse(res.Body, ParseOptions{
		SummaryMaxChars: f.summaryMaxChars,
		Now:             f.clock.Now(),
		FutureTolerance: f.futureTolerance,
		Guard:           f.client.Guard(), // 条目 URL 内网字面量检查（E-10-03）
	})
	if err != nil {
		return nil, err // ErrParseFeed（E-10-01）/ ErrNoValidItems（E-10-13）
	}

	items := make([]port.FetchedItem, 0, len(pr.Items))
	for i := range pr.Items {
		a := pr.Items[i]
		if a.PublishedFrom != "" {
			// X-03 §4 必记事件：解析时间兜底（E-10-04）
			f.log.Warn("parse_time_fallback",
				"feature", "F-10",
				"source_id", s.ID.String(),
				"reason", a.PublishedFrom,
			)
		}
		tags := make([]model.Tag, len(a.Tags))
		for j, t := range a.Tags {
			tags[j] = model.Tag(t)
		}
		items = append(items, port.FetchedItem{
			GUID:          a.GUID,
			URL:           a.URL,
			NormalizedURL: a.NormalizedURL,
			Title:         a.Title,
			Author:        a.Author,
			PublishedAt:   a.PublishedAt.Unix(), // X-02 §1.2：unix 秒
			Summary:       a.Summary,
			Tags:          tags,
		})
	}
	return &port.FetchedFeed{Items: items, IconURL: pr.Feed.IconURL}, nil
}

// WasNotModified 报告该源最近一次 Fetch 是否命中 304。
// crawl 轮统计 skipped_304 用（F-09 §4）；无需调用方加锁。
func (f *Fetcher) WasNotModified(id model.SourceID) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.notModified[id]
}

func (f *Fetcher) recordNotModified(id model.SourceID, ok bool) {
	f.mu.Lock()
	f.notModified[id] = ok
	f.mu.Unlock()
}

// ValidatorsOf 返回该源最近一次 Fetch 得到的验证器（T-2.9 剩余）。
// crawlround 通过结构性接口读取后调 Repository.SaveValidators 落库；
// 本包不反向依赖 inbound（结构 §5）。
func (f *Fetcher) ValidatorsOf(id model.SourceID) (etag, lastModified string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.validators[id]
	return v.ETag, v.LastModified
}

func (f *Fetcher) recordValidators(id model.SourceID, v Validators) {
	f.mu.Lock()
	f.validators[id] = v
	f.mu.Unlock()
}
