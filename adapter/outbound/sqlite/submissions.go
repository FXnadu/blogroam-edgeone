package sqlite

// submissions.go 实现 core/usecase/submission.Store（F-06 / T-4.1 / T-4.2）。
// 关键约束：Approve 在**单事务**内写 blogs + claims(claimed) + 状态，
// 保证「通过即已认领、收录了博客不会没人能管」（F-06 §9 / X-02 §5）。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"blogroam/core/model"
	"blogroam/core/port"
	"blogroam/core/usecase/submission"
	"blogroam/platform/idgen"
)

// SubmissionStore 是 submissions 表的存储（独立类型，避免同名方法冲突）。
type SubmissionStore struct{ db *DB }

var _ submission.Store = (*SubmissionStore)(nil)

// NewSubmissionStore 构造（组合根装配）。
func NewSubmissionStore(db *DB) *SubmissionStore { return &SubmissionStore{db: db} }

const submissionCols = `id, user_id, blog_name, site_url, feed_url, icon_url, author_name,
	description, contact, blog_tags, status, auto_check_result, reject_reason, reviewed_by, reviewed_at, created_at`

func scanSubmission(s scanner) (*submission.Submission, error) {
	var x submission.Submission
	var icon, author, description, contact, autoCheck, rejectReason, reviewedBy sql.NullString
	var reviewedAt sql.NullInt64
	if err := s.Scan(&x.ID, &x.UserID, &x.BlogName, &x.SiteURL, &x.FeedURL,
		&icon, &author, &description, &contact, &x.BlogTags, &x.Status, &autoCheck, &rejectReason,
		&reviewedBy, &reviewedAt, &x.CreatedAt); err != nil {
		return nil, err
	}
	x.IconURL = icon.String
	x.AuthorName = author.String
	x.Description = description.String
	x.Contact = contact.String
	x.AutoCheckResult = autoCheck.String
	x.RejectReason = rejectReason.String
	x.ReviewedBy = reviewedBy.String
	x.ReviewedAt = reviewedAt.Int64
	return &x, nil
}

func (s *SubmissionStore) Create(ctx context.Context, x *submission.Submission) error {
	_, err := s.db.Write().ExecContext(ctx, `
INSERT INTO submissions (`+submissionCols+`)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		x.ID, x.UserID, x.BlogName, x.SiteURL, x.FeedURL,
		nullIfEmpty(x.IconURL), nullIfEmpty(x.AuthorName), nullIfEmpty(x.Description), nullIfEmpty(x.Contact),
		x.BlogTags,
		string(x.Status), nullIfEmpty(x.AutoCheckResult), nullIfEmpty(x.RejectReason),
		nullIfEmpty(x.ReviewedBy), nullIfZero(x.ReviewedAt), x.CreatedAt)
	if err != nil {
		return fmt.Errorf("create submission %s: %w", x.ID, err)
	}
	return nil
}

func (s *SubmissionStore) Get(ctx context.Context, id string) (*submission.Submission, bool, error) {
	row := s.db.Read().QueryRowContext(ctx,
		`SELECT `+submissionCols+` FROM submissions WHERE id = ?`, id)
	x, err := scanSubmission(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("query submission %s: %w", id, err)
	}
	return x, true, nil
}

// Save 全字段 upsert（PATCH / 重提）；created_at 不回写。
func (s *SubmissionStore) Save(ctx context.Context, x *submission.Submission) error {
	_, err := s.db.Write().ExecContext(ctx, `
INSERT INTO submissions (`+submissionCols+`)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
	user_id = excluded.user_id, blog_name = excluded.blog_name,
	site_url = excluded.site_url, feed_url = excluded.feed_url, icon_url = excluded.icon_url,
	author_name = excluded.author_name, description = excluded.description,
	contact = excluded.contact, blog_tags = excluded.blog_tags,
	status = excluded.status,
	auto_check_result = excluded.auto_check_result, reject_reason = excluded.reject_reason,
	reviewed_by = excluded.reviewed_by, reviewed_at = excluded.reviewed_at`,
		x.ID, x.UserID, x.BlogName, x.SiteURL, x.FeedURL,
		nullIfEmpty(x.IconURL), nullIfEmpty(x.AuthorName), nullIfEmpty(x.Description), nullIfEmpty(x.Contact),
		x.BlogTags,
		string(x.Status), nullIfEmpty(x.AutoCheckResult), nullIfEmpty(x.RejectReason),
		nullIfEmpty(x.ReviewedBy), nullIfZero(x.ReviewedAt), x.CreatedAt)
	if err != nil {
		return fmt.Errorf("save submission %s: %w", x.ID, err)
	}
	return nil
}

// ListMine 我的申请（复合 cursor，时间倒序）。
func (s *SubmissionStore) ListMine(ctx context.Context, userID, cursor string, limit int) ([]*submission.Submission, error) {
	return s.listSubmissions(ctx, `user_id = ?`, []any{userID}, cursor, limit)
}

// ListQueue 待人工审核队列（复合 cursor，时间倒序）。
func (s *SubmissionStore) ListQueue(ctx context.Context, cursor string, limit int) ([]*submission.Submission, error) {
	return s.listSubmissions(ctx, `status = 'pending_review'`, nil, cursor, limit)
}

func (s *SubmissionStore) listSubmissions(ctx context.Context, where string, baseArgs []any, cursor string, limit int) ([]*submission.Submission, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	q := `SELECT ` + submissionCols + ` FROM submissions WHERE ` + where
	args := append([]any{}, baseArgs...)
	if at, id, ok := port.DecodeCursor(cursor); ok {
		q += ` AND (created_at < ? OR (created_at = ? AND id < ?))`
		args = append(args, at, at, id)
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.Read().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list submissions: %w", err)
	}
	defer rows.Close()
	out := []*submission.Submission{}
	for rows.Next() {
		x, err := scanSubmission(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// FeedTaken 命中 C-11（待审 submissions）+ C-05（已收录 blogs）读侧；
// excludeID 用于「重提」排除自身。
func (s *SubmissionStore) FeedTaken(ctx context.Context, feedURL, excludeID string) (bool, error) {
	var n int
	err := s.db.Read().QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM submissions
	WHERE feed_url = ? AND status IN ('draft', 'pending_review') AND id <> ?)
OR EXISTS(SELECT 1 FROM blogs WHERE feed_url = ?)`, feedURL, excludeID, feedURL).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("check feed taken: %w", err)
	}
	return n != 0, nil
}

