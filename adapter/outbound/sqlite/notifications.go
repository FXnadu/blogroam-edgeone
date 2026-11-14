package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"

	"blogroam/core/usecase/notify"
)

// NotificationStore 落 notifications 表（F-11 §4 站内提示）。
// 结构性满足 notify.InboxWriter；与 notification_outbox 分离，
// 邮件通道失败不影响站内展示（E-11-01 / UC-11-07）。
type NotificationStore struct{ db *DB }

// 编译期断言：实现 notify.InboxWriter。
var _ notify.InboxWriter = (*NotificationStore)(nil)

// NewNotificationStore 构造（组合根装配；与 Repository 共用同一 DB）。
func NewNotificationStore(db *DB) *NotificationStore { return &NotificationStore{db: db} }

// Put 幂等写入一条站内提示。id 由 (user_id, kind, ref_id) 派生，
// 因此同一业务事件重复入队不会产生第二条提示（C-13 的站内侧对应）。
func (s *NotificationStore) Put(ctx context.Context, userID, kind, refID, payload string, createdAt int64) error {
	sum := sha256.Sum256([]byte(userID + "|" + kind + "|" + refID))
	id := hex.EncodeToString(sum[:])[:32]
	_, err := s.db.Write().ExecContext(ctx, `
INSERT INTO notifications (id, user_id, kind, ref_id, payload, created_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO NOTHING`, id, userID, kind, refID, payload, createdAt)
	if err != nil {
		return fmt.Errorf("put notification %s: %w", id, err)
	}
	return nil
}

// List 返回某用户的站内提示（倒序、有上限）与未读数。
func (s *NotificationStore) List(ctx context.Context, userID string, limit int) ([]notify.Notification, int, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	var unread int
	if err := s.db.Read().QueryRowContext(ctx,
		`SELECT count(*) FROM notifications WHERE user_id = ? AND read_at IS NULL`, userID).Scan(&unread); err != nil {
		return nil, 0, fmt.Errorf("count unread: %w", err)
	}
	rows, err := s.db.Read().QueryContext(ctx, `
SELECT id, kind, COALESCE(ref_id, ''), payload, COALESCE(read_at, 0), created_at
FROM notifications WHERE user_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`, userID, limit)
	if err != nil {
		return nil, 0, fmt.Errorf("list notifications: %w", err)
	}
	defer rows.Close()
	out := []notify.Notification{}
	for rows.Next() {
		var n notify.Notification
		if err := rows.Scan(&n.ID, &n.Kind, &n.RefID, &n.Payload, &n.ReadAt, &n.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("scan notification: %w", err)
		}
		out = append(out, n)
	}
	return out, unread, rows.Err()
}

// MarkRead 标记已读；不是本人的通知返回 false（E-11-04 → 403）。
func (s *NotificationStore) MarkRead(ctx context.Context, userID, id string, now int64) (bool, error) {
	var owner string
	err := s.db.Read().QueryRowContext(ctx, `SELECT user_id FROM notifications WHERE id = ?`, id).Scan(&owner)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lookup notification %s: %w", id, err)
	}
	if owner != userID {
		return false, nil
	}
	if _, err := s.db.Write().ExecContext(ctx, `
UPDATE notifications SET read_at = ? WHERE id = ? AND read_at IS NULL`, now, id); err != nil {
		return false, fmt.Errorf("mark notification read %s: %w", id, err)
	}
	return true, nil
}
