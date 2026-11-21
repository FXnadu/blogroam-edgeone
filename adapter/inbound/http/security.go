package httpapi

// security.go 实现 X-01 §3 的四档限流与 X-04 S-04 的同源（CSRF）校验。
// 两者都是入口层中间件，由组合根通过 Deps.Security 显式启用；骨架
// New(Deps{}) 与单测保持零行为变化。

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// SecurityConfig 是限流 / CSRF 的装配参数（值来自 X-05 的 RATE_LIMIT_* 键）。
// Enabled=false 时两个中间件都不注册；阈值 ≤0 的档位回落到 X-01 §3 默认值。
type SecurityConfig struct {
	Enabled        bool
	Strict         int      // 10 次/分：登录、提交、认证类
	Search         int      // 60 次/分：公开搜索（LIKE 扫描，成本高于 feed）
	Medium         int      // 120 次/分：其余写端点、管理端
	Loose          int      // 1200 次/分：公开读
	IPAggregate    int      // 12000 次/分：单 IP 总量（跨端点，v1.16）
	TrustedOrigins []string // 反代场景下额外可信的 host（如 PUBLIC_BASE_URL）
}

// DefaultSecurityConfig 与 X-01 §3（v1.16）一致。
func DefaultSecurityConfig() SecurityConfig {
	return SecurityConfig{Enabled: true, Strict: 10, Search: 60, Medium: 120, Loose: 1200, IPAggregate: 12000}
}

func (c *SecurityConfig) normalize() {
	d := DefaultSecurityConfig()
	if c.Strict <= 0 {
		c.Strict = d.Strict
	}
	if c.Search <= 0 {
		c.Search = d.Search
	}
	if c.Medium <= 0 {
		c.Medium = d.Medium
	}
	if c.Loose <= 0 {
		c.Loose = d.Loose
	}
	if c.IPAggregate <= 0 {
		c.IPAggregate = d.IPAggregate
	}
}

// ---- 限流（固定窗口，按 IP + 端点，窗口 1 分钟）----

type rateWindow struct {
	start time.Time
	count int
}

type rateLimiter struct {
	mu        sync.Mutex
	windows   map[string]*rateWindow
	lastSweep time.Time
	now       func() time.Time
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{windows: make(map[string]*rateWindow), now: time.Now}
}

// allow 在窗口内计数；超限返回 false。每次调用顺带做一次低频清扫，
// 避免长时间运行后 map 无限增长（单进程内存上限 512M，X-05）。
func (l *rateLimiter) allow(key string, limit int, window time.Duration) bool {
	now := l.now()
	bucket := now.Truncate(window)
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastSweep) > 5*time.Minute {
		for k, w := range l.windows {
			if now.Sub(w.start) > 2*window {
				delete(l.windows, k)
			}
		}
		l.lastSweep = now
	}
	w := l.windows[key]
	if w == nil || !w.start.Equal(bucket) {
		l.windows[key] = &rateWindow{start: bucket, count: 1}
		return true
	}
	if w.count >= limit {
		return false
	}
	w.count++
	return true
}

// securityClass 按 X-01 §3 给请求分档。
func (s *server) securityClass(r *http.Request) (class string, limit int) {
	p := r.URL.Path
	strict := p == "/api/v1/auth/magic-link" ||
		p == "/api/v1/auth/magic-link/verify-code" || // F-04 v0.4 验证码登录（X-01 §3 严格档）
		p == "/api/v1/auth/password/login" || // F-04 v0.6 密码登录（严格档压制爆破）
		p == "/api/v1/auth/password" || // F-04 v0.6 改密（防会话被盗后爆破旧密码）
		p == "/api/v1/auth/email/change/code" || // F-04 v0.11 换绑：向旧邮箱发码
		p == "/api/v1/auth/email/change" || // F-04 v0.11 换绑：校验旧密码 / 验证码
		(strings.HasPrefix(p, "/api/v1/auth/") && strings.HasSuffix(p, "/verify")) ||
		p == "/api/v1/submissions" || strings.HasPrefix(p, "/api/v1/submissions/") ||
		// F-15 匿名反馈：无登录门槛，严格档是它唯一的灌水成本（X-01 §3）。
		p == "/api/v1/feedback"
	switch {
	case strict:
		return "strict", s.deps.Security.Strict
	case p == "/api/v1/search":
		// 公开搜索独立成档（v1.15）：它是公开读、但单次 LIKE 扫描成本高，
		// 既不该拿公开读的 1200/分，也不该跟登录共用 10/分会误伤 CGNAT 后的读者。
		return "search", s.deps.Security.Search
	case isWriteMethod(r.Method) || strings.HasPrefix(p, "/api/v1/admin"):
		return "medium", s.deps.Security.Medium
	default:
		return "loose", s.deps.Security.Loose
	}
}

