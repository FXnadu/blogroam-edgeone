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
	"net/mail"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config 是当前阶段的运行配置。
// v0.3 去账号后：无 OAuth / session / cookie / role，身份由邮箱一次性令牌证明。
// 新增键 ADMIN_EMAILS / EMAIL_TOKEN_TTL / TOKEN_PURGE_INTERVAL；其余键名与默认值
// 沿用 X-05 §1.1/§1.2，变更须先登记 X-05。
type Config struct {
	// DBPath SQLite 数据库文件路径（X-05：DB_PATH；单文件、三子命令共用）。
	DBPath string
	// LogLevel slog 日志级别（X-05：LOG_LEVEL；取值见 X-03 §3）。
	LogLevel string
	// AppEnv 运行环境（X-05：APP_ENV）：production（默认）/ development。
	// 生产模式启动时强制校验 PUBLIC_BASE_URL / ADMIN_EMAILS / SMTP；
	// 本地开发必须显式设为 development，才允许未配置 SMTP 时的日志模式。
	AppEnv string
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
	// FeedMaxPerBlogPerDay 信息流里「同一博客 + 同一自然日」最多展示的文章数
	// （F-01 §4 分组规则；X-05 FEED_MAX_PER_BLOG_PER_DAY，默认 3，≤0 = 不限制）。
	// 目的：单个作者某天爆发式发文时不至于把首页顶部占满。
	FeedMaxPerBlogPerDay int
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

	// ---- 邮箱一次性令牌身份（v0.3；X-05 §1.1/§1.2）----
	// AdminEmails 是管理员邮箱白名单（ADMIN_EMAILS，逗号分隔；小写归一）。
	// 管理员身份 = 邮箱在白名单 + 持 purpose=admin 一次性令牌，无密码无会话。
	AdminEmails []string
	// EmailTokenTTL 是一次性令牌的短 TTL（EMAIL_TOKEN_TTL，默认 15m）。
	EmailTokenTTL time.Duration
	// TokenPurgeInterval 后台清理过期 / 已用令牌行的间隔（默认 1h）。
	TokenPurgeInterval time.Duration
	// PublicBaseURL 是站点绝对地址（生产必填 https，无尾斜杠）；也是邮件链接
	// 的绝对前缀与写操作同源校验的可信 Origin。
	PublicBaseURL string

	// ---- 邮件通道（F-11 / Q-09 落地：wneessen/go-mail，SMTP；X-05 §1.2）----
	// SmtpHost / SmtpUsername / SmtpPassword 三者齐备才视为已配置（见
	// SmtpConfigured）。生产模式（APP_ENV=production）未配置时 serve 拒绝启动；
	// 仅 development 允许回落 mail.LogNotifier（且 outbox 记为未投递，不记 sent）。
	// secret 只经环境变量 / 配置文件注入（X-04 S-07）。
	SmtpHost     string
	SmtpPort     int
	SmtpUsername string
	SmtpPassword string
	// SmtpFrom 发件人地址；空 = 用 SmtpUsername。SmtpFromName 显示名。
	SmtpFrom     string
	SmtpFromName string
	// FeedbackTo 是问题反馈的站方收件邮箱（F-15 / FEEDBACK_TO_EMAIL）。
	// 它是 bug_report 这类 outbox 的唯一收件人，与前台展示的 CONTACT_EMAIL
	// 同址（hello@blogroam.com），但两侧独立注入：前端是站点常量
	// （web/src/lib/legal.ts）、后端是运行期配置，改一处不会带着另一处一起变。
	FeedbackTo string

	// ---- 安全基线（X-01 §3 / X-04 S-04；T-3.3 剩余）----
	// RateLimitStrict / Search / Medium / Loose 是每分钟每 IP+端点阈值。
	// Search 单独成档（v1.15，2026-11-17）：搜索是公开读，但单次是 LIKE 全表
	// 扫描、成本远高于 feed；与登录共用严格档会让 CGNAT 后的正常读者一起被锁。
	// RateLimitIPAggregate 是每分钟**每 IP 总量**阈值（v1.16，2026-11-17）：
	// 分端点桶管不住「每换一个路径就多领一份配额」的扫描，实测同一 IP 打 1500 个
	// 不同 /api/v1/blogs/{id} 一条 429 都没有。总量闸取 12000/分（单 IP 200 rps），
	// 比 1000 人 NAT 的同步突发（≈4000/分）还有 3 倍余量，只压扫描类流量。
	RateLimitStrict      int
	RateLimitSearch      int
	RateLimitMedium      int
	RateLimitLoose       int
	RateLimitIPAggregate int

	// ---- 认领定期复查（F-05 / T-4.4）----
	// ClaimMissThreshold 连续缺失解除阈值（X-05 CLAIM_MISS_THRESHOLD = 3）。
	ClaimMissThreshold int
	// ClaimReviewInterval 复查间隔（本文 2026-11-14 补登记，默认 24h 假定值）。
	ClaimReviewInterval time.Duration
}

