// Package notify 承载通知入队与站内提示（F-11 / T-2.4 / T-4.6）。
//
// 边界：用例与订阅者只调 port.OutboxWriter（写表、短事务、无网络 I/O）；
// 邮件发送由 cmd/serve 注册的后台 worker 完成，crawl 进程不注入 Notifier。
// 站内提示写 notifications 表，与 outbox 分离，邮件通道失败不影响展示。
package notify

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"blogroam/core/model"
	"blogroam/core/port"
)

// InboxWriter 是站内提示表的窄视图（adapter/outbound/sqlite 结构性满足）。
type InboxWriter interface {
	Put(ctx context.Context, userID, kind, refID, payload string, createdAt int64) error
	List(ctx context.Context, userID string, limit int) ([]Notification, int, error)
	MarkRead(ctx context.Context, userID, id string, now int64) (bool, error)
}

// Notification 是一条站内提示（F-11 §4；payload 为 JSON，不含正文与 token 明文）。
type Notification struct {
	ID        string
	Kind      string
	RefID     string
	Payload   string
	ReadAt    int64
	CreatedAt int64
}

// UseCase 是通知用例（组合根装配：notify.New(outbox, inbox, clock)）。
type UseCase struct {
	outbox port.OutboxWriter
	inbox  InboxWriter
	clock  port.Clock
}

// New 构造；inbox 可为 nil（只发邮件、不落站内提示，单测场景）。
func New(outbox port.OutboxWriter, inbox InboxWriter, clock port.Clock) *UseCase {
	return &UseCase{outbox: outbox, inbox: inbox, clock: clock}
}

// Enqueue 实现 port.OutboxWriter：先幂等入队（C-13），再为 user: 收件人
// 写站内提示。站内写入失败只记日志、不判业务失败（E-11-01：邮件不可用
// 时站内提示照常；反过来也不拖垮业务）。
func (uc *UseCase) Enqueue(ctx context.Context, m *model.OutboxMessage) error {
	if uc.outbox == nil {
		return fmt.Errorf("notify: 未装配 OutboxWriter")
	}
	if err := uc.outbox.Enqueue(ctx, m); err != nil {
		return err
	}
	if uc.inbox == nil || m == nil || m.Channel == model.OutboxChannelEmail {
		return nil
	}
	if !strings.HasPrefix(m.Recipient, "user:") {
		return nil
	}
	now := uc.clock.Now().Unix()
	userID := strings.TrimPrefix(m.Recipient, "user:")
	if err := uc.inbox.Put(ctx, userID, string(m.Kind), m.RefID, m.Payload, now); err != nil {
		slog.WarnContext(ctx, "notify_inbox_write_failed", "feature", "F-11",
			"outbox_id", m.ID, "error", err.Error())
	}
	return nil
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

// UserRecipient 构造 user:<id> 收件人。
func UserRecipient(id model.UserID) string { return "user:" + id.String() }

// List 返回当前用户的站内提示与未读数（F-11 §6）。
func (uc *UseCase) List(ctx context.Context, userID model.UserID, limit int) ([]Notification, int, error) {
	if uc.inbox == nil {
		return []Notification{}, 0, nil
	}
	return uc.inbox.List(ctx, userID.String(), limit)
}

// MarkRead 标记已读；不是本人的通知返回 false（E-11-04 → 403）。
func (uc *UseCase) MarkRead(ctx context.Context, userID model.UserID, id string) (bool, error) {
	if uc.inbox == nil {
		return false, nil
	}
	return uc.inbox.MarkRead(ctx, userID.String(), id, uc.clock.Now().Unix())
}

// 领域事件 SourceBecameUnhealthy / SourceRecovered 由 health 用例发布；
// 通知的收件人必须按认领关系解析（claims 表），事件载荷只有 ID，
// 因此实际入队由 health 用例完成，订阅者只做无网络 I/O 的缓存失效
// 与审计日志（结构 §8：订阅者禁止发邮件 / 发外部 HTTP）。
