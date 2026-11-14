package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"blogroam/core/model"
	"blogroam/core/port"
	"blogroam/platform/idgen"
)

// OutboxStore 落 notification_outbox 表（X-02 §1.1；F-11 §4/§5）。
// 结构性满足两套消费视图（依赖注入，避免 outbound 互不 import 被打破）：
//   - port.OutboxWriter（Enqueue）：用例与事件订阅者唯一可调用的入队入口；
//   - mail.OutboxConsumer（ListDue / MarkSent / MarkRetry / MarkDead / CleanSent）：
//     只有 cmd/serve 组合根注册的发信 worker 调用（F-11 §6；crawl 不装配）。
type OutboxStore struct {
	db    *DB
	clock port.Clock
}

// 编译期断言：实现 port.OutboxWriter（结构 §6 / F-11 §6）。
var _ port.OutboxWriter = (*OutboxStore)(nil)

// NewOutboxStore 构造（组合根装配；与 Repository 共用同一 DB）。
func NewOutboxStore(db *DB, clock port.Clock) *OutboxStore {
	return &OutboxStore{db: db, clock: clock}
}

const outboxCols = `id, kind, ref_id, recipient, payload, channel, status,
	attempts, next_retry_at, last_error, sent_at, created_at`

// Enqueue 幂等入队（F-11 §4：幂等键 (kind, ref_id, recipient)＝C-13 唯一索引，
// 重复入队直接忽略，不报错不新增）。短事务、无网络 I/O（结构 §8）；
// 入队与业务写库同事务由调用方（用例）负责（E-11-05）。
func (s *OutboxStore) Enqueue(ctx context.Context, m *model.OutboxMessage) error {
	if m == nil {
		return fmt.Errorf("outbox: enqueue nil message")
	}
	id := m.ID
	if id == "" {
		id = idgen.New()
	}
	now := s.clock.Now().Unix()
	_, err := s.db.Write().ExecContext(ctx, `
INSERT INTO notification_outbox
	(id, kind, ref_id, recipient, payload, channel, status, attempts, created_at)
VALUES (?, ?, ?, ?, ?, ?, 'pending', 0, ?)
ON CONFLICT DO NOTHING`,
		id, string(m.Kind), nullIfEmpty(m.RefID), m.Recipient, m.Payload,
		string(m.Channel), now)
	if err != nil {
		return fmt.Errorf("enqueue outbox %s: %w", id, err)
	}
	m.ID = id
	m.Status = model.OutboxStatusPending
	if m.CreatedAt == 0 {
		m.CreatedAt = now
	}
	return nil
}

func scanOutbox(s scanner) (*model.OutboxMessage, error) {
	var (
		m         model.OutboxMessage
		kind      string
		refID     sql.NullString
		channel   string
		status    string
		nextRetry sql.NullInt64
		lastErr   sql.NullString
		sentAt    sql.NullInt64
	)
	if err := s.Scan(&m.ID, &kind, &refID, &m.Recipient, &m.Payload, &channel, &status,
		&m.Attempts, &nextRetry, &lastErr, &sentAt, &m.CreatedAt); err != nil {
		return nil, err
	}
	m.Kind = model.OutboxKind(kind)
	m.RefID = refID.String
	m.Channel = model.OutboxChannel(channel)
	m.Status = model.OutboxStatus(status)
	m.NextRetryAt = nextRetry.Int64
	m.LastError = lastErr.String
	m.SentAt = sentAt.Int64
	return &m, nil
}

// ListDue 返回到期待发记录：status ∈ {pending, retry} 且退避时间已到，
// created_at 早者先发（F-11 §5：worker 扫描，批量有上限，走 idx_outbox_status_retry）。
func (s *OutboxStore) ListDue(ctx context.Context, now time.Time, limit int) ([]*model.OutboxMessage, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.Read().QueryContext(ctx, `
SELECT `+outboxCols+` FROM notification_outbox
WHERE status IN ('pending', 'retry')
  AND (next_retry_at IS NULL OR next_retry_at <= ?)
ORDER BY created_at ASC, id ASC
LIMIT ?`, now.Unix(), limit)
	if err != nil {
		return nil, fmt.Errorf("list due outbox: %w", err)
	}
	defer rows.Close()
	var out []*model.OutboxMessage
	for rows.Next() {
		m, err := scanOutbox(rows)
		if err != nil {
			return nil, fmt.Errorf("scan outbox: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MarkSent 置 S-11-3 已发送（终态；保留期清理由 CleanSent 负责）。
func (s *OutboxStore) MarkSent(ctx context.Context, id string, now time.Time) error {
	_, err := s.db.Write().ExecContext(ctx, `
UPDATE notification_outbox
SET status = 'sent', attempts = attempts + 1, sent_at = ?, last_error = NULL
WHERE id = ?`, now.Unix(), id)
	if err != nil {
		return fmt.Errorf("mark outbox sent %s: %w", id, err)
	}
	return nil
}

// MarkRetry 置 S-11-2 重试中：attempts +1、退避时间 next_retry_at、枚举化错误留痕
// （E-11-01：错误不含密钥，由调用方保证截断）。
func (s *OutboxStore) MarkRetry(ctx context.Context, id string, sendErr error, nextRetryAt time.Time, now time.Time) error {
	_, err := s.db.Write().ExecContext(ctx, `
UPDATE notification_outbox
SET status = 'retry', attempts = attempts + 1, next_retry_at = ?, last_error = ?
WHERE id = ?`, nextRetryAt.Unix(), errText(sendErr), id)
	if err != nil {
		return fmt.Errorf("mark outbox retry %s: %w", id, err)
	}
	return nil
}

// MarkDead 置 S-11-4 失败（终态，保留待人工处理，E-11-02：不丢记录）。
func (s *OutboxStore) MarkDead(ctx context.Context, id string, sendErr error, now time.Time) error {
	_, err := s.db.Write().ExecContext(ctx, `
UPDATE notification_outbox
SET status = 'failed', attempts = attempts + 1, last_error = ?
WHERE id = ?`, errText(sendErr), id)
	if err != nil {
		return fmt.Errorf("mark outbox failed %s: %w", id, err)
	}
	return nil
}

// CleanSent 清理发送成功超过保留期的记录（X-05 OUTBOX_RETENTION_DAYS；
// 需求 5：发送成功后保留一小段用于排障）。
func (s *OutboxStore) CleanSent(ctx context.Context, olderThan time.Time) (int64, error) {
	res, err := s.db.Write().ExecContext(ctx,
		`DELETE FROM notification_outbox WHERE status = 'sent' AND sent_at < ?`, olderThan.Unix())
	if err != nil {
		return 0, fmt.Errorf("clean sent outbox: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, nil
}

// errText 把发送失败原因截断为可留痕的短文本（枚举化口径见 X-03；不含密钥）。
func errText(err error) string {
	if err == nil {
		return ""
	}
	const max = 200
	s := err.Error()
	if len(s) > max {
		s = s[:max]
	}
	return s
}
