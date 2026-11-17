// Package httpapi 是 driving 适配器：chi 路由、/healthz 与 /api/v1/*。
// 契约以《docs/横切/X-01-API契约.md》v1.0 为准；错误体以 X-03 §1 为准。
// 目录名按结构 §4 为 http，包名 httpapi 避开标准库冲突（结构 §7 示例即 httpapi.New）。
package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"blogroam/platform/idgen"
)

// requestIDKey 是 request_id 在 context 中的键（X-03 §3：每条请求日志必备）。
type requestIDKey struct{}

// taskHints 把**尚未实现**的占位端点映射到负责的实现任务，写进错误体
// details.task，让前端 C 联调时能直接看到「谁在做、什么时候有」。
// T-3.1 / T-3.3 / T-3.4（B）已实现，从占位表移除。
var taskHints = []struct {
	prefix string
	task   string
}{
	{"/api/v1/claims", "T-4.3"},
	{"/api/v1/submissions", "T-4.1"},
	{"/api/v1/notifications", "T-2.4"},
	{"/api/v1/following", "T-7.1"},
	{"/api/v1/blocks", "T-8.1"},
	{"/api/v1/feedback", "T-9.1"},
	{"/api/v1/admin", "T-5.1"},
}

// New 返回装配好的 HTTP Handler（T-3.1 / T-3.3 / T-3.4 读端点已接入；
// 其余 /api/v1/* 端点仍为 501 占位，X-01 §2 契约冻结、实现逐步填充）。
func New(deps Deps) http.Handler {
	s := &server{deps: deps, flights: newFlightGroup()}
	if deps.Options.DefaultLimit == 0 {
		s.deps.Options = DefaultOptions()
	}
	if deps.Security.Enabled {
		deps.Security.normalize()
		s.deps.Security = deps.Security
	}

	r := chi.NewRouter()

	r.Use(requestID)
	r.Use(securityHeaders) // X-04：后端自身的安全头，不依赖反代是否配置
	r.Use(limitRequestBody)
	r.Use(slogRequest)
	r.Use(recoverPanics)
	// 安全基线（T-3.3 剩余 / X-04）：仅组合根显式启用时注册。
	if s.deps.Security.Enabled {
		r.Use(s.rateLimit)
		r.Use(s.sameOrigin)
		// 按邮箱的猜测次数上限：放在同源校验之后，避免把 CSRF 403 误计为猜错。
		r.Use(s.authAttemptGuard)
	}
	// F-12 / T-3.6：Cache 为 nil 时零开销透传。必须排在限流 / 同源 / 猜测
	// 上限**之后**：命中会直接 return，放在最前面等于给白名单 GET 开了一条
	// 绕开限流的通道。仍排在 Authenticate 之前，保持公开读缓存命中零查库；
	// 这也意味着白名单端点一律不得依赖 Principal（当前 5 个均无状态）。
	r.Use(s.cacheMiddleware)
	// 认证态注入 request context，受保护端点用 PrincipalFrom 读取。
	if deps.Account != nil {
		r.Use(Authenticate(deps.Account))
	}

	r.Get("/healthz", handleHealthz)

	// 公开读（X-01 §2；匿名可缓存）。
	r.Get("/api/v1/feed", s.handleFeed)
	r.Get("/api/v1/search", s.handleSearch)
	r.Get("/api/v1/blogs", s.handleBlogs)
	r.Get("/api/v1/blogs/{id}", s.handleBlogDetail)
	r.Get("/api/v1/blogs/{id}/articles", s.handleBlogArticles)

	// 认证（F-04 / T-2.1~T-2.3）：回调与申请匿名，/me、/logout 需登录。
	r.Get("/api/v1/auth/github/start", s.handleGitHubStart)
	r.Get("/api/v1/auth/github/callback", s.handleGitHubCallback)
	r.Post("/api/v1/auth/magic-link", s.handleMagicLink)
	r.Get("/api/v1/auth/magic-link/verify", s.handleMagicLinkVerify)
	r.Post("/api/v1/auth/magic-link/verify-code", s.handleMagicLinkVerifyCode) // F-04 v0.4
	r.Post("/api/v1/auth/password/login", s.handlePasswordLogin)               // F-04 v0.6 密码登录
	r.Post("/api/v1/auth/password", s.handlePasswordSet)                       // F-04 v0.6 设置/修改密码（需登录）
	r.Post("/api/v1/auth/logout", s.handleLogout)
	r.Get("/api/v1/auth/me", s.handleMe)
	r.Patch("/api/v1/auth/me", s.handleUpdateMe)                             // F-04 v0.7：修改昵称（首字即头像）
	r.Post("/api/v1/account/delete/request", s.handleRequestAccountDeletion) // F-04 v0.13：申请注销（冷静期）
	r.Post("/api/v1/account/delete/cancel", s.handleCancelAccountDeletion)   // F-04 v0.13：取消注销
	// F-04 v0.2 登录态绑定：两个入口需登录；回调复用上方 callback / verify。
	r.Get("/api/v1/auth/github/bind/start", s.handleGitHubBindStart)
	r.Post("/api/v1/auth/email/bind", s.handleEmailBind)
	// F-04 v0.11 换绑邮箱：先验旧身份，再向新邮箱发确认链接。
	r.Post("/api/v1/auth/email/change/code", s.handleEmailChangeCode)
	r.Post("/api/v1/auth/email/change", s.handleEmailChange)

	// ---- T-4.x / T-5.1：认领 / 入驻 / 通知 / 改资料 / 管理端 ----
	// 关键：新端点只在对应用例注入时注册。骨架 New(Deps{})（server_test.go /
	// auth_test.go 既有口径）不注册这些路由，其余 /api/v1/* 仍由下方占位
	// 返回 501 + taskHints，因此 taskHints 表必须保留。组合根 cmd/serve
	// 注入全部用例后，这些具体路由优先于 /api/v1/* 占位生效。
	if deps.Claims != nil {
		r.Post("/api/v1/blogs/{id}/claims", s.handleCreateClaim) // X-01 §2 / F-05 §6
		r.Post("/api/v1/claims", s.handleCreateClaim)            // 任务别名：blog_id 在请求体
		r.Get("/api/v1/claims/mine", s.handleListMyClaims)       // 个人中心：本人已认领的博客
		r.Get("/api/v1/claims/{id}", s.handleGetClaim)
		r.Post("/api/v1/claims/{id}/verify", s.handleVerifyClaim) // 服务端抓取判定
		r.Post("/api/v1/claims/{id}/abandon", s.handleAbandonClaim)
		r.Post("/api/v1/claims/{id}/decide", s.handleDecideClaim)       // 别名（handler 内校验 admin）
		r.Post("/api/v1/admin/claims/{id}/decide", s.handleDecideClaim) // X-01 §2
	}
	if deps.Submissions != nil {
		r.Post("/api/v1/submissions", s.handleCreateSubmission)
		r.Get("/api/v1/submissions/mine", s.handleListMineSubmissions)
		r.Get("/api/v1/submissions/{id}", s.handleGetSubmission)
		r.Patch("/api/v1/submissions/{id}", s.handlePatchSubmission)
		r.Post("/api/v1/submissions/{id}/resubmit", s.handleResubmitSubmission)
		r.Post("/api/v1/submissions/{id}/ownership", s.handleIssueSubmissionOwnership)         // F-06 v0.5 发起归属验证
		r.Post("/api/v1/submissions/{id}/ownership/verify", s.handleVerifySubmissionOwnership) // 服务端抓取判定
		r.Post("/api/v1/submissions/{id}/decide", s.handleDecideSubmission)                    // 任务别名
		r.Post("/api/v1/admin/submissions/{id}/decide", s.handleDecideSubmission)              // X-01 §2
	}
	if deps.Notify != nil {
		r.Get("/api/v1/notifications", s.handleListNotifications)
		r.Post("/api/v1/notifications/{id}/read", s.handleMarkReadNotification)  // X-01 §2
		r.Patch("/api/v1/notifications/{id}/read", s.handleMarkReadNotification) // 任务别名
	}
	// F-13 关注：全部需登录、用户态响应不进缓存。静态路由 /articles 先注册。
	if deps.Follow != nil {
		r.Get("/api/v1/following", s.handleListFollowing)
		r.Get("/api/v1/following/articles", s.handleFollowingArticles)
		r.Get("/api/v1/following/{blog_id}", s.handleFollowStatus)
		r.Post("/api/v1/following/{blog_id}", s.handleFollow)
		r.Delete("/api/v1/following/{blog_id}", s.handleUnfollow)
	}
	// F-14 隐藏：全部需登录、用户态响应不进缓存（与 /following 并列）。
	if deps.Blocks != nil {
		r.Get("/api/v1/blocks", s.handleListBlocks)
		r.Post("/api/v1/blocks/{blog_id}", s.handleBlock)
		r.Delete("/api/v1/blocks/{blog_id}", s.handleUnblock)
	}
	if deps.Health != nil {
		r.Patch("/api/v1/blogs/{id}/feed", s.handleChangeFeed)
	}
	// F-15 问题反馈：匿名可提（不 requireLogin），严格档限流见 security.go。
	if deps.Feedback != nil {
		r.Post("/api/v1/feedback", s.handleCreateFeedback)
	}
	if deps.Admin != nil {
		r.Patch("/api/v1/blogs/{id}", s.handlePatchBlog)
		r.Get("/api/v1/admin/stats", s.handleAdminStats)
		r.Get("/api/v1/admin/queues", s.handleAdminQueues)
		r.Get("/api/v1/admin/sources", s.handleAdminListSources)
		r.Post("/api/v1/admin/sources", s.handleAdminAddSource)
		r.Patch("/api/v1/admin/sources/{id}", s.handleAdminPatchSource)
		r.Post("/api/v1/admin/sources/{id}/retry", s.handleAdminRetrySource)
		r.Post("/api/v1/admin/sources/{id}/offline", s.handleAdminOfflineSource)
		// 文章审核（迁移 0019）：全局开关 / 待审列表 / 批量通过。
		r.Get("/api/v1/admin/settings/article-review", s.handleGetArticleReviewSetting)
		r.Patch("/api/v1/admin/settings/article-review", s.handleSetArticleReviewSetting)
		r.Get("/api/v1/admin/articles/pending", s.handleAdminPendingArticles)
		r.Post("/api/v1/admin/articles/approve", s.handleAdminApproveArticles)
	}

	// 占位：其余冻结端点在实现合入前统一返回 501 + E-90-01。
	r.HandleFunc("/api/v1/*", handlePlaceholder)

	return r
}

