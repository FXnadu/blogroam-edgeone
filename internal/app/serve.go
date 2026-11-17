// Package app 集中三个组合根的装配，供统一入口 cmd/blogfeed 与三个独立二进制
// cmd/serve、cmd/crawl、cmd/admin 共用，避免把同一套手写装配复制三份。
//
// 依赖口径（结构 §2 / §7）：本包是唯一的装配层，可 import 一切；core 仍只依赖
// 标准库与 core 内部，零框架、零 DI 框架。三个 Run* 分别等价于改造前三个
// cmd 组合根的 run()，行为一一保留：
//   - RunServe：起 HTTP + 后台发信 worker + API 响应缓存，启动自动 MigrateUp；
//   - RunCrawl：跑一轮抓取后退出，不注册发信 worker、不注入 Notifier；
//   - RunAdmin：对 migrate 子命令不自动 MigrateUp（down 后不被重新推上去）。
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	httpapi "blogroam/adapter/inbound/http"
	"blogroam/adapter/outbound/clock"
	"blogroam/adapter/outbound/mail"
	"blogroam/adapter/outbound/memory"
	"blogroam/adapter/outbound/oauth"
	"blogroam/adapter/outbound/rss"
	"blogroam/adapter/outbound/sqlite"
	"blogroam/core/event"
	"blogroam/core/model"
	"blogroam/core/port"
	"blogroam/core/usecase/account"
	"blogroam/core/usecase/claim"
	"blogroam/core/usecase/directory"
	"blogroam/core/usecase/feed"
	"blogroam/core/usecase/feedback"
	"blogroam/core/usecase/follow"
	"blogroam/core/usecase/health"
	"blogroam/core/usecase/notify"
	"blogroam/core/usecase/relation"
	"blogroam/core/usecase/search"
	"blogroam/core/usecase/submission"
	"blogroam/platform/config"
	"blogroam/platform/idgen"
	"blogroam/platform/log"
)

