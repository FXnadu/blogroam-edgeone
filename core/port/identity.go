package port

import (
	"context"
	"errors"

	"blogroam/core/model"
)

var (
	// ErrTokenNotFound 表示令牌不存在、已使用或已过期——统一对外口径，
	// 不区分具体原因，避免被拿来做令牌枚举。
	ErrTokenNotFound = errors.New("port: email token unavailable")
	// ErrTokenPurposeMismatch 表示令牌用途与请求用途不符（纵深防御）。
	ErrTokenPurposeMismatch = errors.New("port: email token purpose mismatch")
)

// EmailTokenStore 是邮箱一次性令牌的持久化窄端口（结构 §5：core 不依赖适配器）。
// Issue 只写哈希；Consume 必须原子地「校验 + 用后即焚」，条件更新
// WHERE used_at IS NULL 防并发重放；PurgeExpired 供后台清理循环调用。
type EmailTokenStore interface {
	Issue(ctx context.Context, t *model.EmailToken) error
	Consume(ctx context.Context, tokenHash string, purpose model.TokenPurpose, now int64) (*model.EmailToken, error)
	PurgeExpired(ctx context.Context, now int64) (int64, error)
}

// NoticeWriter 是通知入队的窄视图（*notify.UseCase 结构性满足）。
// identity 用它把「含链接的验证邮件」写进 outbox，不直接碰 SMTP。
type NoticeWriter interface {
	Notify(ctx context.Context, kind model.OutboxKind, refID, recipient, payload string, channel model.OutboxChannel) error
}