// ---- handlers ----

func handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, r, http.StatusOK, map[string]string{"status": "ok"})
}

func handlePlaceholder(w http.ResponseWriter, r *http.Request) {
	task := "T-3.x"
	for _, h := range taskHints {
		if len(r.URL.Path) >= len(h.prefix) && r.URL.Path[:len(h.prefix)] == h.prefix {
			task = h.task
			break
		}
	}
	writeError(w, r, http.StatusNotImplemented, "E-90-01",
		"端点尚未实现：契约见 X-01，本响应为骨架占位",
		map[string]any{"task": task, "contract": "docs/横切/X-01-API契约.md"})
}

// ---- 中间件 ----

// requestID 生成 request_id（ULID，X-03 示例形态），写入响应头与 context。
func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := idgen.New()
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey{}, id)))
	})
}

// securityHeaders 是后端自身的响应头基线（X-04）。生产反代（Caddy）会
// 再下发一份更完整的头，但直连 HTTP_PORT / 本地 dev 代理同样要有基线——
// 不能把安全性完全寄托在部署层配置上。注意：CSP 必须设在返回 HTML 的
// 那一层（Caddy 静态站），JSON API 的 CSP 不会约束前端页面。
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

// limitRequestBody 给所有 API 请求体设上限（X-04 S-05）。
// 各 handler 的 json.NewDecoder(r.Body) 本身没有上限，2C2G 单机可以被几个
// 并发超大 body 打满内存。MaxBytesReader 在读取超限时截断并返回错误，
// handler 忽略解码错误后统一落到字段校验（400），内存不会被撑爆。
// 认证端点另有 authAttemptGuard 的显式 413 响应。
func limitRequestBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			r.Body = http.MaxBytesReader(w, r.Body, authBodyLimit)
		}
		next.ServeHTTP(w, r)
	})
}