// RunServe 是组合根 A：装配全部适配器与用例，启动 HTTP 服务、后台发信 worker
// 与 API 响应缓存。等价于改造前 cmd/serve 的 run()。
//
// 装配口径（结构 §7）：手写装配，不引入 DI 框架；**发信 worker 只在本组合根
// 注册**（T-2.4 / F-11；crawl 侧结构上不可能发起邮件 I/O）。数据库迁移在
// 启动时自动推进（幂等加锁，X-05 MIGRATIONS_DIR）。
func RunServe() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	// 生产模式启动前校验必填项：PUBLIC_BASE_URL / OAuth 三项 / COOKIE_SECURE / SMTP。
	// development 由 APP_ENV=development 显式豁免；配错时宁可起不来，也不要带着
	// 收不到验证码或回调地址错误的配置上线。
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("validate config: %w", err)
	}
	logger := log.New("serve", cfg.LogLevel)
	slog.SetDefault(logger)

	// 提前建 signal ctx：worker 与轮询器随进程退出取消。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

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
	// 读路径窗口与目录派生 tag 参数全部从 config 注入
	//（T-3.1 / T-3.3：FEED_WINDOW_DAYS / SEARCH_SINCE；F-03：BLOG_TAG_*）。
	repo := sqlite.NewRepository(db, clk,
		sqlite.WithFeedWindowDays(cfg.FeedWindowDays),
		sqlite.WithFeedMaxPerBlogPerDay(cfg.FeedMaxPerBlogPerDay),
		sqlite.WithSearchSinceDays(cfg.SearchSinceDays),
		sqlite.WithBlogTagParams(cfg.BlogTagWindowDays, cfg.BlogTagLimit, cfg.BlogTagAggSample),
	)
	bus := memory.NewEventBus()
	outbox := sqlite.NewOutboxStore(db, clk) // port.OutboxWriter（F-11）
	runStore := sqlite.NewCrawlRunStore(db, clk)

	// ---- T-2.1~T-2.3：认证（账号 / session / role）----
	// 邮件实际发送由下方 worker 完成；这里把 notify.UseCase 作为
	// port.OutboxWriter 注入 account.UseCase（F-04 §7 / F-11），
	// 魔法链接申请只写 notification_outbox，不发网络请求。
	accountStore := sqlite.NewAccountStore(db)
	githubClient := oauth.New(cfg.OAuthClientID, cfg.OAuthClientSecret, cfg.OAuthRedirectURI)
	notifyUC := notify.New(outbox, sqlite.NewNotificationStore(db), clk)
	accountUC := account.New(accountStore, githubClient, notifyUC, clk, account.Config{
		MagicLinkTTL:   cfg.MagicLinkTTL,
		OAuthStateTTL:  cfg.OAuthStateTTL,
		SessionTTLDays: cfg.SessionTTLDays,
		CookieSecure:   cfg.CookieSecure,
		PublicBaseURL:  cfg.PublicBaseURL,
	})
	logger.Info("serve_auth_ready", "feature", "F-04",
		"oauth_configured", githubClient.Configured(), "cookie_secure", cfg.CookieSecure)

	// 读路径用例（T-3.1 / T-3.3 / T-3.4，B）。
	feedUC := feed.New(repo)
	searchUC := search.New(repo)
	dirUC := directory.New(repo)
	// 启动时做一次读路径自检：DB 打不开 / 查询异常当场失败，不带病服务。
	if _, err := feedUC.List(context.Background(), port.FeedQuery{Limit: 1}); err != nil {
		return fmt.Errorf("feed read path check: %w", err)
	}
	logger.Info("serve_read_path_ready", "feature", "T-1.2")

	// ---- T-4.x / T-5.1：认领 / 入驻 / 源健康 / 管理端 ----
	// 全站唯一外呼客户端（F-09 §6 / F-06 §6「不得单独实现一份」）：serve
	// 进程内的入驻自动检查、认领验证、feed 自改 / 重试共用同一个
	// *rss.Client，SSRF 白名单、UA、超时、重定向上限全部继承。
	ua := cfg.CrawlUA
	if ua == "" {
		ua = rss.DefaultUserAgent
	}
	sharedClient, err := rss.NewClient(rss.Options{
		UserAgent: ua, Timeout: cfg.CrawlTimeout, AllowedPorts: cfg.AllowedPorts, Logger: logger,
	})
	if err != nil {
		return fmt.Errorf("new rss client: %w", err)
	}
	probe := &feedProbe{client: sharedClient, repo: repo, log: logger}

	claimStore := sqlite.NewClaimStore(db)
	submissionStore := sqlite.NewSubmissionStore(db)
	claimUC := claim.New(claimStore, probe, notifyUC, idgen.New, clk)
	submissionUC := submission.New(submissionStore, probe, probe, notifyUC, idgen.New, clk)
	healthUC := health.New(repo, notifyUC, bus, probe, cfg.SourceFailureThreshold, clk)
	// F-13 / F-14：关注与隐藏共用同一张 user_blog_states（C-16），因此两个
	// 用例注入同一个 repo；写操作在仓储层收敛到同一对 SetState / ClearState。
	followUC := follow.New(repo, follow.Config{MaxFollowing: cfg.FollowMaxCount})
	blocksUC := relation.New(repo, relation.Config{MaxBlocked: cfg.BlockMaxCount})
	// F-15 问题反馈：不建业务表，一条反馈 = 一条 kind=bug_report 的 outbox，
	// 由下方 worker 投到站方邮箱（FEEDBACK_TO_EMAIL）。入队仍只走 notifyUC
	// （结构 §8：用例不碰 SMTP）。
	feedbackUC := feedback.New(notifyUC, cfg.FeedbackTo, idgen.New, clk)
	// T-4.4：认领定期复查。调度只在常驻的 serve 进程注册（与发信 worker 同
	// 模式），crawl 是一次性抓取进程、不持有认领用例，结构与 F-09 不冲突。
	claimReviewer := claim.NewReviewer(claimStore, probe, notifyUC, clk).
		WithMissLimit(cfg.ClaimMissThreshold)
	go runClaimReviewLoop(ctx, claimReviewer, cfg.ClaimReviewInterval, logger)
	logger.Info("serve_claim_submission_health_ready", "feature", "T-4.x/T-5.1")

	// F-04 v0.13：注销冷静期执行循环。用户申请注销后账号进入 7 天冷静期，
	// 到期由该循环逐个执行真正匿名化（DeleteAccountData）。
	go runDeletionExecutionLoop(ctx, accountUC, cfg.DeletionScanInterval, logger)

	// X-02 §7：一次性凭证与终态会话的保留期清理。TTL 一直是逻辑判定，行本身
	// 不随之消失；没有这一步，magic_links / oauth_states / sessions 只增不删，
	// 按邮箱查候选凭证行（ConsumeMagicLinkByCode）会随年限越来越慢。
	go runAuthPurgeLoop(ctx, accountStore, cfg.AuthPurgeInterval,
		time.Duration(cfg.AuthRetentionDays)*24*time.Hour, logger)

	// 事件订阅（结构 §8：订阅者只做进程内、无网络 I/O 的工作）。
	// 新增订阅 = 在组合根加一行，core 现有包零改动（T-1.3 完成条件）。
	// 后续接入：notify.OnSourceUnhealthy(outbox)（T-4.6）。
	_ = bus.Subscribe(event.ArticleDiscovered{}.Name(), func(ctx context.Context, e event.Event) error {
		if ad, ok := e.(event.ArticleDiscovered); ok {
			logger.Info("article_discovered", "feature", "F-10",
				"article_id", ad.ArticleID, "source_id", ad.SourceID)
		}
		return nil
	})

	// ---- T-2.4：后台发信 worker（只在 serve 注册；crawl 不注入 Notifier）。
	// Q-09 落地（2026-11-14）：SMTP 凭据齐备（SMTP_HOST/USERNAME/PASSWORD）即走
	// 真实发信（wneessen/go-mail，选型 2.5；user:<id> 收件人经 accountStore
	// 解析邮箱，纯 GitHub 账号自动跳过邮件、站内提示照常）。
	// 生产模式未配置 SMTP 已在 Validate 阶段拒绝启动；这里仅 development 允许
	// LogNotifier，且它会把消息返回为「未投递」，worker 不会记成 sent。
	var notifier port.Notifier
	switch {
	case cfg.SmtpConfigured():
		smtpNotifier, err := mail.NewSmtpNotifier(mail.SmtpOptions{
			Host: cfg.SmtpHost, Port: cfg.SmtpPort,
			Username: cfg.SmtpUsername, Password: cfg.SmtpPassword,
			From: cfg.SmtpFrom, FromName: cfg.SmtpFromName,
			MagicLinkTTL: cfg.MagicLinkTTL, Resolver: accountStore,
			Logger: logger,
		})
		if err != nil {
			return fmt.Errorf("new smtp notifier: %w", err)
		}
		notifier = smtpNotifier
		fromAddr := cfg.SmtpFrom
		if fromAddr == "" {
			fromAddr = cfg.SmtpUsername // SmtpNotifier 内部同一回落口径
		}
		logger.Info("mail_smtp_enabled", "feature", "F-11",
			"host", cfg.SmtpHost, "port", cfg.SmtpPort, "from", fromAddr)
	case cfg.IsProduction():
		// 正常不会走到这里（Validate 已拦截）；保留兜底，防止将来改装配顺序
		// 时又把生产环境的邮件静默降级成日志模式。
		return errors.New("SMTP 未配置：生产模式必须设置 SMTP_HOST / SMTP_USERNAME / SMTP_PASSWORD")
	default:
		notifier = mail.NewLogNotifier(logger)
		logger.Warn("mail_log_mode_enabled", "feature", "F-11",
			"hint", "APP_ENV=development 且未配置 SMTP：邮件不会真实投递，outbox 将记为未投递")
	}
	go mail.RunWorker(ctx, outbox, notifier, mail.WorkerOptions{
		ScanInterval: cfg.OutboxScanInterval,
		RetryMax:     cfg.OutboxRetryMax,
		BackoffBase:  cfg.OutboxBackoffBase,
		Retention:    time.Duration(cfg.OutboxRetentionDays) * 24 * time.Hour,
	}, logger)

	// ---- T-3.6：API 响应缓存（F-12；serve 进程持有，crawl 不持有）。
	apiCache := memory.NewCache(cfg.APICacheMaxEntries, cfg.APICacheMaxBytes, cfg.APICacheTTL)
	go pollFinishedRuns(ctx, runStore, apiCache, logger)

	// 读 API 注入（T-3.x，B）：三个用例 + X-01 §3 约束 + 缓存（值来自 config）。
	handler := httpapi.New(httpapi.Deps{
		Feed:      feedUC,
		Search:    searchUC,
		Directory: dirUC,
		Account:   accountUC,
		Options: httpapi.Options{
			DefaultLimit: cfg.PageSize,
			MaxLimit:     cfg.MaxPageSize,
			MinQueryLen:  2,
			MaxQueryLen:  50,
		},
		Cache: apiCache,
		// T-4.x / T-5.1：注入新用例 / 存储后，server.go 才注册对应端点
		// （骨架 Deps{} 仍保持 501 + taskHints，既有测试口径不变）。
		Claims:      claimUC,
		Submissions: submissionUC,
		Notify:      notifyUC,
		Health:      healthUC,
		Admin:       repo,
		FeedCheck:   probe,
		Clock:       clk,
		Follow:      followUC,
		Blocks:      blocksUC,
		Feedback:    feedbackUC,
		// T-3.3 剩余 / X-04：四档限流 + 单 IP 总量闸（X-01 §3 v1.16）+ 写操作同源校验。
		// 反代后浏览器 Origin 是公共域名，故把 PUBLIC_BASE_URL 登记为额外可信来源。
		Security: httpapi.SecurityConfig{
			Enabled:        true,
			Strict:         cfg.RateLimitStrict,
			Search:         cfg.RateLimitSearch,
			Medium:         cfg.RateLimitMedium,
			Loose:          cfg.RateLimitLoose,
			IPAggregate:    cfg.RateLimitIPAggregate,
			TrustedOrigins: []string{cfg.PublicBaseURL},
		},
	})

	// 超时基线：只设 ReadHeaderTimeout 时，慢请求体 / 慢响应 / 长空闲连接
	// 都可以无限占用 goroutine 与 fd。Caddy 反代下本体只处理短 API 请求，
	// 故取 15s / 30s / 60s；若有长轮询端点，需要单独路由而非整体调大。
	srv := &http.Server{
		// 默认只绑 127.0.0.1（cfg.HTTPHost）：直接监听 0.0.0.0 会让公网
		// 绕过 Caddy 直连后端，XFF 清洗 / HTTPS / 安全响应头一并失效。
		Addr:              net.JoinHostPort(cfg.HTTPHost, cfg.HTTPPort),
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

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

// runClaimReviewLoop 周期性重验已认领博客的验证码（F-05 / T-4.4）。
// 首次执行等一个间隔，避免启动瞬间对全部博客发起外呼；单轮失败只记日志，
// 下一轮照常重试（与 mail worker / 缓存失效轮询同一套退出语义）。
func runClaimReviewLoop(ctx context.Context, r *claim.Reviewer, interval time.Duration, logger *slog.Logger) {
	if r == nil {
		return
	}
	if interval <= 0 {
		interval = config.DefaultClaimReviewInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			checked, revoked, err := r.Review(ctx, 200)
			if err != nil {
				logger.Warn("claim_review_failed", "feature", "F-05", "error", err.Error())
				continue
			}
			logger.Info("claim_review_finished", "feature", "F-05",
				"checked", checked, "revoked", revoked)
		}
	}
}

