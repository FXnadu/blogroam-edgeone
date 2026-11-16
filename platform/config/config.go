// Package config 负责三个子命令（serve / crawl / admin）共用的运行期配置装载。
//
// 键名与默认值以《docs/横切/X-05-部署备份与发布.md》第 1 节为准；总纲已定义的数值
// （分页、抓取并发、TTL 等）不在本包复述，由对应能力包落地时扩展本结构。
//
// 配置来源优先级：内置默认值 < 配置文件（BLOGROAM_CONFIG 指向的 KEY=VALUE 文件）
// < 环境变量。secret 只经环境变量 / 配置文件注入，不硬编码、不进 Git（X-04 S-07）。
package config

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config 是当前阶段的运行配置。
// T-2.5/2.9 合入与 T-3.x 读 API（B）按 A 预留的「按需扩展」追加了
// 抓取与读路径键；新增键名回溯 X-05 §1.1/§1.2（CRAWL_UA 已随 v0.3
// 登记，TIME_FUTURE_TOLERANCE / ALLOWED_PORTS 随本文接线）。
type Config struct {
	// DBPath SQLite 数据库文件路径（X-05：DB_PATH；单文件、三子命令共用）。
	DBPath string
	// LogLevel slog 日志级别（X-05：LOG_LEVEL；取值见 X-03 §3）。
	LogLevel string
	// HTTPHost serve 监听主机（X-05：HTTP_HOST）。默认只绑本机回环，
	// 由同机 Caddy 反代对外，避免绕过反代直连后端端口导致 XFF 伪造 /
	// 安全响应头与 HTTPS 全部失效。跨机反代时才显式设为 0.0.0.0。
	HTTPHost string
	// HTTPPort serve 监听端口（X-05：HTTP_PORT；Caddy 反代目标）。
	HTTPPort string
	// MigrationsDir 版本化迁移脚本目录（X-05：MIGRATIONS_DIR；X-02 §5）。
	MigrationsDir string

	// ---- 抓取（需求 4.2/4.3；X-05 §1.1 CRAWL_*）----
	// CrawlConcurrency 并发 worker 数（需求 4.3 = 20，可配置 16–24）。
	CrawlConcurrency int
	// CrawlTimeout 单源超时（需求 4.3 = 10s）。
	CrawlTimeout time.Duration
	// CrawlRetries 失败重试次数（需求 4.3 = 1）。
	CrawlRetries int
	// CrawlDeadline 单轮全局 deadline（需求 4.2 = 25 分钟硬上限）。
	CrawlDeadline time.Duration
	// CrawlUA 外呼 User-Agent（X-04 S-01「明确 UA」；X-05 CRAWL_UA）。
	CrawlUA string
	// TimeFutureTolerance 发布时间「未来时间」容忍窗口（X-05
	// TIME_FUTURE_TOLERANCE，默认 24h；≤0 由 rss 适配器取默认值）。
	TimeFutureTolerance time.Duration
	// AllowedPorts SSRF 白名单允许的端口（X-05 ALLOWED_PORTS，默认 80,443；
	// 逗号分隔列表，空 = 默认）。传入 rss.Client 后对全站唯一外呼通道生效。
	AllowedPorts []int
	// SourceFailureThreshold 连续失败多少次转 abnormal（F-07 F-6.2 = 5；
	// X-05 SOURCE_FAILURE_THRESHOLD）。≤0 由 health 用例取默认值 5。
	SourceFailureThreshold int

	// ---- 解析与读路径（F-1.2 / F-1.1 / F-2.4 / X-01 §3）----
	// SummaryMaxChars 摘要截断字数（需求 F-1.2 = 200；X-05 SUMMARY_MAX_CHARS）。
	SummaryMaxChars int
	// FeedWindowDays 信息流时间窗（需求 F-1.1 = 30 天；X-05 FEED_WINDOW_DAYS）。
	FeedWindowDays int
	// SearchSinceDays 搜索时间范围（需求 F-2.4 = 近 1 年；X-05 SEARCH_SINCE_DAYS）。
	SearchSinceDays int
	// PageSize 列表默认每页条数（需求 F-1.4 = 30；X-05 PAGE_SIZE）。
	PageSize int
	// MaxPageSize 列表每页上限（X-05 MAX_PAGE_SIZE = 100）。
	MaxPageSize int
	// ---- 目录派生 tag（F-03 §4 / X-05 §1.2）----
	BlogTagWindowDays int // BLOG_TAG_WINDOW_DAYS，默认 90
	BlogTagLimit      int // BLOG_TAG_LIMIT，默认 8
	BlogTagAggSample  int // BLOG_TAG_AGG_SAMPLE，默认 500

	// ---- API 响应缓存（F-12 / T-3.6；X-05 §1.2）----
	// APICacheTTL 缓存短 TTL（X-05 API_CACHE_TTL = 45s）。
	APICacheTTL time.Duration
	// APICacheMaxEntries LRU 条目上限（X-05 API_CACHE_MAX_ENTRIES = 2000）。
	APICacheMaxEntries int
	// APICacheMaxBytes LRU 总字节上限（X-05 API_CACHE_MAX_BYTES = 32MB）。
	APICacheMaxBytes int64

	// ---- 通知 outbox（F-11 / T-2.4；X-05 §1.2）----
	// OutboxScanInterval 发信 worker 扫描间隔（X-05 OUTBOX_SCAN_INTERVAL = 10s）。
	OutboxScanInterval time.Duration
	// OutboxRetryMax 最大重试次数（X-05 OUTBOX_RETRY_MAX = 5）。
	OutboxRetryMax int
	// OutboxBackoffBase 退避基数，指数退避（X-05 OUTBOX_BACKOFF_BASE = 30s）。
	OutboxBackoffBase time.Duration
	// OutboxRetentionDays 发送成功后保留天数（X-05 OUTBOX_RETENTION_DAYS = 7）。
	OutboxRetentionDays int

	// ---- 备份（X-05 §4 / 需求 5；BACKUP_RETENTION_DAYS = 7 天）----
	// BackupRetentionDays 快照保留天数。
	BackupRetentionDays int

	// ---- 认证（F-04 / T-2.1~T-2.3；X-05 §1.1/§1.2）----
	// OAuthClientID / OAuthClientSecret / OAuthRedirectURI 是 GitHub OAuth App
	// 凭据与固定回调地址；secret 只经环境变量 / 配置文件注入（X-04 S-07）。
	OAuthClientID     string
	OAuthClientSecret string
	OAuthRedirectURI  string
	// MagicLinkTTL / OAuthStateTTL 是一次性凭证短 TTL（X-05 §1.2）。
	MagicLinkTTL  time.Duration
	OAuthStateTTL time.Duration
	// SessionTTLDays 会话过期天数（X-05 §1.1 / 需求 5）。
	SessionTTLDays int
	// AuthRetentionDays 是一次性凭证与终态会话行的**落库保留天数**：行在
	// expires_at（sessions 另看 revoked_at）之后再多留这么多天才被清掉。
	// TTL 本身只是逻辑判定，不删行；没有这一步，magic_links / oauth_states /
	// sessions 会随注册年限单调增长（X-02 §7）。
	AuthRetentionDays int
	// AuthPurgeInterval 后台清理到期凭证 / 会话行的间隔（默认 1h，与
	// DeletionScanInterval 同量级：这类删除不需要秒级时效）。
	AuthPurgeInterval time.Duration
	// CookieSecure 对应 X-04 S-03 的 Secure；生产默认 true，本地 http 可关。
	CookieSecure bool
	// PublicBaseURL 是魔法链接邮件里登录链接的绝对前缀（空 = 相对路径）。
	PublicBaseURL string

	// ---- 邮件通道（F-11 / Q-09 落地：wneessen/go-mail，SMTP；X-05 §1.2）----
	// SmtpHost / SmtpUsername / SmtpPassword 三者齐备才视为已配置（见
	// SmtpConfigured），未配置时 serve 回落 mail.LogNotifier，本地不受影响。
	// secret 只经环境变量 / 配置文件注入（X-04 S-07）。
	SmtpHost     string
	SmtpPort     int
	SmtpUsername string
	SmtpPassword string
	// SmtpFrom 发件人地址；空 = 用 SmtpUsername。SmtpFromName 显示名。
	SmtpFrom     string
	SmtpFromName string

	// ---- 安全基线（X-01 §3 / X-04 S-04；T-3.3 剩余）----
	// RateLimitStrict / Medium / Loose 是每分钟每 IP+端点阈值。
	RateLimitStrict int
	RateLimitMedium int
	RateLimitLoose  int

	// ---- 认领定期复查（F-05 / T-4.4）----
	// ClaimMissThreshold 连续缺失解除阈值（X-05 CLAIM_MISS_THRESHOLD = 3）。
	ClaimMissThreshold int
	// ClaimReviewInterval 复查间隔（本文 2026-11-14 补登记，默认 24h 假定值）。
	ClaimReviewInterval time.Duration

	// ---- 注销冷静期执行（F-04 v0.13）----
	// DeletionScanInterval 后台扫描到期注销账号的间隔（默认 1h）。
	// 冷静期 7 天，1h 扫描精度足够，且避免频繁查库。
	DeletionScanInterval time.Duration

	// ---- 关注 / 隐藏（F-13 / F-14 / X-05 §1.2）----
	// FollowMaxCount 单用户关注上限（FOLLOW_MAX_COUNT，默认 200）。
	// 给小内存单机确定容量上界，并防止脚本无限灌关注关系行。
	FollowMaxCount int
	// BlockMaxCount 单用户隐藏上限（BLOCK_MAX_COUNT，默认 200）。
	// 与 FollowMaxCount 各自独立计数，只约束 state='blocked' 行（C-16）。
	BlockMaxCount int
}

