package sqlite

// claims_review.go 实现 core/usecase/claim.ReviewStore（T-4.4）。
// 与 claims.go 的验证阶段计数分开：这里只动 status='claimed' 的记录。

import (
	"context"
	"fmt"

	"blogroam/core/usecase/claim"
)

var _ claim.ReviewStore = (*ClaimStore)(nil)

// ListClaimed 取已认领记录，按上次检查时间升序（久未复查的优先）。
func (s *ClaimStore) ListClaimed(ctx context.Context, limit int) ([]*claim.Claim, error) {
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	rows, err := s.db.Read().QueryContext(ctx, `
SELECT `+claimCols+` FROM claims
WHERE status = 'claimed'
ORDER BY COALESCE(last_checked_at, created_at) ASC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list claimed: %w", err)
	}
	defer rows.Close()
	out := []*claim.Claim{}
	for rows.Next() {
		c, err := scanClaim(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RecordReviewMiss 对 claimed 记录累加一次缺失；达到阈值返回 true。
// 单条 UPDATE 内完成计数与检查时间更新，避免并发复查重复计数。
func (s *ClaimStore) RecordReviewMiss(ctx context.Context, id string, threshold int, now int64) (bool, error) {
	if threshold <= 0 {
		threshold = claim.DefaultReviewMissThreshold
	}
	res, err := s.db.Write().ExecContext(ctx, `
UPDATE claims SET
	consecutive_misses = consecutive_misses + 1,
	last_checked_at = ?
WHERE id = ? AND status = 'claimed'`, now, id)
	if err != nil {
		return false, fmt.Errorf("record review miss %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err // 已被并发解除：本轮不再处理
	}
	var misses int
	if err := s.db.Read().QueryRowContext(ctx,
		`SELECT consecutive_misses FROM claims WHERE id = ?`, id).Scan(&misses); err != nil {
		return false, fmt.Errorf("read miss count %s: %w", id, err)
	}
	return misses >= threshold, nil
}

// ClearReviewMisses 验证码仍在 → 清零连续缺失（E-05-10）。
func (s *ClaimStore) ClearReviewMisses(ctx context.Context, id string, now int64) error {
	_, err := s.db.Write().ExecContext(ctx, `
UPDATE claims SET consecutive_misses = 0, last_checked_at = ?
WHERE id = ? AND status = 'claimed'`, now, id)
	if err != nil {
		return fmt.Errorf("clear review misses %s: %w", id, err)
	}
	return nil
}
