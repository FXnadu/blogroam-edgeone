package sqlite

// claims.go 实现 core/usecase/claim.Store（F-05 / T-4.3 / T-4.4）。
// 所有状态迁移都是短 UPDATE + 条件更新；唯一认领人最终由 C-09 部分唯一
// 索引 `idx_claims_blog_claimed` 兜底，并发下只有一个能进入 claimed。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"blogroam/core/port"
	"blogroam/core/usecase/claim"
)

// ClaimStore 是 claims 表的存储（与 Repository 共用同一 DB，但独立类型，
// 避免与 submission / source 各自 Store 的同名方法在 *Repository 上冲突）。
type ClaimStore struct{ db *DB }

var _ claim.Store = (*ClaimStore)(nil)
var _ port.ChallengeReader = (*ClaimStore)(nil)

// NewClaimStore 构造（组合根装配）。
func NewClaimStore(db *DB) *ClaimStore { return &ClaimStore{db: db} }

const claimCols = `id, blog_id, owner_email, method, challenge, status,
	verified_at, revoked_at, last_checked_at, consecutive_misses, created_at`

func scanClaim(s scanner) (*claim.Claim, error) {
	var c claim.Claim
	var verified, revoked, lastChecked sql.NullInt64
	if err := s.Scan(&c.ID, &c.BlogID, &c.OwnerEmail, &c.Method, &c.Challenge, &c.Status,
		&verified, &revoked, &lastChecked, &c.ConsecutiveMisses, &c.CreatedAt); err != nil {
		return nil, err
	}
	c.VerifiedAt = verified.Int64
	c.RevokedAt = revoked.Int64
	c.LastCheckedAt = lastChecked.Int64
	return &c, nil
}

// Create 写入一条 pending 认领（challenge 由用例生成，C-10 唯一）。
func (s *ClaimStore) Create(ctx context.Context, c *claim.Claim) error {
	_, err := s.db.Write().ExecContext(ctx, `
INSERT INTO claims (id, blog_id, owner_email, method, challenge, status,
	verified_at, revoked_at, last_checked_at, consecutive_misses, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.BlogID, c.OwnerEmail, string(c.Method), c.Challenge, string(c.Status),
		nullIfZero(c.VerifiedAt), nullIfZero(c.RevokedAt), nullIfZero(c.LastCheckedAt),
		c.ConsecutiveMisses, c.CreatedAt)
	if err != nil {
		return fmt.Errorf("create claim %s: %w", c.ID, err)
	}
	return nil
}

func (s *ClaimStore) Get(ctx context.Context, id string) (*claim.Claim, bool, error) {
	row := s.db.Read().QueryRowContext(ctx, `SELECT `+claimCols+` FROM claims WHERE id = ?`, id)
	c, err := scanClaim(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("query claim %s: %w", id, err)
	}
	return c, true, nil
}

// BlogInfo 返回目标博客是否存在、是否 offline（E-05-03）。
func (s *ClaimStore) BlogInfo(ctx context.Context, blogID string) (bool, bool, error) {
	var status string
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT status FROM blogs WHERE id = ?`, blogID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("query blog %s: %w", blogID, err)
	}
	return true, status == "offline", nil
}

// ActiveClaim 返回该博客当前 claimed 记录（SingleOwnerPolicy 读侧）。
func (s *ClaimStore) ActiveClaim(ctx context.Context, blogID string) (*claim.Claim, bool, error) {
	row := s.db.Read().QueryRowContext(ctx,
		`SELECT `+claimCols+` FROM claims WHERE blog_id = ? AND status = 'claimed' LIMIT 1`, blogID)
	c, err := scanClaim(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("query active claim for %s: %w", blogID, err)
	}
	return c, true, nil
}

