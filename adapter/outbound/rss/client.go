package rss

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// client.go 实现 T-2.9 的 HTTP 客户端策略（需求 4.2/4.3、X-04 S-01、
// F-09 §7）：ETag/If-Modified-Since + 304、gzip、明确 UA、robots、
// 响应体大小上限（原始 + 解压后）、重定向上限、单源超时。
//
// 用法约定（合并到 core 后不变）：
//   - 抓取、自动发现（F-07）、入驻自动检查（F-06）、feed 自改验证
//     共用同一个 Client 实例（F-09 §6：禁止另写一份不同策略的实现）；
//   - 304 不计失败（E-09-09），调用方跳过解析；
//   - 所有错误都可用 Reason() 归类成枚举，供 F-09 §4 error_summary
//     做原因计数。

// DefaultUserAgent 是草稿期 UA（X-04 S-01「明确 User-Agent」）。
// 合并时替换为带真实联系方式的正式 UA（登记到 X-05 的 CRAWL_UA 键）。
const DefaultUserAgent = "BlogRoamCrawler/0.1 (+draft; RSS metadata-only crawler)"

// Options 是 Client 的全部可调参数。零值字段取 NewClient 内的默认值。
type Options struct {
	// UserAgent：默认 DefaultUserAgent。
	UserAgent string
	// Timeout：单源超时（含整条重定向链与响应体读取；需求 4.3 = 10s）。
	Timeout time.Duration
	// MaxRedirects：重定向上限（X-04 S-01；默认 5）。
	MaxRedirects int
	// MaxBodyBytes：原始（压缩后）响应体上限（E-09-07；默认 5 MiB）。
	MaxBodyBytes int64
	// MaxDecompressedBytes：解压后上限，防 gzip 炸弹（E-09-07；默认 8 MiB）。
	MaxDecompressedBytes int64
	// AllowedPorts：SSRF 允许端口（X-05 ALLOWED_PORTS；默认 80,443）。
	AllowedPorts []int
	// Resolver：DNS 解析器（测试注入）。
	Resolver Resolver
	// AllowLoopback：仅供本地测试（见 WithLoopbackAllowed）。
	AllowLoopback bool
	// Logger：结构化日志（X-03 §3）；nil 用 slog.Default()。
	Logger *slog.Logger
}

// Client 是唯一的外呼通道：SSRF 白名单、robots 缓存、传输层全部内置。
// 并发安全（F-09 的 worker pool 共用一个实例）。
type Client struct {
	opts      Options
	guard     *Guard
	transport *http.Transport
	// http 是共享基础 client（robots.txt 等内部请求用），
	// 业务请求在 get() 里按次包一层以计数重定向跳数。
	http   *http.Client
	robots *robotsCache
	log    *slog.Logger
}

// NewClient 构造外呼客户端。transport 的关键决策：
//   - Proxy 强制为 nil：代理拨号会绕过 SSRF 的拨号期校验（X-04 S-01）；
//   - DisableCompression = true：gzip 由本层手动处理，才能分别对
//     「网络字节数」与「解压后字节数」设上限（E-09-07）。
func NewClient(opts Options) (*Client, error) {
	if strings.TrimSpace(opts.UserAgent) == "" {
		opts.UserAgent = DefaultUserAgent
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 10 * time.Second // 需求 4.3
	}
	if opts.MaxRedirects <= 0 {
		opts.MaxRedirects = 5
	}
	if opts.MaxBodyBytes <= 0 {
		opts.MaxBodyBytes = 5 << 20
	}
	if opts.MaxDecompressedBytes <= 0 {
		opts.MaxDecompressedBytes = 8 << 20
	}
	guard := NewGuard(
		WithAllowedPorts(opts.AllowedPorts),
		WithResolver(opts.Resolver),
		WithLoopbackAllowed(opts.AllowLoopback),
	)
	transport := &http.Transport{
		DialContext:         guard.DialContext,
		DisableCompression:  true,
		Proxy:               nil,
		MaxIdleConns:        40,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	c := &Client{
		opts:      opts,
		guard:     guard,
		transport: transport,
		http: &http.Client{
			Transport: transport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) > 5 { // 内部请求（robots.txt）用保守上限
					return &RedirectError{Limit: 5}
				}
				return guard.CheckURL(req.URL)
			},
		},
		robots: newRobotsCache(),
		log:    opts.Logger,
	}
	if c.log == nil {
		c.log = slog.Default()
	}
	return c, nil
}

// Validators 是条件请求的凭证（F-09 B-09-02）。
// 由调用方持久化（正式系统存 blogs 表，见 README 的 schema 缺口记录），
// 下一轮抓取时原样传入。
type Validators struct {
	ETag         string
	LastModified string
}