// runDeletionExecutionLoop 周期性执行已到期的注销（F-04 v0.13 冷静期）。
// 每轮调用 accountUC.ExecuteScheduledDeletions，逐个匿名化到期账号。
// 单轮失败只记日志，下一轮重试（与 claim review / mail worker 同语义）。
func runDeletionExecutionLoop(ctx context.Context, uc *account.UseCase, interval time.Duration, logger *slog.Logger) {
	if interval <= 0 {
		interval = config.DefaultDeletionScanInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			done, err := uc.ExecuteScheduledDeletions(ctx, time.Now().Unix())
			if err != nil {
				logger.Warn("account_deletion_scan_failed", "feature", "F-04", "error", err.Error())
				continue
			}
			if done > 0 {
				logger.Info("account_deletion_exec_finished", "feature", "F-04", "deleted", done)
			}
		}
	}
}

// runAuthPurgeLoop 周期性删除过了保留期的会话与一次性凭证行（X-02 §7）。
// 每轮调 AccountStore.PurgeExpired，cutoff = now - retention。单轮失败只记
// 日志、下一轮重试（与 claim review / 注销执行循环同语义）。
// 首扫等一个间隔再做：这三张表的删除没有时效要求，不必占启动窗口。
func runAuthPurgeLoop(ctx context.Context, store *sqlite.AccountStore,
	interval, retention time.Duration, logger *slog.Logger) {
	if interval <= 0 {
		interval = config.DefaultAuthPurgeInterval
	}
	if retention <= 0 {
		retention = time.Duration(config.DefaultAuthRetentionDays) * 24 * time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cutoff := time.Now().Add(-retention).Unix()
			rows, err := store.PurgeExpired(ctx, cutoff)
			if err != nil {
				// 停机时正在跑的这一轮会以 context.Canceled 收场，不是故障
				// （与 mail worker 的 sweep 同口径）。
				if !errors.Is(err, context.Canceled) {
					logger.Warn("auth_purge_failed", "feature", "F-04", "error", err.Error())
				}
				continue
			}
			if rows.Sessions+rows.MagicLinks+rows.OAuthStates > 0 {
				logger.Info("auth_purge_finished", "feature", "F-04",
					"sessions", rows.Sessions, "magic_links", rows.MagicLinks,
					"oauth_states", rows.OAuthStates)
			}
		}
	}
}

