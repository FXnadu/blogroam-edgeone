// Package ingest 承载抓取纵切：抓取 → 幂等入库 → 发布 ArticleDiscovered
// （结构 §9 最小纵切；F-09 / F-10）。
//
// 边界：本用例只依赖 core/port。单源抓取（IngestSource）是稳定原语；
// 一轮调度（RunRound）此处为顺序最小实现；worker pool / 全局 deadline /
// crawl_runs 留痕 / backlog 已由 T-2.5 的 adapter/inbound/crawlround 在
// IngestSource 之上实现（本包语义不变，结构 §3 铁律 3）。
package ingest

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"blogroam/core/event"
	"blogroam/core/model"
	"blogroam/core/port"
)

// UseCase 是抓取入库用例（组合根装配：ingest.New(sources, fetcher, articles, bus, clock)）。
type UseCase struct {
	sources  port.SourceRepository
	fetcher  port.FeedFetcher
	articles port.ArticleWriter
	bus      port.Publisher
	clock    port.Clock
	icons    port.IconStore
	// challenges 提供该博客的认领验证码；未注入则不筛验证文章。
	challenges port.ChallengeReader
}

// Option 是可选的装配能力（保持既有 New 调用兼容）。
type Option func(*UseCase)

// WithIconStore 启用站点图标持久化（迁移 0004；未注入则跳过图标同步）。
func WithIconStore(store port.IconStore) Option {
	return func(uc *UseCase) { uc.icons = store }
}

// WithClaimChallenges 启用「认领验证文章不入库」（F-05 / F-10）。
func WithClaimChallenges(reader port.ChallengeReader) Option {
	return func(uc *UseCase) { uc.challenges = reader }
}

// New 构造用例；手写装配，不引入 DI 框架（结构 §7）。
func New(sources port.SourceRepository, fetcher port.FeedFetcher, articles port.ArticleWriter, bus port.Publisher, clock port.Clock, opts ...Option) *UseCase {
	uc := &UseCase{
		sources:  sources,
		fetcher:  fetcher,
		articles: articles,
		bus:      bus,
		clock:    clock,
	}
	for _, opt := range opts {
		opt(uc)
	}
	return uc
}

// RunStats 是一轮抓取的统计（口径对齐 X-02 crawl_runs：sources_due / sources_ok /
// sources_failed / 新增文章数；304 跳过计数由 T-2.5 在调用侧补齐）。
type RunStats struct {
	Due         int // 本轮应抓源数
	OK          int // 抓取并入库成功（含无新文章）
	Failed      int // 抓取或入库失败（已 MarkFailure）
	NewArticles int // 新插入文章数
}

// IngestSource 抓取并入库单个源，返回该源新插入的文章数。
// 抓取失败返回 error（含 304 之外的一切失败），由调用方决定 MarkFailure 与否；
// 入库冲突（重复文章）不算失败，是幂等的正常路径（需求 4.4）。
func (uc *UseCase) IngestSource(ctx context.Context, s *model.Source) (int, error) {
	feed, err := uc.fetcher.Fetch(ctx, s)
	if err != nil {
		return 0, fmt.Errorf("fetch source %s: %w", s.ID, err)
	}
	if feed == nil || len(feed.Items) == 0 {
		uc.syncIcon(ctx, s, feed) // 304 或空 feed：无新文章，仍尽量补全图标
		return 0, nil             // 源视为健康
	}
	items := make([]*model.Article, 0, len(feed.Items))
	skip := uc.verificationMatcher(ctx, s)
	skipped := 0
	for i := range feed.Items {
		fi := feed.Items[i]
		if skip(fi.Title) {
			skipped++
			continue
		}
		items = append(items, &model.Article{
			BlogID:        model.BlogID(s.ID), // Source 与 Blog 是同一实体的两个视图（§4.1）
			GUID:          fi.GUID,
			URL:           fi.URL,
			NormalizedURL: fi.NormalizedURL,
			Title:         fi.Title,
			Author:        fi.Author,
			PublishedAt:   fi.PublishedAt,
			Summary:       fi.Summary,
			Tags:          fi.Tags,
		})
	}
	if skipped > 0 {
		// 只记条数不记标题：验证文章被挡是常态，日志要能证明过滤器在工作，
		// 没必要把源站文本抄进来。
		slog.InfoContext(ctx, "ingest_claim_challenge_articles_skipped",
			"feature", "F-05",
			"source_id", s.ID.String(),
			"skipped", skipped,
		)
	}
	if len(items) == 0 {
		uc.syncIcon(ctx, s, feed)
		return 0, nil // 整份 feed 只有验证文章：源仍视为健康
	}
	inserted, err := uc.articles.UpsertBatch(ctx, items)
	if err != nil {
		return 0, fmt.Errorf("upsert articles for source %s: %w", s.ID, err)
	}
	now := uc.clock.Now()
	for _, id := range inserted {
		// 订阅者只做进程内工作（结构 §8）；Publish 失败不判源失败，只留日志。
		e := event.ArticleDiscovered{
			ArticleID: string(id),
			SourceID:  s.ID.String(),
			At:        now,
		}
		if err := uc.bus.Publish(ctx, e); err != nil {
			slog.WarnContext(ctx, "ingest_event_publish_failed",
				"feature", "F-10",
				"source_id", s.ID.String(),
				"article_id", string(id),
				"error", err.Error(),
			)
		}
	}
	// 图标同步放在文章落库之后，并拥有独立预算（见 syncIcon）：
	// 首页解析慢不会挤占单源抓取超时，更不会把源判失败。
	uc.syncIcon(ctx, s, feed)
	return len(inserted), nil
}

