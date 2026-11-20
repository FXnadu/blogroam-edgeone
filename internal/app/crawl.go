package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"blogroam/adapter/inbound/crawlround"
	"blogroam/adapter/inbound/timer"
	"blogroam/adapter/outbound/clock"
	"blogroam/adapter/outbound/memory"
	"blogroam/adapter/outbound/rss"
	"blogroam/adapter/outbound/sqlite"
	"blogroam/core/event"
	"blogroam/core/usecase/health"
	"blogroam/core/usecase/ingest"
	"blogroam/core/usecase/notify"
	"blogroam/platform/config"
	"blogroam/platform/log"
)

// RunCrawl 是组合根 B：装配同一套核心，跑一轮抓取后退出。等价于改造前
// cmd/crawl 的 run()。
//
// 与 RunServe 的装配差异只有一处：**不注册发信 worker、不注入 port.Notifier**
// （F-11 / 结构 §7），因此 crawl 进程结构上不可能发起邮件 I/O。状态机产生的
// 通知只写 notification_outbox / notifications 两张表，由 serve 的后台 worker
// 异步消费。由 systemd timer 每小时触发一次进程（选型 2.4）。
func RunCrawl() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	logger := log.New("crawl", cfg.LogLevel)
	slog.SetDefault(logger)

	// ---- 装配（与 serve 同一套核心；差异：无 mailworker / Notifier）----
	db, err := sqlite.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open db %s: %w", cfg.DBPath, err)
	}
	defer db.Close()

	if ran, err := db.MigrateUp(context.Background(), cfg.MigrationsDir); err != nil {
		return fmt.Errorf("migrate up: %w", err)
	} else if len(ran) > 0 {
		logger.Info("db_migrated", "feature", "T-1.5", "applied", fmt.Sprint(ran))
	}

	clk := clock.New()
	repo := sqlite.NewRepository(db, clk)
	bus := memory.NewEventBus()

	_ = bus.Subscribe(event.ArticleDiscovered{}.Name(), func(ctx context.Context, e event.Event) error {
		if ad, ok := e.(event.ArticleDiscovered); ok {
			logger.Info("article_discovered", "feature", "F-10",
				"article_id", ad.ArticleID, "source_id", ad.SourceID)
		}
		return nil
	})

	// rss 适配器（T-2.6 / T-2.9 / T-2.10）：全站唯一外呼客户端。
	ua := cfg.CrawlUA
	if ua == "" {
		ua = rss.DefaultUserAgent
	}
	fetcher, err := rss.NewFetcher(rss.FetcherOptions{
		Client: rss.Options{UserAgent: ua, Timeout: cfg.CrawlTimeout, AllowedPorts: cfg.AllowedPorts, Logger: logger},
		// TIME_FUTURE_TOLERANCE / ALLOWED_PORTS（X-05 §1.2）：此前 rss 包
		// 有默认值但未接 config，属「半接线」；现由 platform/config 统一读取。
		FutureTolerance: cfg.TimeFutureTolerance,
		SummaryMaxChars: cfg.SummaryMaxChars, // 需求 F-1.2 = 200（X-05 SUMMARY_MAX_CHARS）
		Clock:           clk,
		Logger:          logger,
	})
	if err != nil {
		return fmt.Errorf("new rss fetcher: %w", err)
	}

	// 抓取纵切用例（结构 §7：ingest.New(sources, fetcher, articles, bus, clock)）。
	// 图标持久化随迁移 0004 接入：首次抓取时补全 blogs.icon_url。
	// 认领验证码筛除随 F-05 §4 接入：为验证归属而发的文章不入库、不上首页。
	uc := ingest.New(repo, fetcher, repo, bus, clk,
		ingest.WithIconStore(repo),
		ingest.WithClaimChallenges(sqlite.NewClaimStore(db)))

	// 通知入队（T-4.6 的源异常 / 恢复接入点）：notify.UseCase 只写
	// notification_outbox + notifications 表，不注入 port.Notifier，
	// 因此 crawl 侧没有发信 I/O（F-11 / 结构 §8）。
	outbox := sqlite.NewOutboxStore(db, clk)
	notices := notify.New(outbox, sqlite.NewNotificationStore(db), clk)

	// 源健康状态机 + 自动重新发现（T-2.12 / T-2.13）：与抓取共用同一个
	// rss.Client（F-09 §6 唯一外呼通道），候选生成与验证都过 SSRF 白名单。
	healthUC := health.New(repo, notices, bus, fetcher.Discoverer(),
		cfg.SourceFailureThreshold, clk)
	_ = bus.Subscribe(event.SourceBecameUnhealthy{}.Name(), func(ctx context.Context, e event.Event) error {
		if ev, ok := e.(event.SourceBecameUnhealthy); ok {
			logger.Info("source_became_unhealthy", "feature", "F-07",
				"source_id", ev.SourceID, "consecutive_failures", ev.ConsecutiveFailures)
		}
		return nil
	})
	_ = bus.Subscribe(event.SourceRecovered{}.Name(), func(ctx context.Context, e event.Event) error {
		if ev, ok := e.(event.SourceRecovered); ok {
			logger.Info("source_recovered", "feature", "F-07",
				"source_id", ev.SourceID, "discovered_from", ev.DiscoveredFrom)
		}
		return nil
	})

	// 轮执行器（T-2.5）：crawl_runs 留痕由 sqlite.CrawlRunStore 承担
	//（结构性实现 crawlround.RunLog）。
	runStore := sqlite.NewCrawlRunStore(db, clk)
	runner := crawlround.New(crawlround.Config{
		Concurrency: cfg.CrawlConcurrency,
		Timeout:     cfg.CrawlTimeout,
		Retries:     cfg.CrawlRetries,
		Deadline:    cfg.CrawlDeadline,
	}, uc, repo, runStore, fetcher, clk, logger,
		crawlround.WithValidators(fetcher, repo),
		crawlround.WithHealth(healthUC),
	)

	// SIGTERM/SIGINT 尽快收尾（systemd stop / 手动中断）。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 触发映射经 timer（结构 §4：本组合根保持纯装配；调度由 systemd timer 承担）。
	return timer.RunOnce(ctx, func(ctx context.Context) error {
		stats, err := runner.Run(ctx)
		if errors.Is(err, crawlround.ErrReentry) {
			// 防重入命中（E-09-01）：本轮直接退出，不视为失败。
			return nil
		}
		if err != nil {
			return err
		}
		fmt.Printf("crawl %s: due=%d ok=%d failed=%d skipped_304=%d new_articles=%d backlog=%d status=%s\n",
			stats.RunID, stats.Due, stats.OK, stats.Failed, stats.Skipped304,
			stats.NewArticles, len(stats.Backlog), stats.Status)
		return nil
	}, logger)
}
