// Command crawl 是组合根 B：装配同一套核心，跑一轮抓取后退出。
//
// 与 cmd/serve 的装配差异只有一处：**不注册发信 worker、不注入 Notifier**
//（F-11 / 结构 §7），因此 crawl 进程结构上不可能发起邮件 I/O。
// 由 systemd timer 每小时触发一次进程（选型 2.4）。
//
// 当前状态：rss 适配器（T-2.6，后端 B）尚未合入，抓取轮不在本骨架执行——
// 装配已就绪，B 合入后把 stub fetcher 换成 rss.New(...) 一行即可跑 RunRound
//（并发 20 / 单源 10s / 重试 1 次 / 25 分钟 deadline 由 T-2.5 实现）。
// 提前跑会往种子源写失败计数，故骨架期只装配不执行。
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"blogroam/adapter/outbound/clock"
	"blogroam/adapter/outbound/memory"
	"blogroam/adapter/outbound/sqlite"
	"blogroam/core/event"
	"blogroam/core/model"
	"blogroam/core/port"
	"blogroam/core/usecase/ingest"
	"blogroam/platform/config"
	"blogroam/platform/log"
)

// stubFetcher 是 rss 适配器（T-2.6）合入前的占位：组合根内的临时具体实现，
// 不进入任何 core 包。替换点：ingest.New(repo, rss.New(httpClient), bus, clk)。
type stubFetcher struct{}

// Fetch 实现 port.FeedFetcher：骨架期一律报「未接入」。
func (stubFetcher) Fetch(_ context.Context, _ *model.Source) (*port.FetchedFeed, error) {
	return nil, fmt.Errorf("rss 适配器未接入（T-2.6，后端 B）")
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "crawl: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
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

	// 装配纵切用例（组合根唯一知道具体实现的地方；T-2.6 合入后换 rss.New(httpClient)）。
	// repo 同时实现 SourceRepository 与 ArticleWriter（SQLite 同库）。
	ingest.New(repo, stubFetcher{}, repo, bus, clk)

	logger.Info("crawl_skeleton_noop",
		"feature", "T-1.1",
		"reason", "rss 适配器未接入（T-2.6）；装配完成，合入后一行换 fetcher 即可跑轮",
	)
	return nil
}