// SmtpConfigured 报告邮件通道凭据是否齐备：Host / Username / Password 三者
// 任一为空都视为未配置。生产模式由 Validate 拒绝启动；development 才允许
// 日志模式（F-11 §6）。
func (c *Config) SmtpConfigured() bool {
	return c.SmtpHost != "" && c.SmtpUsername != "" && c.SmtpPassword != ""
}

// 运行环境取值（X-05 APP_ENV）。未知值按非法配置拒绝，避免拼写错误
// （如 productionn）被当成 development 绕过校验。
const (
	AppEnvProduction  = "production"
	AppEnvDevelopment = "development"
)

// IsProduction 报告是否按生产模式运行。默认值为 production；只有显式
// APP_ENV=development 才豁免生产校验并允许日志邮件模式。
func (c *Config) IsProduction() bool {
	return c.AppEnv != AppEnvDevelopment
}

// Validate 校验启动配置。只有 production 执行强制检查；development 直接放行
// （本地 http 与未配置 SMTP 都是正常状态）。返回错误时 serve 必须拒绝启动。
func (c *Config) Validate() error {
	if c.AppEnv != AppEnvProduction && c.AppEnv != AppEnvDevelopment {
		return fmt.Errorf("APP_ENV 取值非法：%q（只能是 %s 或 %s）",
			c.AppEnv, AppEnvProduction, AppEnvDevelopment)
	}
	if c.AppEnv == AppEnvDevelopment {
		return nil
	}

	var problems []string

	if c.PublicBaseURL == "" {
		problems = append(problems, "PUBLIC_BASE_URL 未设置")
	} else if !isHTTPSURL(c.PublicBaseURL) {
		problems = append(problems, "PUBLIC_BASE_URL 必须是 https 绝对地址")
	} else if strings.HasSuffix(c.PublicBaseURL, "/") {
		problems = append(problems, "PUBLIC_BASE_URL 不能以 / 结尾")
	}
	// v0.3：管理员邮箱白名单是后台权限边界，生产环境为空等于没人能进后台。
	// 任一白名单项非法时拒绝启动，避免拼错邮箱把管理员永久锁在门外。
	if len(c.AdminEmails) == 0 {
		problems = append(problems, "ADMIN_EMAILS 未设置")
	}
	for _, email := range c.AdminEmails {
		if !isEmailAddress(email) {
			problems = append(problems, "ADMIN_EMAILS 含非法邮箱 "+email)
			break
		}
	}

	if !c.SmtpConfigured() {
		problems = append(problems, "SMTP_HOST / SMTP_USERNAME / SMTP_PASSWORD 未配置完整")
	}

	// 反馈收件人是 outbox 的最终落点；生产环境配错等于每条反馈都退信。
	// 默认值在 DefaultFeedbackTo，这里只拦「显式改成非法地址」。
	if !isEmailAddress(c.FeedbackTo) {
		problems = append(problems, "FEEDBACK_TO_EMAIL 不是有效邮箱")
	}

	if len(problems) > 0 {
		return fmt.Errorf("生产配置校验失败（APP_ENV=%s）：%s",
			c.AppEnv, strings.Join(problems, "；"))
	}
	return nil
}

func isHTTPSURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

