// Command serve 是组合根 A：装配全部适配器与用例，启动 HTTP 服务与后台发信 worker。
//
// 装配口径（结构 §7）：手写装配，不引入 DI 框架；发信 worker 只在本组合根注册
//（T-2.4，B 实现 mailadapter 后接入；crawl 侧结构上不可能发起邮件 I/O）。
// 数据库迁移在启动时自动推进（幂等加锁，X-05 MIGRATIONS_DIR）。
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	httpapi "blogroam/adapter/inbound/http"
	"blogroam/adapter/outbound/clock"
	"blogroam/adapter/outbound/memory"
	"blogroam/adapter/outbound/sqlite"
	"blogroam/core/event"
	"blogroam/core/port"
	"blogroam/core/usecase/feed"
	"blogroam/platform/config"
	"blogroam/platform/log"
)

func main() {
	if err := run(); err != nil {
		// 配置或启动失败时结构化日志可能不可用，回落 stderr 一行。
		fmt.Fprintf(os.Stderr, "serve: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	logger := log.New("serve", cfg.LogLevel)
	slog.SetDefault(logger)

	// ---- 装配（T-1.3：手写，唯一知道全部具体实现的地方）----
	db, err := sqlite.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open db %s: %w", cfg.DBPath, err)
	}
	defer db.Close()

	ran, err := db.MigrateUp(context.Background(), cfg.MigrationsDir)
	if err != nil {
		return fmt.Errorf("migrate up: %w", err)
	}
	logger.Info("db_migrated", "feature", "T-1.5", "db_path", cfg.DBPath, "applied", fmt.Sprint(ran))

	clk := clock.New()
	repo := sqlite.NewRepository(db, clk)
	bus := memory.NewEventBus()

	// 信息流用例（纵切的读侧；httpapi 注入随 T-3.1 扩展签名）。
	// 启动时做一次读路径自检：DB 打不开 / 查询异常当场失败，不带病服务。
	feedUC := feed.New(repo)
	if _, err := feedUC.List(context.Background(), port.FeedQuery{Limit: 1}); err != nil {
		return fmt.Errorf("feed read path check: %w", err)
	}
	logger.Info("serve_read_path_ready", "feature", "T-1.2")

	// 事件订阅（结构 §8：订阅者只做进程内、无网络 I/O 的工作）。
	// 新增订阅 = 在组合根加一行，core 现有包零改动（T-1.3 完成条件）。
	// 后续接入：notify.OnSourceUnhealthy(outbox)（T-4.6）、feed 缓存失效（T-3.6）。
	_ = bus.Subscribe(event.ArticleDiscovered{}.Name(), func(ctx context.Context, e event.Event) error {
		if ad, ok := e.(event.ArticleDiscovered); ok {
			logger.Info("article_discovered", "feature", "F-10",
				"article_id", ad.ArticleID, "source_id", ad.SourceID)
		}
		return nil
	})

	// 用例注入 httpapi 随 T-3.x（B 的读 API）扩展签名：
	//   feedUC := feed.New(repo); api := httpapi.New(feedUC, ...)
	handler := httpapi.New()

	srv := &http.Server{
		Addr:              ":" + cfg.HTTPPort,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("serve_http_listening", "feature", "T-1.6", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("serve_shutdown_error", "error", err.Error())
	}
	logger.Info("serve_stop")
	return nil
}