// SmtpConfigured 报告邮件通道凭据是否齐备：Host / Username / Password 三者
// 任一为空都视为未配置，serve 回落 LogNotifier（F-11 §6；本地开发不强制配）。
func (c *Config) SmtpConfigured() bool {
	return c.SmtpHost != "" && c.SmtpUsername != "" && c.SmtpPassword != ""
}

// 默认值与 X-05 第 1 节一致；改默认值先改 X-05。
const (
	DefaultDBPath        = "data/blogroam.db"
	DefaultLogLevel      = "info"
	DefaultHTTPHost      = "127.0.0.1"
	DefaultHTTPPort      = "8090"
	DefaultMigrationsDir = "migrations"

	DefaultCrawlConcurrency = 20
	DefaultCrawlTimeout     = 10 * time.Second
	DefaultCrawlRetries     = 1
	DefaultCrawlDeadline    = 25 * time.Minute
	// 需求 F-6.2 定稿 5 次（Q-04 提议 3 次未采纳）。
	DefaultSourceFailureThreshold = 5
	// F-10：发布时间「未来时间」容忍窗口（X-05 TIME_FUTURE_TOLERANCE）。
	DefaultTimeFutureTolerance = 24 * time.Hour
	// X-04：SSRF 白名单允许端口（X-05 ALLOWED_PORTS）。
	DefaultAllowedPorts = "80,443"

	DefaultSummaryMaxChars   = 200
	DefaultFeedWindowDays    = 30
	DefaultSearchSinceDays   = 365
	DefaultPageSize          = 30
	DefaultMaxPageSize       = 100
	DefaultBlogTagWindowDays = 90
	DefaultBlogTagLimit      = 8
	DefaultBlogTagAggSample  = 500

	DefaultAPICacheTTL         = 45 * time.Second
	DefaultAPICacheMaxEntries  = 2000
	DefaultAPICacheMaxBytes    = 32 << 20 // 32MB
	DefaultOutboxScanInterval  = 10 * time.Second
	DefaultOutboxRetryMax      = 5
	DefaultOutboxBackoffBase   = 30 * time.Second
	DefaultOutboxRetentionDays = 7
	DefaultBackupRetentionDays = 7

	// 认证键默认值（X-05 §1.1/§1.2；OAUTH_* 无默认值，缺失即视为未配置）。
	DefaultMagicLinkTTL   = 15 * time.Minute
	DefaultOAuthStateTTL  = 10 * time.Minute
	DefaultSessionTTLDays = 30
	// DefaultAuthRetentionDays 与 OUTBOX_RETENTION_DAYS 取同一档：够长到
	// 「点开一周前的登录链接」仍能区分 E-04-08 重放 / E-04-09 过期，
	// 又短到让三张凭证表不随年限膨胀。
	DefaultAuthRetentionDays = 7
	DefaultAuthPurgeInterval = 1 * time.Hour
	DefaultCookieSecure      = true
	DefaultPublicBaseURL     = ""

	// SMTP（X-05 §1.2）：465 = 隐式 SSL，与主流国内邮箱一致；587 STARTTLS
	// 服务商少见，需要时显式覆盖 SMTP_PORT 并确认其支持隐式 SSL。
	DefaultSmtpPort     = 465
	DefaultSmtpFromName = "博客漫游"

	// X-01 §3 冻结表：严格 10 / 中等 60 / 宽松 300 次每分钟。
	DefaultRateLimitStrict     = 10
	DefaultRateLimitMedium     = 60
	DefaultRateLimitLoose      = 300
	DefaultClaimMissThreshold  = 3
	DefaultClaimReviewInterval = 24 * time.Hour
	// F-04 v0.13：注销冷静期后台扫描间隔（X-05 DELETION_SCAN_INTERVAL，默认 1h）。
	DefaultDeletionScanInterval = 1 * time.Hour
	// F-13：单用户关注上限（X-05 FOLLOW_MAX_COUNT）。
	DefaultFollowMaxCount = 200
	// F-14：单用户隐藏上限（X-05 BLOCK_MAX_COUNT）。
	DefaultBlockMaxCount = 200
)