// FetchResult 是一次成功外呼的结果。
type FetchResult struct {
	RequestedURL string // 调用方传入的原始 URL
	FinalURL     string // 重定向后的最终 URL
	StatusCode   int    // 200 / 304
	NotModified  bool   // 304：调用方跳过解析（E-09-09）
	// Body 是解压后的响应体；304 时为 nil。
	Body []byte
	// ETag / LastModified 是本轮响应的验证器，供下一轮传入。
	ETag         string
	LastModified string
	ContentType  string
	// BytesRead 是网络传输字节数（压缩后口径，用于容量观察）。
	BytesRead int64
	// Redirects 是实际发生的重定向跳数。
	Redirects int
	Duration  time.Duration
}

// ---- 错误类型（Reason() 归类，X-03 §2 分段对应 E-09xx） ----

// StatusError 表示源返回了非 2xx/304（F-07 连续失败计数入口）。
type StatusError struct{ Code int }

func (e *StatusError) Error() string { return fmt.Sprintf("rss: 源返回 HTTP %d", e.Code) }

// Reason 返回枚举原因（http_4xx / http_5xx）。
func (e *StatusError) Reason() string { return fmt.Sprintf("http_%dxx", e.Code/100) }

// TooLargeError 表示响应体超上限（E-09-07：截断或拒绝；feed 截断后
// 无法解析，故选择拒绝）。
type TooLargeError struct {
	Kind string // "raw"（网络字节） | "decompressed"（解压后）
	Cap  int64
}

func (e *TooLargeError) Error() string {
	return fmt.Sprintf("rss: 响应体超上限（%s > %d 字节）", e.Kind, e.Cap)
}

// Reason 返回枚举原因（body_too_large_raw / body_too_large_decompressed）。
func (e *TooLargeError) Reason() string { return "body_too_large_" + e.Kind }

// RedirectError 表示重定向超过层数上限（E-09-08）。
type RedirectError struct{ Limit int }

func (e *RedirectError) Error() string {
	return fmt.Sprintf("rss: 重定向超过 %d 跳", e.Limit)
}

// Reason 返回枚举原因。
func (e *RedirectError) Reason() string { return "too_many_redirects" }

// UnsupportedEncodingError 表示出现不支持的 Content-Encoding（只手动
// 处理 gzip/identity）。
type UnsupportedEncodingError struct{ Encoding string }

func (e *UnsupportedEncodingError) Error() string {
	return fmt.Sprintf("rss: 不支持的 Content-Encoding %q", e.Encoding)
}

// Reason 返回枚举原因。
func (e *UnsupportedEncodingError) Reason() string { return "unsupported_encoding" }

// TimeoutError 表示单源超时（E-09-02：重试一次、仍失败计 failed）。
type TimeoutError struct{}

func (e *TimeoutError) Error() string { return "rss: 单源抓取超时" }

// Reason 返回枚举原因。
func (e *TimeoutError) Reason() string { return "timeout" }

// Reason 把外呼错误归类为枚举（F-09 §4 error_summary 的计数键）。
// 各错误类型的 Reason() 方法是枚举的唯一来源；本函数负责走错误链。
// 未知错误归 fetch_failed。
func Reason(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) || isNetTimeout(err) {
		return "timeout"
	}
	var re interface{ Reason() string }
	if errors.As(err, &re) {
		return re.Reason()
	}
	return "fetch_failed"
}

func isNetTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// rawResponse 是 get() 的内部产物（body 仅在 2xx 时读取）。
type rawResponse struct {
	StatusCode int
	Header     http.Header
	Body       []byte
	BytesRead  int64
	Redirects  int
	FinalURL   string
}

