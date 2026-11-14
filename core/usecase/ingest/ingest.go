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
}

// New 构造用例；手写装配，不引入 DI 框架（结构 §7）。
func New(sources port.SourceRepository, fetcher port.FeedFetcher, articles port.ArticleWriter, bus port.Publisher, clock port.Clock) *UseCase {
	return &UseCase{
		sources:  sources,
		fetcher:  fetcher,
		articles: articles,
		bus:      bus,
		clock:    clock,
	}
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
		return 0, nil // 304 或空 feed：无新文章，源视为健康
	}
	items := make([]*model.Article, 0, len(feed.Items))
	for i := range feed.Items {
		fi := feed.Items[i]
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
	return len(inserted), nil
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
