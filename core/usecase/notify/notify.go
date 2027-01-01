// Package notify 承载通知入队（F-11 / T-2.4 / T-4.6）。
//
// 边界：用例与订阅者只调 port.OutboxWriter（写表、短事务、无网络 I/O）；
// 邮件发送由 cmd/serve 注册的后台 worker 完成，crawl 进程不注入 Notifier。
// v0.3 去账号后删除站内提示（notifications 表与 inbox 通道），只保留邮件。
package notify

import (
	"context"
	"fmt"

	"blogroam/core/model"
	"blogroam/core/port"
)

// UseCase 是通知用例（组合根装配：notify.New(outbox, clock)）。
type UseCase struct {
	outbox port.OutboxWriter
	clock  port.Clock
}

// New 构造。
func New(outbox port.OutboxWriter, clock port.Clock) *UseCase {
	return &UseCase{outbox: outbox, clock: clock}
}

// Enqueue 实现 port.OutboxWriter：幂等入队（C-13）。
func (uc *UseCase) Enqueue(ctx context.Context, m *model.OutboxMessage) error {
	if uc.outbox == nil {
		return fmt.Errorf("notify: 未装配 OutboxWriter")
	}
	return uc.outbox.Enqueue(ctx, m)
}

// Notify 构造并写入一条业务通知（T-4.6 的认领 / 审核 / 源异常接入点）。
// refID 与 recipient 组成幂等键：重复事件不会重复发信（C-13）。
func (uc *UseCase) Notify(ctx context.Context, kind model.OutboxKind, refID, recipient, payload string, channel model.OutboxChannel) error {
	return uc.Enqueue(ctx, &model.OutboxMessage{
		Kind:      kind,
		RefID:     refID,
		Recipient: recipient,
		Payload:   payload,
		Channel:   channel,
	})
}

// 收件人 "email:<小写地址>" 的构造见 model.EmailRecipient（结构 §4.1 / §10 指标 5）。

// 领域事件 SourceBecameUnhealthy / SourceRecovered 由 health 用例发布；
// 通知的收件人必须按认领关系解析（claims 表），事件载荷只有 ID，
// 因此实际入队由 health 用例完成，订阅者只做无网络 I/O 的缓存失效
// 与审计日志（结构 §8：订阅者禁止发邮件 / 发外部 HTTP）。