// pollFinishedRuns 每 5 秒轮询 crawl_runs 的完成水位，发现新完成轮次即
// 失效 API 响应缓存（F-12 §6：**失效由 serve 侧执行**——crawl 是独立进程，
// 不共享 serve 内存，不能写成「crawl 直接清 serve 缓存」）。
//
// v1 的 crawl_runs 不记录每轮新增文章的 day/tag 清单，故保守全失效
// （前缀粒度接口 memory.Cache 已保留，供 F-09 后续细化）；UC-12-03 的
// 「新文章在 TTL 内可见」由此保证，不依赖 TTL 自然过期。轮询失败仅记日志，
// TTL（45s）兜底（E-12-05）。
// ---- serve 唯一的 feed 外呼适配器（T-4.1 / T-4.3 / T-4.5 / T-5.1）----------

// feedProbe 同时满足 health.FeedDiscoverer / submission.FeedChecker /
// submission.ChallengeVerifier / claim.ChallengeVerifier，全部复用组合根注入的
// 同一个 *rss.Client（不另建 http.Client）。核心用例只依赖窄端口、不发网络；
// 外呼策略集中在这里。
type feedProbe struct {
	client *rss.Client
	repo   *sqlite.Repository
	log    *slog.Logger
}

// VerifyFeed 与 rss.Discoverer.VerifyFeed 同口径：能解析且至少 1 篇有效条目。
func (p *feedProbe) VerifyFeed(ctx context.Context, feedURL string) (bool, error) {
	raw := strings.TrimSpace(feedURL)
	if raw == "" {
		return false, fmt.Errorf("rss: feed URL 为空")
	}
	res, err := p.client.Fetch(ctx, raw, rss.Validators{})
	if err != nil {
		return false, err
	}
	if res.NotModified {
		return false, nil
	}
	pr, err := rss.Parse(res.Body, rss.ParseOptions{Guard: p.client.Guard()})
	if err != nil {
		return false, err
	}
	return len(pr.Items) > 0, nil
}