// isEmailAddress 只做启动期兜底：拒绝空值、换行与「显示名 <addr>」形态，
// 与 core/model.ValidEmail 的运行期口径一致，但 platform 层不反向依赖 core。
func isEmailAddress(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, "\r\n") {
		return false
	}
	a, err := mail.ParseAddress(raw)
	if err != nil || a.Address != raw || a.Name != "" {
		return false
	}
	i := strings.LastIndexByte(raw, '@')
	return i > 0 && strings.Contains(raw[i+1:], ".")
}

// 默认值与 X-05 第 1 节一致；改默认值先改 X-05。
const (
	DefaultAppEnv        = AppEnvProduction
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

	DefaultSummaryMaxChars = 200
	DefaultFeedWindowDays  = 30
	// F-01 §4：同一博客同一自然日最多上首页的文章数。
	DefaultFeedMaxPerBlogPerDay = 3
	DefaultSearchSinceDays      = 365
	DefaultPageSize             = 30
	DefaultMaxPageSize          = 100
	DefaultBlogTagWindowDays    = 90
	DefaultBlogTagLimit         = 8
	DefaultBlogTagAggSample     = 500

	DefaultAPICacheTTL         = 45 * time.Second
	DefaultAPICacheMaxEntries  = 2000
	DefaultAPICacheMaxBytes    = 32 << 20 // 32MB
	DefaultOutboxScanInterval  = 10 * time.Second
	DefaultOutboxRetryMax      = 5
	DefaultOutboxBackoffBase   = 30 * time.Second
	DefaultOutboxRetentionDays = 7
	DefaultBackupRetentionDays = 7

	// 邮箱一次性令牌默认值（v0.3；ADMIN_EMAILS 无默认值，缺失即视为未配置）。
	DefaultEmailTokenTTL    = 15 * time.Minute
	DefaultTokenPurgeInterval = 1 * time.Hour
	DefaultPublicBaseURL    = ""

	// SMTP（X-05 §1.2）：465 = 隐式 SSL，与主流国内邮箱一致；587 STARTTLS
	// 服务商少见，需要时显式覆盖 SMTP_PORT 并确认其支持隐式 SSL。
	DefaultSmtpPort     = 465
	DefaultSmtpFromName = "博客漫游"

	// DefaultFeedbackTo 问题反馈的收件邮箱（X-05 §1.2 FEEDBACK_TO_EMAIL）。
	// 与前端 lib/legal.ts 的 CONTACT_EMAIL 同址，两处一起构成「本站
	// 唯一对外联系邮箱」；换邮箱时这两处一起改。
	DefaultFeedbackTo = "hello@blogroam.com"

	// X-01 §3 限流表（v1.15，2026-11-17 按 1000 人同时在线复核后上调；
	// v1.16 补单 IP 总量闸）：严格 10（认证 / 提交，抗爆破）/ 搜索 60 /
	// 中等 120（写）/ 宽松 1200（公开读）/ 单 IP 总量 12000。
	// 宽松档从 300 提到 1200 的理由：移动网络 CGNAT 下一个公网 IP 可能承载
	// 上百真实读者，300 次/分（5 rps）会把正常流量打成 429；1200 次/分（20 rps）
	// 对 2C2G 仍是无害量级（实测缓存命中路径 ~29k rps）。
	// 但分端点桶**不构成单 IP 总速率**：实测同一 IP 打 1500 个不同
	// /api/v1/blogs/{id} 得到 0 条 429（每换一个路径就多领一份 1200/分），
	// 所以抗抓取另立一道按 IP 计数的总量闸。12000/分 = 200 rps/IP，
	// 是 1000 人 NAT 同步首屏（实测每端点 ≈1000 次/分）的 3 倍余量。
	DefaultRateLimitStrict      = 10
	DefaultRateLimitSearch      = 60
	DefaultRateLimitMedium      = 120
	DefaultRateLimitLoose       = 1200
	DefaultRateLimitIPAggregate = 12000
	DefaultClaimMissThreshold   = 3
	DefaultClaimReviewInterval  = 24 * time.Hour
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
	// getEmails 解析逗号分隔的邮箱白名单（ADMIN_EMAILS），逐项小写归一。
	getEmails := func(key string) []string {
		v := get(key, "")
		var out []string
		for _, part := range strings.Split(v, ",") {
			e := strings.ToLower(strings.TrimSpace(part))
			if e != "" {
				out = append(out, e)
			}
		}
		return out
	}
	return &Config{
		DBPath:        get("DB_PATH", DefaultDBPath),
		LogLevel:      get("LOG_LEVEL", DefaultLogLevel),
		AppEnv:        get("APP_ENV", DefaultAppEnv),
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

		SummaryMaxChars:      getInt("SUMMARY_MAX_CHARS", DefaultSummaryMaxChars),
		FeedWindowDays:       getInt("FEED_WINDOW_DAYS", DefaultFeedWindowDays),
		FeedMaxPerBlogPerDay: getInt("FEED_MAX_PER_BLOG_PER_DAY", DefaultFeedMaxPerBlogPerDay),
		SearchSinceDays:      getInt("SEARCH_SINCE_DAYS", DefaultSearchSinceDays),
		PageSize:             getInt("PAGE_SIZE", DefaultPageSize),
		MaxPageSize:          getInt("MAX_PAGE_SIZE", DefaultMaxPageSize),
		BlogTagWindowDays:    getInt("BLOG_TAG_WINDOW_DAYS", DefaultBlogTagWindowDays),
		BlogTagLimit:         getInt("BLOG_TAG_LIMIT", DefaultBlogTagLimit),
		BlogTagAggSample:     getInt("BLOG_TAG_AGG_SAMPLE", DefaultBlogTagAggSample),

		APICacheTTL:         getDuration("API_CACHE_TTL", DefaultAPICacheTTL),
		APICacheMaxEntries:  getInt("API_CACHE_MAX_ENTRIES", DefaultAPICacheMaxEntries),
		APICacheMaxBytes:    int64(getInt("API_CACHE_MAX_BYTES", int(DefaultAPICacheMaxBytes))),
		OutboxScanInterval:  getDuration("OUTBOX_SCAN_INTERVAL", DefaultOutboxScanInterval),
		OutboxRetryMax:      getInt("OUTBOX_RETRY_MAX", DefaultOutboxRetryMax),
		OutboxBackoffBase:   getDuration("OUTBOX_BACKOFF_BASE", DefaultOutboxBackoffBase),
		OutboxRetentionDays: getInt("OUTBOX_RETENTION_DAYS", DefaultOutboxRetentionDays),

		BackupRetentionDays: getInt("BACKUP_RETENTION_DAYS", DefaultBackupRetentionDays),

		AdminEmails:        getEmails("ADMIN_EMAILS"),
		EmailTokenTTL:      getDuration("EMAIL_TOKEN_TTL", DefaultEmailTokenTTL),
		TokenPurgeInterval: getDuration("TOKEN_PURGE_INTERVAL", DefaultTokenPurgeInterval),
		PublicBaseURL:      get("PUBLIC_BASE_URL", DefaultPublicBaseURL),

		SmtpHost:     get("SMTP_HOST", ""),
		SmtpPort:     getInt("SMTP_PORT", DefaultSmtpPort),
		SmtpUsername: get("SMTP_USERNAME", ""),
		SmtpPassword: get("SMTP_PASSWORD", ""),
		SmtpFrom:     get("SMTP_FROM", ""),
		SmtpFromName: get("SMTP_FROM_NAME", DefaultSmtpFromName),
		FeedbackTo:   get("FEEDBACK_TO_EMAIL", DefaultFeedbackTo),

		RateLimitStrict:      getInt("RATE_LIMIT_STRICT", DefaultRateLimitStrict),
		RateLimitSearch:      getInt("RATE_LIMIT_SEARCH", DefaultRateLimitSearch),
		RateLimitMedium:      getInt("RATE_LIMIT_MEDIUM", DefaultRateLimitMedium),
		RateLimitLoose:       getInt("RATE_LIMIT_LOOSE", DefaultRateLimitLoose),
		RateLimitIPAggregate: getInt("RATE_LIMIT_IP_AGGREGATE", DefaultRateLimitIPAggregate),
		ClaimMissThreshold:   getInt("CLAIM_MISS_THRESHOLD", DefaultClaimMissThreshold),
		ClaimReviewInterval:  getDuration("CLAIM_REVIEW_INTERVAL", DefaultClaimReviewInterval),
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