// Fetch 按 T-2.9 策略抓取一个 feed URL。
func (c *Client) Fetch(ctx context.Context, rawURL string, v Validators) (*FetchResult, error) {
	start := time.Now()

	u, err := c.guard.CheckRawURL(rawURL)
	if err != nil {
		return nil, err // *BlockedError（E-09-06）或 URL 非法
	}
	if allowed, rerr := c.robotsAllowed(ctx, u); !allowed {
		return nil, &BlockedError{Rule: RuleRobotsDeny, Host: u.Host}
	} else if rerr != nil {
		// robots.txt 获取失败：按放行处理（见 robots.go 文件头取舍），记 warn。
		c.log.Warn("robots_fetch_failed", "feature", "F-09", "host", u.Host, "error_code", Reason(rerr))
	}

	fctx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	headers := map[string]string{}
	if v.ETag != "" {
		headers["If-None-Match"] = v.ETag
	}
	if v.LastModified != "" {
		headers["If-Modified-Since"] = v.LastModified
	}

	res, err := c.get(fctx, u, headers, c.opts.MaxBodyBytes, c.opts.MaxDecompressedBytes)
	if err != nil {
		return nil, wrapTimeout(err)
	}

	fr := &FetchResult{
		RequestedURL: rawURL,
		FinalURL:     res.FinalURL,
		StatusCode:   res.StatusCode,
		Body:         res.Body,
		ContentType:  res.Header.Get("Content-Type"),
		BytesRead:    res.BytesRead,
		Redirects:    res.Redirects,
		Duration:     time.Since(start),
	}
	switch {
	case res.StatusCode == http.StatusNotModified:
		fr.NotModified = true
		// 304 响应一般不回显验证器：沿用上一轮传入值。
		fr.ETag, fr.LastModified = v.ETag, v.LastModified
		fr.Body = nil
	case res.StatusCode >= 200 && res.StatusCode < 300:
		fr.ETag = res.Header.Get("ETag")
		fr.LastModified = res.Header.Get("Last-Modified")
	default:
		return nil, &StatusError{Code: res.StatusCode}
	}
	return fr, nil
}

// Guard 返回 SSRF 白名单（T-2.10）。解析层用它做条目 URL 的
// 内网字面量检查（F-10 E-10-03）；组合根不得绕过 Client 另行外呼。
func (c *Client) Guard() *Guard { return c.guard }

// get 执行一次 GET：手动 gzip、双上限、重定向逐跳 SSRF 校验、跳数计数。
func (c *Client) get(ctx context.Context, u *url.URL, headers map[string]string, rawCap, decompCap int64) (*rawResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/feed+json, application/json, application/xml;q=0.9, text/xml;q=0.8, */*;q=0.5")
	// 手动声明 gzip（transport 已关掉自动解压），两层大小上限才都由本层掌控。
	req.Header.Set("Accept-Encoding", "gzip")
	for k, val := range headers {
		req.Header.Set(k, val)
	}

	hops := 0
	cli := &http.Client{
		Transport: c.transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			hops = len(via)
			if len(via) > c.opts.MaxRedirects {
				return &RedirectError{Limit: c.opts.MaxRedirects}
			}
			// 每一跳重新过白名单（X-04 S-01）。
			return c.guard.CheckURL(req.URL)
		},
	}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	out := &rawResponse{
		StatusCode: resp.StatusCode,
		Header:     resp.Header,
		Redirects:  hops,
		FinalURL:   resp.Request.URL.String(),
	}
	// 只在 2xx 时读体；304/错误状态直接关连接，不浪费带宽。
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return out, nil
	}
	// Content-Length 先行拒绝（不下载超限响应体）。
	if resp.ContentLength > rawCap {
		return nil, &TooLargeError{Kind: "raw", Cap: rawCap}
	}
	raw, err := readWithCap(resp.Body, rawCap, "raw")
	if err != nil {
		return nil, err
	}
	out.BytesRead = int64(len(raw))

	enc := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	switch enc {
	case "", "identity":
		out.Body = raw
	case "gzip":
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("rss: gzip 解压失败: %w", err)
		}
		defer zr.Close()
		body, err := readWithCap(zr, decompCap, "decompressed")
		if err != nil {
			return nil, err
		}
		out.Body = body
	default:
		return nil, &UnsupportedEncodingError{Encoding: enc}
	}
	return out, nil
}

// readWithCap 读取至多 cap+1 字节；超过 cap 返回 TooLargeError（拒绝
// 而非截断：XML 截断必然解析失败，E-09-07）。kind 标记超限口径。
func readWithCap(r io.Reader, cap int64, kind string) ([]byte, error) {
	if cap <= 0 {
		return io.ReadAll(r)
	}
	b, err := io.ReadAll(io.LimitReader(r, cap+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > cap {
		return nil, &TooLargeError{Kind: kind, Cap: cap}
	}
	return b, nil
}

// wrapTimeout 把 context 超时归一为 TimeoutError，其余错误透传。
func wrapTimeout(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || isNetTimeout(err) {
		return &TimeoutError{}
	}
	return err
}

// robotsCaps 是 robots.txt 的独立上限（小文件，256 KiB 足够）。
func (c *Client) robotsCaps() (raw, decomp int64) {
	const robotsRaw = 256 << 10
	raw, decomp = robotsRaw, int64(1<<20)
	if c.opts.MaxBodyBytes < raw {
		raw = c.opts.MaxBodyBytes
	}
	if c.opts.MaxDecompressedBytes < decomp {
		decomp = c.opts.MaxDecompressedBytes
	}
	return raw, decomp
}