// slogRequest 每请求一条结构化日志（X-03 §3：request_id / 耗时 / 状态码）。
func slogRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		logRequest(r, rec.status, time.Since(start))
	})
}

// recoverPanics 兜底 panic：5xx + E-90-02，日志含堆栈不含请求体（X-03 §4/§5）。
func recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				logger().Error("http_panic_recovered",
					"request_id", requestIDOf(r),
					"method", r.Method,
					"path", r.URL.Path,
					"panic", toString(rec),
					"stack", string(debug.Stack()),
				)
				// 响应头可能已写出，尽力而为
				writeError(w, r, http.StatusInternalServerError, "E-90-02",
					"服务内部错误，请稍后重试", nil)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// ---- 辅助 ----

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// errorBody 是 X-03 §1 的统一错误响应体。
type errorBody struct {
	Error errorFields `json:"error"`
}

type errorFields struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	RequestID string         `json:"request_id"`
	Details   map[string]any `json:"details,omitempty"`
}

func writeError(w http.ResponseWriter, r *http.Request, status int, code, message string, details map[string]any) {
	body := errorBody{Error: errorFields{
		Code:      code,
		Message:   message,
		RequestID: requestIDOf(r),
		Details:   details,
	}}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeJSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func requestIDOf(r *http.Request) string {
	if v, ok := r.Context().Value(requestIDKey{}).(string); ok {
		return v
	}
	return ""
}

func toString(v any) string {
	if err, ok := v.(error); ok {
		return err.Error()
	}
	if s, ok := v.(string); ok {
		return s
	}
	return "unknown panic"
}
