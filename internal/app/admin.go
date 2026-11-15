package app

import (
	"context"
	"fmt"
	"log/slog"

	"blogroam/adapter/inbound/cli"
	"blogroam/adapter/outbound/clock"
	"blogroam/adapter/outbound/rss"
	"blogroam/adapter/outbound/sqlite"
	"blogroam/core/usecase/health"
	"blogroam/platform/config"
	"blogroam/platform/idgen"
	"blogroam/platform/log"
)

// RunAdmin 是运维命令入口的装配（复用 serve / crawl 的同一套装配，不引入第三个
// 组合根、不引入新边界，结构 §4 / §9）。等价于改造前 cmd/admin 的 run()。
//
// args 即「子命令 + 其参数」（等价于独立二进制 cmd/admin 的 os.Args[1:]，也等价
// 于统一入口 cmd/blogfeed 透传的 os.Args[1:]）。命令的解析与执行在
// adapter/inbound/cli；本函数只做装配：配置、结构化日志、数据库、URL 守卫、
// id/时钟，把具体实现注入 cli.Deps 后调 cli.Run——组合根不写业务逻辑。
func RunAdmin(args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	logger := log.New("admin", cfg.LogLevel)
	slog.SetDefault(logger)
	ctx := context.Background()

	// 三个子命令共用同一套装配。
	db, err := sqlite.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("open db: %w", err)
	}
	defer db.Close()

	// X-05 MIGRATIONS_DIR：三子命令启动自动推进（幂等）。
	// migrate 子命令除外——down 之后不能被启动逻辑重新推上去。
	if len(args) == 0 || args[0] != "migrate" {
		if _, err := db.MigrateUp(ctx, cfg.MigrationsDir); err != nil {
			return fmt.Errorf("migrate up: %w", err)
		}
	}

	clk := clock.New()
	repo := sqlite.NewRepository(db, clk)

	// T-5.5 剩余五个子命令共用与 crawl 同源的外呼客户端：feed 即时验证、
	// 异常源重试与自动发现都走唯一 rss.Client（F-09 §6 / X-04 S-01）。
	// admin 是一次性命令，不注册发信 worker，故 health 用例的 notices / bus 传 nil。
	ua := cfg.CrawlUA
	if ua == "" {
		ua = rss.DefaultUserAgent
	}
	fetcher, err := rss.NewFetcher(rss.FetcherOptions{
		Client:          rss.Options{UserAgent: ua, Timeout: cfg.CrawlTimeout, AllowedPorts: cfg.AllowedPorts, Logger: logger},
		FutureTolerance: cfg.TimeFutureTolerance, // X-05 TIME_FUTURE_TOLERANCE
		SummaryMaxChars: cfg.SummaryMaxChars,
		Clock:           clk,
		Logger:          logger,
	})
	if err != nil {
		return fmt.Errorf("new rss fetcher: %w", err)
	}
	disc := fetcher.Discoverer()
	healthUC := health.New(repo, nil, nil, disc, cfg.SourceFailureThreshold, clk)

	return cli.Run(ctx, args, cli.Deps{
		MigrationsDir:       cfg.MigrationsDir,
		BackupRetentionDays: cfg.BackupRetentionDays,
		Logger:              logger,
		DB:                  db,   // sqlite.DB 满足 cli.Migrator
		Sources:             repo, // 满足 cli.SourceStore
		Guard:               rssGuard{allowedPorts: cfg.AllowedPorts},
		NewID:               idgen.New,
		Now:                 clk.Now,
		Health:              healthUC, // 满足 cli.HealthOps
		Verifier:            disc,     // 满足 cli.FeedVerifier
		Admin:               repo,     // 满足 cli.AdminStore
	})
}

// rssGuard 把 rss 包的 SSRF 白名单与 URL 规范化适配为 cli.URLGuard
// （X-04 S-01：校验在写入前发生；feed 外呼地址必须过白名单）。
// 端口白名单与抓取侧同源（X-05 ALLOWED_PORTS），避免 CLI 与 crawl 口径漂移。
type rssGuard struct{ allowedPorts []int }

func (g rssGuard) NormalizeFeedURL(raw string) (string, error) {
	var opts []rss.GuardOption
	if len(g.allowedPorts) > 0 {
		opts = append(opts, rss.WithAllowedPorts(g.allowedPorts))
	}
	if _, err := rss.NewGuard(opts...).CheckRawURL(raw); err != nil {
		return "", err
	}
	return rss.NormalizeURL(raw)
}

func (rssGuard) NormalizeSiteURL(raw string) (string, error) {
	return rss.NormalizeURL(raw) // site_url 不外呼，仅规范化
}