func isWriteMethod(m string) bool {
	switch m {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// rateLimit 只保护 /api/v1/*；静态与 SSR 页由站点自身的最简限流承接。
//
// v1.16 起判两道桶（X-01 §3）：先按**单 IP 总量**判，再按 **IP + 具体路径**的分端点桶判。
// 顺序是有意的——总量闸必须对全部 /api/v1 请求计数，包括随后被分端点桶拒掉的那些，
// 否则「每换一个路径就多领一份配额」的扫描方能在总量维度上隐身。
//
// 实测依据（2026-11-17 本机）：同一 IP 打 1500 个不同 /api/v1/blogs/{id} 一条 429 都没有
// （每路径各领 1200/分）；而 1000 人 NAT 的同步首屏实测 4003 次/分（4 个端点各 1000 次）
// 零 429——每端点 1000 次在宽松档 1200 内，总量 4003 离 12000 还有约 3 倍余量。
func (s *server) rateLimit(next http.Handler) http.Handler {
	lim := newRateLimiter()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v1/") {
			next.ServeHTTP(w, r)
			return
		}
		ip := clientIP(r)
		if !lim.allow(ipTotalKey(ip), s.deps.Security.IPAggregate, time.Minute) {
			s.rejectRateLimited(w, r, "E-90-03", "ip_total", s.deps.Security.IPAggregate, ip)
			return
		}
		class, limit := s.securityClass(r)
		// 分端点桶只按 IP + 端点计数，不带 cookie / 用户标识（X-01 §3）。
		if !lim.allow(ip+"|"+r.URL.Path, limit, time.Minute) {
			s.rejectRateLimited(w, r, rateLimitErrorCode(r.URL.Path), class, limit, ip)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ipTotalKey 是单 IP 总量桶的 key。前缀 "total:" 不会与分端点 key 相撞：
// 客户端地址串（IPv4 数字/点、IPv6 十六进制/冒号）不可能以 't' 或 'o' 开头。
func ipTotalKey(ip string) string { return "total:" + ip }

// rejectRateLimited 是两道桶共用的拒绝出口：Retry-After、日志与响应结构一致，
// 只有 class 与错误码不同（ip_total = 单 IP 总量闸，走横切 E-90-03；
// 分端点档沿用各档已登记的编号）。
func (s *server) rejectRateLimited(w http.ResponseWriter, r *http.Request, code, class string, limit int, ip string) {
	w.Header().Set("Retry-After", "60")
	logger().Warn("rate_limit_exceeded", "feature", "X-04",
		"class", class, "limit", limit, "ip_hash", ipFingerprint(ip),
		"path", r.URL.Path, "request_id", requestIDOf(r))
	writeError(w, r, http.StatusTooManyRequests, code,
		msgRateLimited, map[string]any{"class": class, "limit": limit})
}

// rateLimitErrorCode 用已有编号优先：搜索限流在 F-02 已定 E-02-06，
// 其余端点统一走横切 E-90-03（X-03，2026-11-14 登记）。
func rateLimitErrorCode(path string) string {
	if path == "/api/v1/search" {
		return "E-02-06"
	}
	return "E-90-03"
}

// ---- 认证猜测上限（按邮箱补齐「按 IP 速率限制」的盲区）----

// IP 限流回答的是「多快」，不回答「一共能试几次」。6 位验证码只有 10^6
// 种可能，且同一邮箱允许多条有效凭证并存，攻击者只要能换 IP（分布式、或
// 伪造 X-Forwarded-For 直连后端端口）就能持续穷举。这里按邮箱再钉两道：
//   - 申请次数：防止刷出一堆同时有效的码，把单次猜测的命中率放大 N 倍；
//   - 失败次数：超过阈值即锁定到窗口结束，与前端 IP 完全无关。
//
// 验证码与密码登录的失败次数分开计数：共用计数会让攻击者只靠猜密码（401）
// 就把同一邮箱的验证码登录一起锁死。锁定只拦「猜」，不拦「发码」——被锁的
// 用户仍能重新申请验证码，否则等于可以被人为永久挡在门外。
//
// 计数与 rateLimiter 一样是进程内状态（单机单进程部署口径），重启会清零；
// 但配合 clientIP 的可信代理判定与后端只监听 loopback，攻击者已无法靠
// 换 IP 或绕开反代把猜测总量放大。
const (
	authAttemptWindow = 15 * time.Minute
	authMaxApplies    = 5
	authMaxFailures   = 5
	authBodyLimit     = 64 << 10
)

// authAttempt 按邮箱记录认证尝试；验证码与密码登录各自独立累计失败。
type authAttempt struct {
	windowStart time.Time
	applies     int

	codeFailures        int
	codeLockedUntil     time.Time
	passwordFailures    int
	passwordLockedUntil time.Time
}

type authAttemptLimiter struct {
	mu      sync.Mutex
	byEmail map[string]*authAttempt
	now     func() time.Time
}

func newAuthAttemptLimiter() *authAttemptLimiter {
	return &authAttemptLimiter{byEmail: make(map[string]*authAttempt), now: time.Now}
}

// state 在窗口滚动时清零计数；锁定独立计时，不因窗口滚动提前解除。
func (l *authAttemptLimiter) state(email string) *authAttempt {
	now := l.now()
	a := l.byEmail[email]
	if a == nil {
		a = &authAttempt{windowStart: now}
		l.byEmail[email] = a
	}
	if now.Sub(a.windowStart) >= authAttemptWindow {
		a.windowStart, a.applies = now, 0
		a.codeFailures, a.passwordFailures = 0, 0
	}
	return a
}

// allowApply 只限制「同一窗口能申请几次码」，不受失败锁定影响：
// 锁定是为了挡猜码，不是禁止用户重新取码。
func (l *authAttemptLimiter) allowApply(email string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.state(email)
	a.applies++
	return a.applies <= authMaxApplies
}

func (l *authAttemptLimiter) allowCodeVerify(email string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.now().Before(l.state(email).codeLockedUntil)
}

func (l *authAttemptLimiter) allowPasswordLogin(email string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.now().Before(l.state(email).passwordLockedUntil)
}

func (l *authAttemptLimiter) recordCodeFailure(email string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.state(email)
	a.codeFailures++
	if a.codeFailures >= authMaxFailures {
		a.codeLockedUntil = l.now().Add(authAttemptWindow)
	}
}

func (l *authAttemptLimiter) recordCodeSuccess(email string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.state(email)
	a.codeFailures = 0
	a.codeLockedUntil = time.Time{}
}

func (l *authAttemptLimiter) recordPasswordFailure(email string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.state(email)
	a.passwordFailures++
	if a.passwordFailures >= authMaxFailures {
		a.passwordLockedUntil = l.now().Add(authAttemptWindow)
	}
}

func (l *authAttemptLimiter) recordPasswordSuccess(email string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.state(email)
	a.passwordFailures = 0
	a.passwordLockedUntil = time.Time{}
}

func normalizeAttemptEmail(v string) string {
	return strings.ToLower(strings.TrimSpace(v))
}

// authAttemptGuard 只拦截三个认证端点；其余请求零开销透传。
// body 需要读一次才能拿到 email，读完立刻放回，handler 行为不变。
func (s *server) authAttemptGuard(next http.Handler) http.Handler {
	lim := newAuthAttemptLimiter()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		isApply := r.Method == http.MethodPost && p == "/api/v1/auth/magic-link"
		isCodeVerify := r.Method == http.MethodPost && p == "/api/v1/auth/magic-link/verify-code"
		isPasswordLogin := r.Method == http.MethodPost && p == "/api/v1/auth/password/login"
		if !isApply && !isCodeVerify && !isPasswordLogin {
			next.ServeHTTP(w, r)
			return
		}

		body, err := io.ReadAll(io.LimitReader(r.Body, authBodyLimit+1))
		if err != nil || len(body) > authBodyLimit {
			// 413 暂沿用已登记的 E-90-03（X-03 §2），用 details.reason 区分，
			// 不新造未登记编号。
			writeError(w, r, http.StatusRequestEntityTooLarge, "E-90-03",
				msgBodyTooLarge, map[string]any{"reason": "body_too_large"})
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var req struct {
			Email string `json:"email"`
		}
		_ = json.Unmarshal(body, &req)
		email := normalizeAttemptEmail(req.Email)
		if email == "" {
			// 邮箱缺失 / 格式错误交给 handler 走统一错误口径，不提前泄露判定。
			next.ServeHTTP(w, r)
			return
		}
		switch {
		case isApply:
			if !lim.allowApply(email) {
				s.rejectAuthAttempt(w, r, "apply_capped")
				return
			}
		case isCodeVerify:
			if !lim.allowCodeVerify(email) {
				s.rejectAuthAttempt(w, r, "verify_locked")
				return
			}
		default:
			if !lim.allowPasswordLogin(email) {
				s.rejectAuthAttempt(w, r, "verify_locked")
				return
			}
		}

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		switch {
		case isCodeVerify:
			switch {
			case rec.status >= 200 && rec.status < 300:
				lim.recordCodeSuccess(email)
			case rec.status == http.StatusBadRequest, rec.status == http.StatusUnauthorized:
				// 错码 / 失效码是 400（E-04-08 / E-04-09），密码错是 401；
				// 两者都要计入，否则 6 位码的按邮箱锁定永远不会触发。
				// 403 是同源 / 权限拒绝，计入会误锁正常用户。
				lim.recordCodeFailure(email)
			}
		case isPasswordLogin:
			switch {
			case rec.status >= 200 && rec.status < 300:
				lim.recordPasswordSuccess(email)
			case rec.status == http.StatusUnauthorized:
				lim.recordPasswordFailure(email)
			}
		}
	})
}

func (s *server) rejectAuthAttempt(w http.ResponseWriter, r *http.Request, reason string) {
	w.Header().Set("Retry-After", "900")
	logger().Warn("auth_attempt_capped", "feature", "X-04",
		"reason", reason, "path", r.URL.Path, "request_id", requestIDOf(r))
	message := msgAuthAttemptCapped
	if reason == "apply_capped" {
		message = msgCodeApplyCapped
	}
	writeError(w, r, http.StatusTooManyRequests, "E-90-03",
		message, map[string]any{"class": "strict"})
}

// clientIP 只用于限流分桶与哈希日志，不做身份判断。
//
// 安全口径（X-04 S-04）：X-Forwarded-For 是**客户端可控**的请求头，直接取
// 首值等于让攻击者每次换一个假 IP 就换一个限流桶。因此只有 TCP 对端确实
// 是本机反代（loopback）时才采信该头，且取**最后一个**值——生产 Caddy 用
// header_up 把它覆盖成单一真实客户端 IP，客户端伪造的前缀即使被透传也不会
// 落在最后一位。直连后端端口时一律用 RemoteAddr，无法伪造。
//
// 若未来 Caddy 与 Go 不在同一台机器，需要显式配置可信代理网段再放宽这里，
// 不要简单改回「无条件信任 XFF」。
func clientIP(r *http.Request) string {
	remote := r.RemoteAddr
	if host, _, err := net.SplitHostPort(remote); err == nil {
		remote = host
	}
	if ip := net.ParseIP(remote); ip != nil && ip.IsLoopback() {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				return last
			}
		}
	}
	return remote
}