// verificationMatcher 判定条目标题是不是本博客的认领验证文章（F-05 §4）。
// 包含口径与服务端归属验证完全对齐（同一 blog 的 challenge 整串出现在标题里）：
// 「能验过归属的标题」与「会被挡掉的标题」之间不能留缝，否则要么博主验不过、
// 要么验证文章漏进正文流。
//
// 读取失败一律放行：多展示一篇验证文章，也比把源判 abnormal 划算（F-07 的
// 失败计数会连带把博客从首页摘掉）。
func (uc *UseCase) verificationMatcher(ctx context.Context, s *model.Source) func(string) bool {
	none := func(string) bool { return false }
	if uc.challenges == nil {
		return none
	}
	tokens, err := uc.challenges.ListChallenges(ctx, s.ID.String())
	if err != nil {
		slog.WarnContext(ctx, "ingest_claim_challenge_lookup_failed",
			"feature", "F-05",
			"source_id", s.ID.String(),
			"error", err.Error(),
		)
		return none
	}
	if len(tokens) == 0 {
		return none
	}
	return func(title string) bool {
		for _, t := range tokens {
			if t != "" && strings.Contains(title, t) {
				return true
			}
		}
		return false
	}
}

// syncIcon 同步站点图标（迁移 0004）：feed 声明优先，缺失且库中为空时
// 由适配器解析首页；失败只记日志，绝不影响抓取结果。
func (uc *UseCase) syncIcon(ctx context.Context, s *model.Source, feed *port.FetchedFeed) {
	if uc.icons == nil {
		return
	}
	icon := ""
	if feed != nil {
		icon = feed.IconURL
	}
	if icon == "" && s.IconURL == "" {
		resolver, ok := uc.fetcher.(port.IconResolver)
		if !ok {
			return
		}
		// 解析与落库各自独立预算：图标是展示增强，既不占 10s 抓取预算，
		// 也不会因为首页慢而连兜底 URL 都写不进去。
		resolveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		resolved, err := resolver.ResolveIcon(resolveCtx, s)
		cancel()
		if err != nil {
			slog.DebugContext(ctx, "ingest_icon_resolve_failed",
				"feature", "F-01",
				"source_id", s.ID.String(),
				"error", err.Error(),
			)
			return
		}
		icon = resolved
	}
	if icon == "" || icon == s.IconURL {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := uc.icons.SaveIcon(saveCtx, s.ID, icon); err != nil {
		slog.WarnContext(ctx, "ingest_icon_save_failed",
			"feature", "F-01",
			"source_id", s.ID.String(),
			"error", err.Error(),
		)
	}
}

// RunRound 顺序执行一轮：ListDue → 逐源 IngestSource → 失败 MarkFailure。
// 单源异常不阻塞整轮（需求 4.4）；失败原因记录见 F-07（last_failure_reason 枚举化）。
func (uc *UseCase) RunRound(ctx context.Context, now time.Time, limit int) (RunStats, error) {
	due, err := uc.sources.ListDue(ctx, now, limit)
	if err != nil {
		return RunStats{}, fmt.Errorf("list due sources: %w", err)
	}
	stats := RunStats{Due: len(due)}
	for _, s := range due {
		select {
		case <-ctx.Done():
			return stats, ctx.Err() // 全局 deadline / 取消由调用方（T-2.5）设置
		default:
		}
		n, err := uc.IngestSource(ctx, s)
		if err != nil {
			stats.Failed++
			if mfErr := uc.sources.MarkFailure(ctx, s.ID, err); mfErr != nil {
				slog.WarnContext(ctx, "ingest_mark_failure_failed",
					"feature", "F-07",
					"source_id", s.ID.String(),
					"error", mfErr.Error(),
				)
			}
			slog.WarnContext(ctx, "ingest_source_failed",
				"feature", "F-09",
				"source_id", s.ID.String(),
				"error", err.Error(),
			)
			continue
		}
		stats.OK++
		stats.NewArticles += n
	}
	return stats, nil
}