// Candidates 同站自动发现：首页 <link rel=alternate> 优先、常见路径兜底。
// 候选生成阶段即过 SSRF 白名单，且与首页 host 严格相同（Q-11 不猜新域名）。
func (p *feedProbe) Candidates(ctx context.Context, s *model.Source) ([]port.FeedCandidate, error) {
	if s == nil {
		return nil, fmt.Errorf("rss: 自动发现缺少源信息")
	}
	homeRaw := strings.TrimSpace(s.SiteURL)
	if homeRaw == "" {
		f, err := url.Parse(strings.TrimSpace(s.FeedURL))
		if err != nil || f.Host == "" {
			return nil, fmt.Errorf("rss: 源 %s 既无 site_url 也无可用 feed_url", s.ID)
		}
		homeRaw = f.Scheme + "://" + f.Host + "/"
	}
	home, err := p.client.Guard().CheckRawURL(homeRaw)
	if err != nil {
		return nil, fmt.Errorf("rss: 首页 URL 未通过白名单: %w", err)
	}
	out := make([]port.FeedCandidate, 0, 8)
	seen := make(map[string]struct{})
	add := func(raw, from string) {
		if len(out) >= 12 || strings.TrimSpace(raw) == "" {
			return
		}
		u, perr := url.Parse(strings.TrimSpace(raw))
		if perr != nil || !strings.EqualFold(u.Host, home.Host) {
			return
		}
		u.Fragment = ""
		clean := u.String()
		if _, dup := seen[clean]; dup {
			return
		}
		if _, gerr := p.client.Guard().CheckRawURL(clean); gerr != nil {
			return
		}
		seen[clean] = struct{}{}
		out = append(out, port.FeedCandidate{URL: clean, From: from})
	}
	if res, ferr := p.client.Fetch(ctx, home.String(), rss.Validators{}); ferr == nil && !res.NotModified {
		for _, href := range alternateFeedLinks(string(res.Body)) {
			if ref, rerr := url.Parse(href); rerr == nil {
				add(home.ResolveReference(ref).String(), "homepage_link")
			}
		}
	} else if ferr != nil {
		p.log.Warn("feed_homepage_fetch_failed", "feature", "F-07",
			"source_id", s.ID.String(), "error_code", rss.Reason(ferr))
	}
	root := *home
	root.Path, root.RawQuery, root.Fragment = "", "", ""
	for _, path := range []string{"/feed", "/rss", "/atom.xml"} {
		root.Path = path
		add(root.String(), "common_path")
	}
	return out, nil
}

