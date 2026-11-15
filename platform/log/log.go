// Package log 构造符合 X-03 §3 的 slog 结构化日志。
//
// 每条日志必备字段：ts（北京时间 ISO 8601）、level、msg（简短英文事件名）、
// component（serve / crawl / admin / mailworker）；常用附加字段（request_id、
// feature、blog_id 等）由调用点用 slog 参数追加，本包不固定。
package log

import (
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"
)

// beijing 时间口径：日志 ts 用北京时间（X-02 §1.2 / X-03 §3）。
var beijing = time.FixedZone("Asia/Shanghai", 8*60*60)

// Beijing 返回全站统一的北京时间口径（X-02 §1.2）。日志 ts 与 API 输出的
// ISO 8601 都从这里取，单点定义，避免各包自行 FixedZone 造成漂移。
func Beijing() *time.Location { return beijing }

// New 返回带 component 属性的 JSON logger（journald 友好，X-05 §2）。
// level 取 X-05 的 LOG_LEVEL；非法值回落 info 并在 stderr 提示一次。
func New(component, level string) *slog.Logger {
	lvl, ok := parseLevel(level)
	if !ok {
		fmt.Fprintf(os.Stderr, "log: 无法识别的 LOG_LEVEL %q，回落 info\n", level)
	}
	h := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: lvl,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				a.Value = slog.StringValue(a.Value.Time().In(beijing).Format(time.RFC3339))
			}
			return a
		},
	})
	return slog.New(h).With("component", component)
}

func parseLevel(s string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	default:
		return slog.LevelInfo, false
	}
}