// MarkClaimed 条件更新：仅当该 claim 仍待处理、且该博客尚无 claimed 记录时
// 生效（只消费一次 / E-05-11）。并发窗口由 C-09 部分唯一索引兜底，命中
// UNIQUE 冲突时返回 (false, nil) 而非内部错误，供用例映射 E-05-02。
func (s *ClaimStore) MarkClaimed(ctx context.Context, id, blogID string, now int64) (bool, error) {
	res, err := s.db.Write().ExecContext(ctx, `
UPDATE claims SET status = 'claimed', verified_at = ?, consecutive_misses = 0
WHERE id = ? AND status IN ('pending', 'manual_review')
  AND NOT EXISTS (SELECT 1 FROM claims WHERE blog_id = ? AND status = 'claimed')`,
		now, id, blogID)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return false, nil // C-09：另一个认领先命中
		}
		return false, fmt.Errorf("mark claimed %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// RecordMiss 累计一次未命中；达阈值转 manual_review（S-05-4），返回最新状态。
// 用 CASE 在单条 UPDATE 内原子完成，避免「计数 + 状态」两步之间的漂移。
func (s *ClaimStore) RecordMiss(ctx context.Context, id string, threshold int, now int64) (claim.Status, error) {
	if threshold <= 0 {
		threshold = 3
	}
	if _, err := s.db.Write().ExecContext(ctx, `
UPDATE claims SET
	consecutive_misses = consecutive_misses + 1,
	last_checked_at = ?,
	status = CASE WHEN consecutive_misses + 1 >= ? THEN 'manual_review' ELSE status END
WHERE id = ? AND status IN ('pending', 'manual_review')`, now, threshold, id); err != nil {
		return "", fmt.Errorf("record miss %s: %w", id, err)
	}
	var status claim.Status
	if err := s.db.Read().QueryRowContext(ctx,
		`SELECT status FROM claims WHERE id = ?`, id).Scan(&status); err != nil {
		return "", fmt.Errorf("read miss status %s: %w", id, err)
	}
	return status, nil
}

// SetRejected 条件更新 pending/manual_review → rejected（幂等）。
// 不带时间参数：claims 没有 rejected_at 列，rejected 也不写任何时间戳。
func (s *ClaimStore) SetRejected(ctx context.Context, id string) (bool, error) {
	res, err := s.db.Write().ExecContext(ctx, `
UPDATE claims SET status = 'rejected' WHERE id = ? AND status IN ('pending', 'manual_review')`, id)
	if err != nil {
		return false, fmt.Errorf("set claim rejected %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// SetRevoked 定期复查连续缺失 → 解除认领（T-4.4 / E-05-09，保留记录不删）。
func (s *ClaimStore) SetRevoked(ctx context.Context, id string, now int64) (bool, error) {
	res, err := s.db.Write().ExecContext(ctx, `
UPDATE claims SET status = 'revoked', revoked_at = ? WHERE id = ? AND status = 'claimed'`, now, id)
	if err != nil {
		return false, fmt.Errorf("set claim revoked %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// Abandon 用户放弃（S-05-6，幂等）。同 SetRejected，塌缩到 'rejected'，不写时间戳。
func (s *ClaimStore) Abandon(ctx context.Context, id, ownerEmail string) (bool, error) {
	res, err := s.db.Write().ExecContext(ctx, `
UPDATE claims SET status = 'rejected'
WHERE id = ? AND owner_email = ? AND status IN ('pending', 'manual_review')`, id, ownerEmail)
	if err != nil {
		return false, fmt.Errorf("abandon claim %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// ListMine 返回本人已认领的博客（个人中心「我的博客」）。
// 认领时间取 verified_at（自动验证 / 人工通过都会写入），历史行为空时回落
// created_at；排序与游标共用同一表达式，翻页不重不漏。
func (s *ClaimStore) ListMine(ctx context.Context, ownerEmail, cursor string, limit int) ([]*claim.MineItem, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	q := `SELECT c.id, c.blog_id, b.no, b.name, b.site_url, b.feed_url, b.icon_url,
	COALESCE(c.verified_at, c.created_at) AS claimed_at, c.status
FROM claims c
JOIN blogs b ON b.id = c.blog_id
WHERE c.owner_email = ? AND c.status = 'claimed'`
	args := []any{ownerEmail}
	if at, id, ok := port.DecodeCursor(cursor); ok {
		q += ` AND (COALESCE(c.verified_at, c.created_at) < ?
			OR (COALESCE(c.verified_at, c.created_at) = ? AND c.id < ?))`
		args = append(args, at, at, id)
	}
	q += ` ORDER BY claimed_at DESC, c.id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Read().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list my claims: %w", err)
	}
	defer rows.Close()

	out := []*claim.MineItem{}
	for rows.Next() {
		var it claim.MineItem
		var no sql.NullInt64
		var icon sql.NullString
		if err := rows.Scan(&it.ClaimID, &it.BlogID, &no, &it.Name, &it.SiteURL,
			&it.FeedURL, &icon, &it.ClaimedAt, &it.Status); err != nil {
			return nil, err
		}
		it.BlogNo = no.Int64
		it.IconURL = icon.String
		out = append(out, &it)
	}
	return out, rows.Err()
}

// ListQueue 人工兜底队列（manual_review 与 pending），复合 cursor 翻页。
func (s *ClaimStore) ListQueue(ctx context.Context, cursor string, limit int) ([]*claim.Claim, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	q := `SELECT ` + claimCols + ` FROM claims
WHERE status IN ('manual_review', 'pending')`
	args := make([]any, 0, 4)
	if at, id, ok := port.DecodeCursor(cursor); ok {
		q += ` AND (created_at < ? OR (created_at = ? AND id < ?))`
		args = append(args, at, at, id)
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Read().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list claim queue: %w", err)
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

// ListChallenges 返回该博客用过的全部认领验证码（port.ChallengeReader，F-10
// 抓取侧过滤验证文章）。不按 status 收窄：凭证一次性、不挪作他用（C-10），
// 终态记录里的值同样只可能出现在验证文章里。
//
// 单条 blog 的认领记录本就个位数，按 blog_id 点查不走索引也可忽略（X-02 §3
// 的热路径索引口径不覆盖本查询）。
func (s *ClaimStore) ListChallenges(ctx context.Context, blogID string) ([]string, error) {
	rows, err := s.db.Read().QueryContext(ctx,
		`SELECT challenge FROM claims WHERE blog_id = ? ORDER BY created_at`, blogID)
	if err != nil {
		return nil, fmt.Errorf("list challenges for %s: %w", blogID, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, fmt.Errorf("scan challenge for %s: %w", blogID, err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