// Check 是入驻 / 加源的三项自动检查：站点可达 / feed 可解析 / 至少 1 篇。
// 站点可达以「一次首页抓取（HTTP 4xx/5xx 仍算可达）」判定；feed 侧复用
// VerifyFeed。feed_url 按 C-11 规范化，作为去重键回传。
func (p *feedProbe) Check(ctx context.Context, siteURL, feedURL string) (port.FeedCheckResult, error) {
	out := port.FeedCheckResult{}
	if norm, err := rss.NormalizeURL(feedURL); err == nil && norm != "" {
		out.NormalizedFeed = norm
	} else {
		out.NormalizedFeed = strings.TrimSpace(feedURL)
	}
	if _, err := p.client.Guard().CheckRawURL(strings.TrimSpace(siteURL)); err != nil {
		out.Reason = rss.Reason(err)
		return out, nil
	}
	if _, err := p.client.Fetch(ctx, strings.TrimSpace(siteURL), rss.Validators{}); err != nil {
		var se *rss.StatusError
		if !errors.As(err, &se) { // 非 HTTP 状态错误（DNS/超时/SSRF）才算不可达
			out.Reason = rss.Reason(err)
			return out, nil
		}
	}
	out.SiteReachable = true
	ok, err := p.VerifyFeed(ctx, feedURL)
	if err != nil {
		out.Reason = rss.Reason(err)
		return out, nil
	}
	out.FeedParseable = true
	if ok {
		out.ArticleCount = 1
	} else {
		out.Reason = "no_valid_items"
	}
	return out, nil
}

// VerifyChallenge 由服务端现场抓取判定（F-05 §6）：按 blogID 解析源，
// rss_challenge 比对条目标题、meta_tag 比对首页 HTML 是否含 challenge。
// 请求不携带任何「已验证」声明；抓取失败由 claim.UseCase 记日志并保持待验证。
func (p *feedProbe) VerifyChallenge(ctx context.Context, blogID, method, challenge string) (bool, error) {
	src, found, err := p.repo.SourceByID(ctx, model.SourceID(blogID))
	if err != nil {
		return false, err
	}
	if !found {
		return false, fmt.Errorf("claim: 目标博客 %s 不存在", blogID)
	}
	return p.verifyOwnershipAt(ctx, src.SiteURL, src.FeedURL, method, challenge)
}

