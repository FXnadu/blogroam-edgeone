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

const submissionCols = `id, owner_email, blog_name, site_url, feed_url, icon_url, author_name,
	description, contact, blog_tags, status, auto_check_result, reject_reason, reviewed_by, reviewed_at, created_at,
	challenge_method, challenge, ownership_verified_at`

func scanSubmission(s scanner) (*submission.Submission, error) {
	var x submission.Submission
	var icon, author, description, contact, autoCheck, rejectReason, reviewedBy sql.NullString
	var reviewedAt, verifiedAt sql.NullInt64
	var challengeMethod, challenge sql.NullString
	if err := s.Scan(&x.ID, &x.OwnerEmail, &x.BlogName, &x.SiteURL, &x.FeedURL,
		&icon, &author, &description, &contact, &x.BlogTags, &x.Status, &autoCheck, &rejectReason,
		&reviewedBy, &reviewedAt, &x.CreatedAt,
		&challengeMethod, &challenge, &verifiedAt); err != nil {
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
	x.ChallengeMethod = challengeMethod.String
	x.Challenge = challenge.String
	x.OwnershipVerifiedAt = verifiedAt.Int64
	return &x, nil
}

func (s *SubmissionStore) Create(ctx context.Context, x *submission.Submission) error {
	_, err := s.db.Write().ExecContext(ctx, `
INSERT INTO submissions (`+submissionCols+`)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		x.ID, x.OwnerEmail, x.BlogName, x.SiteURL, x.FeedURL,
		nullIfEmpty(x.IconURL), nullIfEmpty(x.AuthorName), nullIfEmpty(x.Description), nullIfEmpty(x.Contact),
		x.BlogTags,
		string(x.Status), nullIfEmpty(x.AutoCheckResult), nullIfEmpty(x.RejectReason),
		nullIfEmpty(x.ReviewedBy), nullIfZero(x.ReviewedAt), x.CreatedAt,
		nullIfEmpty(x.ChallengeMethod), nullIfEmpty(x.Challenge), nullIfZero(x.OwnershipVerifiedAt))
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
// 归属三列一并写入：PATCH 改站点 / Feed 时用例侧会清空它们，这里不落 NULL
// 就会让旧域名的验证结果跟着新域名走（E-06-13 的旁路）。
func (s *SubmissionStore) Save(ctx context.Context, x *submission.Submission) error {
	_, err := s.db.Write().ExecContext(ctx, `
INSERT INTO submissions (`+submissionCols+`)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
	owner_email = excluded.owner_email, blog_name = excluded.blog_name,
	site_url = excluded.site_url, feed_url = excluded.feed_url, icon_url = excluded.icon_url,
	author_name = excluded.author_name, description = excluded.description,
	contact = excluded.contact, blog_tags = excluded.blog_tags,
	status = excluded.status,
	auto_check_result = excluded.auto_check_result, reject_reason = excluded.reject_reason,
	reviewed_by = excluded.reviewed_by, reviewed_at = excluded.reviewed_at,
	challenge_method = excluded.challenge_method, challenge = excluded.challenge,
	ownership_verified_at = excluded.ownership_verified_at`,
		x.ID, x.OwnerEmail, x.BlogName, x.SiteURL, x.FeedURL,
		nullIfEmpty(x.IconURL), nullIfEmpty(x.AuthorName), nullIfEmpty(x.Description), nullIfEmpty(x.Contact),
		x.BlogTags,
		string(x.Status), nullIfEmpty(x.AutoCheckResult), nullIfEmpty(x.RejectReason),
		nullIfEmpty(x.ReviewedBy), nullIfZero(x.ReviewedAt), x.CreatedAt,
		nullIfEmpty(x.ChallengeMethod), nullIfEmpty(x.Challenge), nullIfZero(x.OwnershipVerifiedAt))
	if err != nil {
		return fmt.Errorf("save submission %s: %w", x.ID, err)
	}
	return nil
}

// ListMine 我的申请（复合 cursor，时间倒序）。
func (s *SubmissionStore) ListMine(ctx context.Context, ownerEmail, cursor string, limit int) ([]*submission.Submission, error) {
	return s.listSubmissions(ctx, `owner_email = ?`, []any{ownerEmail}, cursor, limit)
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
// excludeID 用于「重提」排除自身。pending_ownership 计入：它与 draft /
// pending_review 一样是「本 feed 已有人在办」，漏掉会让第二条同 feed 申请
// 撞上部分唯一索引、以 500 而非 E-06-05 返回。
func (s *SubmissionStore) FeedTaken(ctx context.Context, feedURL, excludeID string) (bool, error) {
	var n int
	err := s.db.Read().QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM submissions
	WHERE feed_url = ? AND status IN ('draft', 'pending_ownership', 'pending_review') AND id <> ?)
OR EXISTS(SELECT 1 FROM blogs WHERE feed_url = ?)`, feedURL, excludeID, feedURL).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("check feed taken: %w", err)
	}
	return n != 0, nil
}

