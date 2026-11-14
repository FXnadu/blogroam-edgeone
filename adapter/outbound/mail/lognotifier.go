package mail

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"blogroam/core/model"
	"blogroam/core/port"
)

// LogNotifier 是 port.Notifier 的日志实现：把「发送」记为结构化日志并视为
// 成功（站内提示场景：notifications 表的展示由 F-11 的读端点负责，邮件通道
// 待 Q-09 定案后替换为 SMTP / API provider 实现，不影响 worker 与调用方）。
//
// 意义：让 T-2.4 的结构闭环先行可验——serve 注册 worker、crawl 不注册、
// outbox 状态机可测；换真实邮件通道时只换本包实现，端口与 worker 不动
// （选型 2.5 / F-11 §6）。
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

// Send 记录一条发送日志。recipient 按 F-11 §4 脱敏：邮箱只保留域名。
func (n *LogNotifier) Send(_ context.Context, m *model.OutboxMessage) error {
	if m == nil {
		return fmt.Errorf("mail: send nil message")
	}
	n.log.Info("mail_log_send", "feature", "F-11",
		"outbox_id", m.ID, "kind", string(m.Kind),
		"recipient", maskRecipient(m.Recipient), "channel", string(m.Channel))
	return nil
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
