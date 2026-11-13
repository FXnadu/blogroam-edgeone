package httpapi

import (
	"log/slog"
	"net/http"
	"time"
)

// logger 返回当前 logger；组合根在启动时 slog.SetDefault(...)（X-03 §3）。
func logger() *slog.Logger { return slog.Default() }

// logRequest 记一条请求日志（X-03 §3：request_id / method / path / 状态 / 耗时）。
// msg 用简短英文事件名；component 属性由 slog.Default 携带（serve）。
func logRequest(r *http.Request, status int, cost time.Duration) {
	logger().Info("http_request",
		"request_id", requestIDOf(r),
		"method", r.Method,
		"path", r.URL.Path,
		"status", status,
		"duration_ms", cost.Milliseconds(),
	)
}
