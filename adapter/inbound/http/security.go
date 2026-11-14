package httpapi

// security.go 实现 X-01 §3 的三档限流与 X-04 S-04 的同源（CSRF）校验。
// 两者都是入口层中间件，由组合根通过 Deps.Security 显式启用；骨架
// New(Deps{}) 与单测保持零行为变化。

import (
	"crypto/sha256"
	"encoding/hex"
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
	Strict         int      // 10 次/分：搜索、登录、提交
	Medium         int      // 60 次/分：其余写端点、管理端
	Loose          int      // 300 次/分：公开读
	TrustedOrigins []string // 反代场景下额外可信的 host（如 PUBLIC_BASE_URL）
}

// DefaultSecurityConfig 与 X-01 §3 冻结表一致。
func DefaultSecurityConfig() SecurityConfig {
	return SecurityConfig{Enabled: true, Strict: 10, Medium: 60, Loose: 300}
}

func (c *SecurityConfig) normalize() {
	d := DefaultSecurityConfig()
	if c.Strict <= 0 {
		c.Strict = d.Strict
	}
	if c.Medium <= 0 {
		c.Medium = d.Medium
	}
	if c.Loose <= 0 {
		c.Loose = d.Loose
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
	strict := p == "/api/v1/search" ||
		p == "/api/v1/auth/magic-link" ||
		p == "/api/v1/auth/magic-link/verify-code" || // F-04 v0.4 验证码登录（X-01 §3 严格档）
		(strings.HasPrefix(p, "/api/v1/auth/") && strings.HasSuffix(p, "/verify")) ||
		p == "/api/v1/submissions" || strings.HasPrefix(p, "/api/v1/submissions/")
	switch {
	case strict:
		return "strict", s.deps.Security.Strict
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

func (s *server) rateLimit(next http.Handler) http.Handler {
	lim := newRateLimiter()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v1/") {
			next.ServeHTTP(w, r)
			return
		}
		class, limit := s.securityClass(r)
		// 只按 IP + 端点计数，不带 cookie / 用户标识（X-01 §3）。
		key := clientIP(r) + "|" + r.URL.Path
		if !lim.allow(key, limit, time.Minute) {
			w.Header().Set("Retry-After", "60")
			code := rateLimitErrorCode(r.URL.Path)
			logger().Warn("rate_limit_exceeded", "feature", "X-04",
				"class", class, "limit", limit, "ip_hash", ipFingerprint(clientIP(r)),
				"path", r.URL.Path, "request_id", requestIDOf(r))
			writeError(w, r, http.StatusTooManyRequests, code,
				"请求过于频繁，请稍后再试", map[string]any{"class": class, "limit": limit})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// rateLimitErrorCode 用已有编号优先：搜索限流在 F-02 已定 E-02-06，
// 其余端点统一走横切 E-90-03（X-03，2026-11-14 登记）。
func rateLimitErrorCode(path string) string {
	if path == "/api/v1/search" {
		return "E-02-06"
	}
	return "E-90-03"
}

// clientIP 取反代链首个 X-Forwarded-For（Caddy 会写入真实客户端 IP），
// 否则用 TCP 对端地址。仅用于限流分桶与哈希日志，不做身份判断。
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if first := strings.TrimSpace(strings.Split(xff, ",")[0]); first != "" {
			return first
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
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
		"请求来源校验失败，请从本站发起操作", map[string]any{"reason": reason})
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
