package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"blogroam/core/model"
	"blogroam/core/usecase/health"
)

// health.go 实现 core/usecase/health.Store（F-07 / T-2.12 / T-2.13 / T-4.5）。
// 所有状态迁移都是短 UPDATE；feed 变更用条件更新防与抓取轮次丢更新。

var _ health.Store = (*Repository)(nil)

// SourceByID 取源的全字段视图（含验证器，避免 Save 时冲掉）。
func (r *Repository) SourceByID(ctx context.Context, id model.SourceID) (*model.Source, bool, error) {
	row := r.db.Read().QueryRowContext(ctx, `SELECT `+sourceCols+` FROM blogs WHERE id = ?`, id)
	s, err := scanSource(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("query source %s: %w", id, err)
	}
	return s, true, nil
}

// UpdateFeed 条件更新：只有 feed_url 仍是调用方读到的旧值时才生效
// （E-07-08）。命中即回 normal、清零计数、清 pending、丢弃旧验证器。
func (r *Repository) UpdateFeed(ctx context.Context, id model.SourceID, oldFeedURL, newFeedURL, discoveredFrom string, now int64) (bool, error) {
	res, err := r.db.Write().ExecContext(ctx, `
UPDATE blogs SET
	feed_url = ?, pending_feed_url = NULL, status = 'normal',
	consecutive_failures = 0, last_failure_reason = NULL,
	discovered_from = ?, last_success_at = ?, last_checked_at = ?,
	etag = NULL, last_modified = NULL
WHERE id = ? AND feed_url = ?`,
		newFeedURL, nullIfEmpty(discoveredFrom), now, now, id, oldFeedURL)
	if err != nil {
		return false, fmt.Errorf("update feed for %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// ClearPendingFeed 验证失败时清空暂存值（F-07 E-07-02/E-07-03）。
func (r *Repository) ClearPendingFeed(ctx context.Context, id model.SourceID) error {
	_, err := r.db.Write().ExecContext(ctx, `UPDATE blogs SET pending_feed_url = NULL WHERE id = ?`, id)
	return err
}

// OwnerOf 取已认领人（F-11：通知只发给认领人；无认领返回 found=false）。
func (r *Repository) OwnerOf(ctx context.Context, id model.SourceID) (string, bool, error) {
	var ownerEmail string
	err := r.db.Read().QueryRowContext(ctx,
		`SELECT owner_email FROM claims WHERE blog_id = ? AND status = 'claimed' LIMIT 1`, id).Scan(&ownerEmail)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("query owner of %s: %w", id, err)
	}
	return ownerEmail, true, nil
}

// ListByStatus 按状态列源（后台异常源列表 / CLI list-abnormal）。
func (r *Repository) ListByStatus(ctx context.Context, status model.BlogStatus, limit int) ([]*model.Source, error) {
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	rows, err := r.db.Read().QueryContext(ctx, `
SELECT `+sourceCols+` FROM blogs WHERE status = ? ORDER BY last_checked_at ASC LIMIT ?`, status, limit)
	if err != nil {
		return nil, fmt.Errorf("list sources by status %s: %w", status, err)
	}
	defer rows.Close()
	out := []*model.Source{}
	for rows.Next() {
		s, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SetStatus 供后台下架 / 恢复使用（不删记录、不删文章）。
func (r *Repository) SetStatus(ctx context.Context, id model.SourceID, status model.BlogStatus, now int64) error {
	res, err := r.db.Write().ExecContext(ctx, `
UPDATE blogs SET status = ?, last_checked_at = ? WHERE id = ?`, status, now, id)
	if err != nil {
		return fmt.Errorf("set status %s for %s: %w", status, id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("源 %s 不存在（E-07-07）", id)
	}
	return nil
}