func ipFingerprint(ip string) string {
	sum := sha256.Sum256([]byte(ip))
	return hex.EncodeToString(sum[:])[:16]
}

// ---- CSRF / 同源校验（X-04 S-04）----

func (s *server) sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isWriteMethod(r.Method) || !strings.HasPrefix(r.URL.Path, "/api/v1/") {
			next.ServeHTTP(w, r)
			return
		}
		origin := r.Header.Get("Origin")
		if origin == "" {
			origin = r.Header.Get("Referer")
		}
		if origin == "" {
			// 非浏览器客户端（curl / 运维脚本 / 单测）没有来源头：
			// 不带会话 cookie 时无 CSRF 风险，放行；带 cookie 的写请求
			// 必须给出来源，否则按跨站伪造拒绝。
			if _, err := r.Cookie(sessionCookieName); err == nil {
				s.rejectOrigin(w, r, "missing")
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || !s.originAllowed(u.Host, r.Host) {
			s.rejectOrigin(w, r, "mismatch")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *server) originAllowed(originHost, requestHost string) bool {
	oh, rh := hostOnly(originHost), hostOnly(requestHost)
	if oh == "" {
		return false
	}
	if strings.EqualFold(oh, rh) {
		return true
	}
	for _, trusted := range s.deps.Security.TrustedOrigins {
		if th := hostOnly(trusted); th != "" && strings.EqualFold(th, oh) {
			return true
		}
	}
	return false
}

func (s *server) rejectOrigin(w http.ResponseWriter, r *http.Request, reason string) {
	logger().Warn("csrf_rejected", "feature", "X-04",
		"reason", reason, "path", r.URL.Path, "request_id", requestIDOf(r))
	writeError(w, r, http.StatusForbidden, "E-90-04",
		msgSameOriginRejected, map[string]any{"reason": reason})
}

// hostOnly 去掉 scheme / 端口，只留主机名（反代后 Go 看到的 Host 可能带
// 内部端口，而浏览器 Origin 只带公共域名，故按主机名比较）。
func hostOnly(v string) string {
	v = strings.TrimSpace(v)
	if strings.Contains(v, "://") {
		if u, err := url.Parse(v); err == nil {
			v = u.Host
		}
	}
	if h, _, err := net.SplitHostPort(v); err == nil {
		return strings.ToLower(h)
	}
	return strings.ToLower(v)
}