// Approve 是 F-06 §9 的单事务：仅当 submission 仍 pending_review 时，
// 条件更新 → 写 blogs → 写 claims(status=claimed) → 提交。任一步失败整
// 事务回滚（E-06-08）。返回 false 表示已被决定（幂等，E-06-07）。
func (s *SubmissionStore) Approve(ctx context.Context, x *submission.Submission, reviewer string, now int64) (bool, error) {
	tx, err := s.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin approve tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // 提交后 Rollback 是 no-op

	res, err := tx.ExecContext(ctx, `
UPDATE submissions SET status = 'approved', reviewed_by = ?, reviewed_at = ?
WHERE id = ? AND status = 'pending_review'`, reviewer, now, x.ID)
	if err != nil {
		return false, fmt.Errorf("approve update status: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}

	blogID := idgen.New()
	no, err := nextBlogNo(ctx, tx)
	if err != nil {
		return false, err
	}
	// 审核通过时把博主自填标签一并带进 blogs（迁移 0016）；管理员在审核时
	// 若覆盖过分类，Approve 前已由 DecideWithClassification 写回 submission。
	// origin 显式写 submitted（迁移 0012）：这是「用户申请加入」的唯一落库点，
	// 与后台 / CLI 手动加源的 curated 区分；同一事务保证状态与来源不会分叉。
	if _, err := tx.ExecContext(ctx, `
INSERT INTO blogs (id, no, name, site_url, feed_url, status, description, icon_url, blog_tags, origin, created_at)
VALUES (?, ?, ?, ?, ?, 'normal', ?, ?, ?, ?, ?)`,
		blogID, no, x.BlogName, x.SiteURL, x.FeedURL, nullIfEmpty(x.Description), nullIfEmpty(x.IconURL),
		x.BlogTags, string(model.BlogOriginSubmitted), now); err != nil {
		return false, fmt.Errorf("approve insert blog: %w", err)
	}

	// 通过即已认领：跳过认领验证状态机，直接落一条 claimed 记录。
	// challenge 只需满足 C-10 唯一 + schema CHECK，用 ULID 生成一次性值。
	if _, err := tx.ExecContext(ctx, `
INSERT INTO claims (id, blog_id, user_id, method, challenge, status, verified_at, created_at)
VALUES (?, ?, ?, 'rss_challenge', ?, 'claimed', ?, ?)`,
		idgen.New(), blogID, x.UserID, "SUB-"+idgen.New(), now, now); err != nil {
		return false, fmt.Errorf("approve insert claim: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit approve tx: %w", err)
	}
	return true, nil
}

// SetRejected 条件更新 pending_review → rejected（幂等，写原因与审核留痕）。
func (s *SubmissionStore) SetRejected(ctx context.Context, id, reason, reviewer string, now int64) (bool, error) {
	res, err := s.db.Write().ExecContext(ctx, `
UPDATE submissions SET status = 'rejected', reject_reason = ?, reviewed_by = ?, reviewed_at = ?
WHERE id = ? AND status = 'pending_review'`, reason, reviewer, now, id)
	if err != nil {
		return false, fmt.Errorf("set submission rejected %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}