// DefaultCrawlUA 引用 rss 包的默认 UA（避免 platform 反向依赖 adapter，
// 由 cmd 层把 rss.DefaultUserAgent 作为兜底传入）。
const DefaultCrawlUA = ""

// Load 装载配置：环境变量 > 配置文件 > 默认值。
func Load() (*Config, error) {
	fileKV := map[string]string{}
	if path := os.Getenv("BLOGROAM_CONFIG"); path != "" {
		if err := loadFile(path, fileKV); err != nil {
			return nil, fmt.Errorf("读取配置文件 %s: %w", path, err)
		}
	}
	get := func(key, def string) string {
		if v := os.Getenv(key); v != "" {
			return v
		}
		if v, ok := fileKV[key]; ok && v != "" {
			return v
		}
		return def
	}
	getInt := func(key string, def int) int {
		v := get(key, "")
		if v == "" {
			return def
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			return def // 非数字收敛到默认值（与 X-01 limit 口径一致）
		}
		return n
	}
	getDuration := func(key string, def time.Duration) time.Duration {
		v := get(key, "")
		if v == "" {
			return def
		}
		d, err := time.ParseDuration(v)
		if err != nil {
			return def
		}
		return d
	}
	getBool := func(key string, def bool) bool {
		v := get(key, "")
		if v == "" {
			return def
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			return def // 非布尔收敛到默认值
		}
		return b
	}
	// getInts 解析逗号分隔的非负整数列表（ALLOWED_PORTS）；空 / 含非法项
	// 一律收敛到默认值，不让单个坏值废掉整份 SSRF 白名单。
	getInts := func(key, def string) []int {
		v := get(key, "")
		if v == "" {
			v = def
		}
		var out []int
		for _, part := range strings.Split(v, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(part))
			if err != nil || n <= 0 {
				return nil // 收敛：交由 rss.NewClient 的 WithAllowedPorts(nil) 取默认
			}
			out = append(out, n)
		}
		return out
	}
	return &Config{
		DBPath:        get("DB_PATH", DefaultDBPath),
		LogLevel:      get("LOG_LEVEL", DefaultLogLevel),
		HTTPHost:      get("HTTP_HOST", DefaultHTTPHost),
		HTTPPort:      get("HTTP_PORT", DefaultHTTPPort),
		MigrationsDir: get("MIGRATIONS_DIR", DefaultMigrationsDir),

		CrawlConcurrency:       getInt("CRAWL_CONCURRENCY", DefaultCrawlConcurrency),
		CrawlTimeout:           getDuration("CRAWL_TIMEOUT", DefaultCrawlTimeout),
		CrawlRetries:           getInt("CRAWL_RETRIES", DefaultCrawlRetries),
		CrawlDeadline:          getDuration("CRAWL_DEADLINE", DefaultCrawlDeadline),
		CrawlUA:                get("CRAWL_UA", DefaultCrawlUA),
		TimeFutureTolerance:    getDuration("TIME_FUTURE_TOLERANCE", DefaultTimeFutureTolerance),
		AllowedPorts:           getInts("ALLOWED_PORTS", DefaultAllowedPorts),
		SourceFailureThreshold: getInt("SOURCE_FAILURE_THRESHOLD", DefaultSourceFailureThreshold),

		SummaryMaxChars:   getInt("SUMMARY_MAX_CHARS", DefaultSummaryMaxChars),
		FeedWindowDays:    getInt("FEED_WINDOW_DAYS", DefaultFeedWindowDays),
		SearchSinceDays:   getInt("SEARCH_SINCE_DAYS", DefaultSearchSinceDays),
		PageSize:          getInt("PAGE_SIZE", DefaultPageSize),
		MaxPageSize:       getInt("MAX_PAGE_SIZE", DefaultMaxPageSize),
		BlogTagWindowDays: getInt("BLOG_TAG_WINDOW_DAYS", DefaultBlogTagWindowDays),
		BlogTagLimit:      getInt("BLOG_TAG_LIMIT", DefaultBlogTagLimit),
		BlogTagAggSample:  getInt("BLOG_TAG_AGG_SAMPLE", DefaultBlogTagAggSample),

		APICacheTTL:         getDuration("API_CACHE_TTL", DefaultAPICacheTTL),
		APICacheMaxEntries:  getInt("API_CACHE_MAX_ENTRIES", DefaultAPICacheMaxEntries),
		APICacheMaxBytes:    int64(getInt("API_CACHE_MAX_BYTES", int(DefaultAPICacheMaxBytes))),
		OutboxScanInterval:  getDuration("OUTBOX_SCAN_INTERVAL", DefaultOutboxScanInterval),
		OutboxRetryMax:      getInt("OUTBOX_RETRY_MAX", DefaultOutboxRetryMax),
		OutboxBackoffBase:   getDuration("OUTBOX_BACKOFF_BASE", DefaultOutboxBackoffBase),
		OutboxRetentionDays: getInt("OUTBOX_RETENTION_DAYS", DefaultOutboxRetentionDays),

		BackupRetentionDays: getInt("BACKUP_RETENTION_DAYS", DefaultBackupRetentionDays),

		OAuthClientID:     get("OAUTH_CLIENT_ID", ""),
		OAuthClientSecret: get("OAUTH_CLIENT_SECRET", ""),
		OAuthRedirectURI:  get("OAUTH_REDIRECT_URI", ""),
		MagicLinkTTL:      getDuration("MAGIC_LINK_TTL", DefaultMagicLinkTTL),
		OAuthStateTTL:     getDuration("OAUTH_STATE_TTL", DefaultOAuthStateTTL),
		SessionTTLDays:    getInt("SESSION_TTL_DAYS", DefaultSessionTTLDays),
		AuthRetentionDays: getInt("AUTH_RETENTION_DAYS", DefaultAuthRetentionDays),
		AuthPurgeInterval: getDuration("AUTH_PURGE_INTERVAL", DefaultAuthPurgeInterval),
		CookieSecure:      getBool("COOKIE_SECURE", DefaultCookieSecure),
		PublicBaseURL:     get("PUBLIC_BASE_URL", DefaultPublicBaseURL),

		SmtpHost:     get("SMTP_HOST", ""),
		SmtpPort:     getInt("SMTP_PORT", DefaultSmtpPort),
		SmtpUsername: get("SMTP_USERNAME", ""),
		SmtpPassword: get("SMTP_PASSWORD", ""),
		SmtpFrom:     get("SMTP_FROM", ""),
		SmtpFromName: get("SMTP_FROM_NAME", DefaultSmtpFromName),

		RateLimitStrict:      getInt("RATE_LIMIT_STRICT", DefaultRateLimitStrict),
		RateLimitMedium:      getInt("RATE_LIMIT_MEDIUM", DefaultRateLimitMedium),
		RateLimitLoose:       getInt("RATE_LIMIT_LOOSE", DefaultRateLimitLoose),
		ClaimMissThreshold:   getInt("CLAIM_MISS_THRESHOLD", DefaultClaimMissThreshold),
		ClaimReviewInterval:  getDuration("CLAIM_REVIEW_INTERVAL", DefaultClaimReviewInterval),
		DeletionScanInterval: getDuration("DELETION_SCAN_INTERVAL", DefaultDeletionScanInterval),
		FollowMaxCount:       getInt("FOLLOW_MAX_COUNT", DefaultFollowMaxCount),
		BlockMaxCount:        getInt("BLOCK_MAX_COUNT", DefaultBlockMaxCount),
	}, nil
}

// loadFile 解析 KEY=VALUE 文件：每行一条，# 开头为注释，空行忽略。
func loadFile(path string, into map[string]string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("行缺少 '='：%q", line)
		}
		into[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return sc.Err()
}
