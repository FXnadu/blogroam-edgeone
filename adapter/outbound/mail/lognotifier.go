package mail

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"blogroam/core/model"
	"blogroam/core/port"
)

// ErrLogOnlyNotDelivered 表示当前是日志模式，消息没有真实投递。
// worker 见到它会把 outbox 置为 failed（而非 sent），避免「队列显示成功、
// 用户实际收不到」的静默降级。
var ErrLogOnlyNotDelivered = errors.New("mail: log-only mode, message not delivered")

// LogNotifier 是 port.Notifier 的本地开发实现：只记录一条结构化日志，
// 并明确返回 ErrLogOnlyNotDelivered。它不再把「打印日志」当作发送成功。
//
// 生产模式（APP_ENV=production）不会装配本实现：未配置 SMTP 时 serve 直接
// 拒绝启动；只有 APP_ENV=development 才允许日志模式（F-11 §6）。
type LogNotifier struct {
	log *slog.Logger
}

// 编译期断言：实现 port.Notifier。
var _ port.Notifier = (*LogNotifier)(nil)

// NewLogNotifier 构造（组合根装配；logger 为 nil 时用 slog.Default）。
func NewLogNotifier(log *slog.Logger) *LogNotifier {
	if log == nil {
		log = slog.Default()
	}
	return &LogNotifier{log: log}
}

// Send 记录一条「未投递」日志。recipient 按 F-11 §4 脱敏：邮箱只保留域名。
func (n *LogNotifier) Send(_ context.Context, m *model.OutboxMessage) error {
	if m == nil {
		return fmt.Errorf("mail: send nil message")
	}
	n.log.Warn("mail_log_not_delivered", "feature", "F-11",
		"outbox_id", m.ID, "kind", string(m.Kind),
		"recipient", maskRecipient(m.Recipient), "channel", string(m.Channel))
	return ErrLogOnlyNotDelivered
}

// maskRecipient 脱敏（X-04 / F-11 §9：邮箱不对外展示、日志脱敏）。
// user:<id> 原样（非敏感）；email:<addr> 只保留域名与首字符。
func maskRecipient(r string) string {
	addr, ok := strings.CutPrefix(r, "email:")
	if !ok {
		return r
	}
	local, domain, found := strings.Cut(addr, "@")
	if !found {
		return "email:<invalid>"
	}
	if local == "" {
		return "email:*@" + domain
	}
	return "email:" + local[:1] + "*@" + domain
}