// VerifyOwnership 是入驻侧的归属校验入口（F-06 §7）：申请通过前博客还不存在，
// 没有 source 行可解析，只能按 submissions 里的 site_url / feed_url 直接判定。
// 判定口径与认领完全一致，两条链路共用 verifyOwnershipAt。
func (p *feedProbe) VerifyOwnership(ctx context.Context, siteURL, feedURL, method, challenge string) (bool, error) {
	return p.verifyOwnershipAt(ctx, siteURL, feedURL, method, challenge)
}

// verifyOwnershipAt 按方式抓取并比对 challenge。目标地址一律先过 SSRF 白名单：
// 认领侧的源虽在加源时校验过，入驻侧的 URL 却可能被 PATCH 改写（Patch 不跑
// 自动检查），不在这里拦就等于给服务端开了一条可控外呼。
func (p *feedProbe) verifyOwnershipAt(ctx context.Context, siteURL, feedURL, method, challenge string) (bool, error) {
	if strings.TrimSpace(challenge) == "" {
		return false, nil
	}
	target := strings.TrimSpace(feedURL)
	if method == "meta_tag" {
		target = strings.TrimSpace(siteURL)
	}
	if _, err := p.client.Guard().CheckRawURL(target); err != nil {
		return false, err
	}
	switch method {
	case "meta_tag":
		res, err := p.client.Fetch(ctx, target, rss.Validators{})
		if err != nil {
			return false, err
		}
		return !res.NotModified && strings.Contains(string(res.Body), challenge), nil
	default: // rss_challenge（认领默认方式）
		res, err := p.client.Fetch(ctx, target, rss.Validators{})
		if err != nil {
			return false, err
		}
		if res.NotModified {
			return false, nil
		}
		pr, err := rss.Parse(res.Body, rss.ParseOptions{Guard: p.client.Guard()})
		if err != nil {
			return false, err
		}
		for _, it := range pr.Items {
			if strings.Contains(it.Title, challenge) {
				return true, nil
			}
		}
		return false, nil
	}
}

// 轻量扫描首页 <link rel="alternate"> 的 href：只吃 <link> 标签，不执行脚本。
var (
	probeLinkTagRE = regexp.MustCompile(`(?is)<link\b[^>]*>`)
	probeAttrRE    = regexp.MustCompile(`(?is)([a-zA-Z_:][-a-zA-Z0-9_:.]*)\s*=\s*("[^"]*"|'[^']*'|[^\s"'>]+)`)
)

func alternateFeedLinks(body string) []string {
	out := make([]string, 0, 2)
	for _, tag := range probeLinkTagRE.FindAllString(body, -1) {
		attrs := make(map[string]string, 4)
		for _, m := range probeAttrRE.FindAllStringSubmatch(tag, -1) {
			attrs[strings.ToLower(m[1])] = strings.TrimSpace(strings.Trim(m[2], `"'`))
		}
		isAlt := false
		for _, r := range strings.Fields(strings.ToLower(attrs["rel"])) {
			if r == "alternate" {
				isAlt = true
				break
			}
		}
		if !isAlt || strings.Contains(strings.ToLower(attrs["type"]), "text/html") {
			continue
		}
		if href := attrs["href"]; href != "" {
			out = append(out, href)
		}
	}
	return out
}

func pollFinishedRuns(ctx context.Context, store *sqlite.CrawlRunStore, cache *memory.Cache, log *slog.Logger) {
	watermark := time.Now().Unix() // 启动水位：只关注启动后完成的轮次
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runs, err := store.FinishedSince(ctx, watermark)
			if err != nil {
				if !errors.Is(err, context.Canceled) {
					log.Warn("api_cache_poll_failed", "feature", "F-12", "error", err.Error())
				}
				continue
			}
			if len(runs) == 0 {
				continue
			}
			for _, r := range runs {
				if r.FinishedAt > watermark {
					watermark = r.FinishedAt
				}
			}
			if n := cache.InvalidateAll(); n > 0 {
				log.Info("api_cache_invalidated", "feature", "F-12", "cache", "invalidated",
					"runs", len(runs), "entries", n)
			}
		}
	}
}
