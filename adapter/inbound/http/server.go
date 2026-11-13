// Package httpapi 是 driving 适配器：chi 路由、/healthz 与 /api/v1/*。
// 契约以《docs/横切/X-01-API契约.md》v1.0 为准；错误体以 X-03 §1 为准。
// 目录名按结构 §4 为 http，包名 httpapi 避开标准库冲突（结构 §7 示例即 httpapi.New）。
package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/go-chi/chi/v5"

	"blogroam/platform/idgen"
)

// requestIDKey 是 request_id 在 context 中的键（X-03 §3：每条请求日志必备）。
type requestIDKey struct{}

// taskHints 把占位端点映射到负责的实现任务，写进错误体 details.task，
// 让前端 C 联调时能直接看到「谁在做、什么时候有」。
var taskHints = []struct {
	prefix string
	task   string
}{
	{"/api/v1/feed", "T-3.1"},
	{"/api/v1/search", "T-3.3"},
	{"/api/v1/blogs", "T-3.4"},
	{"/api/v1/claims", "T-4.3"},
	{"/api/v1/submissions", "T-4.1"},
	{"/api/v1/notifications", "T-2.4"},
	{"/api/v1/auth", "T-2.1"},
	{"/api/v1/admin", "T-5.1"},
}

// New 返回装配好的 HTTP Handler。
// 用例注入（feed/search/claims/...）随对应任务扩展签名；T-1.6 先提供
// /healthz 与 /api/v1/* 占位（X-01 §2 端点已冻结，实现逐步填充）。
func New() http.Handler {
	r := chi.NewRouter()

	r.Use(requestID)
	r.Use(slogRequest)
	r.Use(recoverPanics)

	r.Get("/healthz", handleHealthz)

	// 占位：X-01 §2 已冻结的全部 /api/v1/* 端点在实现合入前统一返回 501 + E-90-01。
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
		"端点尚未实现：契约见 X-01 v1.0，本响应为骨架占位",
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