// SetChallenge 条件签发 / 轮换归属凭证（仅 pending_ownership 可写）。
// 返回 false 表示状态已被并发推进（申请人已验完或被驳回），调用方按 E-06-06 处理。
func (s *SubmissionStore) SetChallenge(ctx context.Context, id, method, challenge string) (bool, error) {
	res, err := s.db.Write().ExecContext(ctx, `
UPDATE submissions SET challenge_method = ?, challenge = ?, ownership_verified_at = NULL
WHERE id = ? AND status = 'pending_ownership'`, method, challenge, id)
	if err != nil {
		return false, fmt.Errorf("set submission challenge %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// MarkOwnershipVerified 条件更新 pending_ownership → pending_review 并记验证时间
// （false = 已被并发校验 / 状态已变，幂等）。凭证保留，供后台审核时回看方式。
func (s *SubmissionStore) MarkOwnershipVerified(ctx context.Context, id string, now int64) (bool, error) {
	res, err := s.db.Write().ExecContext(ctx, `
UPDATE submissions SET status = 'pending_review', ownership_verified_at = ?
WHERE id = ? AND status = 'pending_ownership'`, now, id)
	if err != nil {
		return false, fmt.Errorf("mark submission ownership verified %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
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

	// 通过即已认领：归属已在 S-06-5 由服务端抓取验证过，这里把**同一个凭证与方式**
	// 落进 claims，让 F-05 定期复查（ListClaimed 取全部 status='claimed'）比对的是
	// 博主真实放置的那串码。此前写的是合成值 "SUB-"+ULID，复查必然连续缺失、
	// 达阈值解除认领——等于入驻博客收录后会被自动踢出认领态。
	// challenge 仍要满足 C-10 唯一：缺凭证时（历史行）回落合成值。
	method := x.ChallengeMethod
	token := x.Challenge
	if method == "" || token == "" {
		method, token = "rss_challenge", "SUB-"+idgen.New()
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO claims (id, blog_id, owner_email, method, challenge, status, verified_at, created_at)
VALUES (?, ?, ?, ?, ?, 'claimed', ?, ?)`,
		idgen.New(), blogID, x.OwnerEmail, method, token, now, now); err != nil {
		return false, fmt.Errorf("approve insert claim: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit approve tx: %w", err)
	}
	return true, nil
}

// SetRejected 条件更新 pending_ownership / pending_review → rejected
// （幂等，写原因与审核留痕）。pending_ownership 也收：垃圾申请不必等申请人
// 先放验证码就能拒，与「拒绝不需要先验归属」同口径。
func (s *SubmissionStore) SetRejected(ctx context.Context, id, reason, reviewer string, now int64) (bool, error) {
	res, err := s.db.Write().ExecContext(ctx, `
UPDATE submissions SET status = 'rejected', reject_reason = ?, reviewed_by = ?, reviewed_at = ?
WHERE id = ? AND status IN ('pending_ownership', 'pending_review')`, reason, reviewer, now, id)
	if err != nil {
		return false, fmt.Errorf("set submission rejected %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}
