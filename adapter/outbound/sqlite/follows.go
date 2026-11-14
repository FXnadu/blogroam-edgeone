package sqlite

// follows.go 实现 core/usecase/follow 的 Store 契约（F-13 / 迁移 0005）。
//
// 口径：
//   - 关注目标是 blogs 行；关系行主键 (user_id, blog_id) 兜底幂等（C-15）；
//   - 关注列表按关注时间倒序，复合 cursor (created_at, blog_id)；
//   - 更新流按发布时间倒序，复合 cursor (published_at, article_id)，
//     复用 port.EncodeCursor / DecodeCursor，与 F-01/F-03 翻页口径一致；
//   - 更新流排除 status='offline' 的源（F-03 E-03-02 同口径），
//     abnormal 源保留历史文章（用户已主动关注，短暂失败不清空）。
//
// 所有查询走 r.db.Read()，写操作走 r.db.Write()（单连接串行，X-02 §4）。

import (
	"context"
	"database/sql"
	"fmt"

	"blogroam/core/model"
	"blogroam/core/port"
	"blogroam/core/usecase/follow"
)

var _ follow.Store = (*Repository)(nil)

// clampPageLimit 收敛分页大小（仓储层兜底；入口层已按 X-01 §3 收敛）。
func clampPageLimit(limit int) int {
	if limit <= 0 {
		return defaultFeedLimit
	}
	if limit > maxFeedLimit {
		return maxFeedLimit
	}
	return limit
}

// BlogStatus 查博客是否存在及状态（关注目标校验用）。
func (r *Repository) BlogStatus(ctx context.Context, id model.BlogID) (model.BlogStatus, bool, error) {
	var status model.BlogStatus
	err := r.db.Read().QueryRowContext(ctx,
		`SELECT status FROM blogs WHERE id = ?`, id).Scan(&status)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("query blog status %s: %w", id, err)
	}
	return status, true, nil
}

// IsFollowing 报告当前用户是否已关注该博客。
func (r *Repository) IsFollowing(ctx context.Context, userID model.UserID, blogID model.BlogID) (bool, error) {
	var one int
	err := r.db.Read().QueryRowContext(ctx,
		`SELECT 1 FROM follows WHERE user_id = ? AND blog_id = ?`, userID, blogID).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("query following %s/%s: %w", userID, blogID, err)
	}
	return true, nil
}

// CountFollowing 返回当前用户的关注总数（列表 total 与上限校验用）。
func (r *Repository) CountFollowing(ctx context.Context, userID model.UserID) (int, error) {
	var n int
	if err := r.db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM follows WHERE user_id = ?`, userID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count following %s: %w", userID, err)
	}
	return n, nil
}

// Follow 幂等写入关注关系（C-15：重复关注由主键 + ON CONFLICT 忽略）。
// 返回 true 表示本次新插入；false 表示已存在。
func (r *Repository) Follow(ctx context.Context, userID model.UserID, blogID model.BlogID) (bool, error) {
	res, err := r.db.Write().ExecContext(ctx, `
INSERT INTO follows (user_id, blog_id, created_at)
VALUES (?, ?, ?)
ON CONFLICT DO NOTHING`, userID, blogID, r.clock.Now().Unix())
	if err != nil {
		return false, fmt.Errorf("follow %s/%s: %w", userID, blogID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("follow rows affected: %w", err)
	}
	return n > 0, nil
}

// Unfollow 幂等删除关注关系；返回是否真的删除了一行。
func (r *Repository) Unfollow(ctx context.Context, userID model.UserID, blogID model.BlogID) (bool, error) {
	res, err := r.db.Write().ExecContext(ctx,
		`DELETE FROM follows WHERE user_id = ? AND blog_id = ?`, userID, blogID)
	if err != nil {
		return false, fmt.Errorf("unfollow %s/%s: %w", userID, blogID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("unfollow rows affected: %w", err)
	}
	return n > 0, nil
}

// FollowerCount 返回博客的关注者数（详情页 / 写操作响应展示用）。
func (r *Repository) FollowerCount(ctx context.Context, blogID model.BlogID) (int, error) {
	var n int
	if err := r.db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM follows WHERE blog_id = ?`, blogID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count followers %s: %w", blogID, err)
	}
	return n, nil
}

// ListFollowing 返回关注列表一页（关注时间倒序）。
// latest_article 用相关子查询取每博客最新一篇；关注数有上限（FOLLOW_MAX_COUNT），
// 单页最多 100 行，子查询走 idx_articles_blog_time，不会退化为全表扫描。
func (r *Repository) ListFollowing(ctx context.Context, userID model.UserID, q follow.PageQuery) ([]*follow.FollowedBlog, error) {
	limit := clampPageLimit(q.Limit)

	sqlBuf := `
SELECT f.created_at,
       b.id, b.name, b.site_url, b.status, b.description, b.icon_url,
       b.last_success_at, b.created_at,
       a.id, a.title, a.url, a.published_at
FROM follows f
JOIN blogs b ON b.id = f.blog_id
LEFT JOIN articles a ON a.id = (
    SELECT a2.id FROM articles a2
    WHERE a2.blog_id = f.blog_id
    ORDER BY a2.published_at DESC, a2.id DESC
    LIMIT 1
)
WHERE f.user_id = ?`
	args := make([]any, 0, 5)
	args = append(args, userID)
	if at, id, ok := port.DecodeCursor(q.Cursor); ok {
		sqlBuf += ` AND (f.created_at < ? OR (f.created_at = ? AND f.blog_id < ?))`
		args = append(args, at, at, id)
	}
	sqlBuf += ` ORDER BY f.created_at DESC, f.blog_id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := r.db.Read().QueryContext(ctx, sqlBuf, args...)
	if err != nil {
		return nil, fmt.Errorf("query following list %s: %w", userID, err)
	}
	defer rows.Close()

	out := make([]*follow.FollowedBlog, 0, limit)
	for rows.Next() {
		var (
			followedAt int64
			b          model.Blog
			desc       sql.NullString
			icon       sql.NullString
			lastOK     sql.NullInt64
			created    sql.NullInt64
			articleID  sql.NullString
			title      sql.NullString
			url        sql.NullString
			published  sql.NullInt64
		)
		if err := rows.Scan(&followedAt, &b.ID, &b.Name, &b.SiteURL, &b.Status,
			&desc, &icon, &lastOK, &created, &articleID, &title, &url, &published); err != nil {
			return nil, fmt.Errorf("scan following row: %w", err)
		}
		b.Description = desc.String
		b.IconURL = icon.String
		b.LastSuccessAt = lastOK.Int64
		b.CreatedAt = created.Int64
		item := &follow.FollowedBlog{Blog: b, FollowedAt: followedAt}
		if articleID.Valid && published.Valid && b.Status != model.BlogStatusOffline {
			item.LatestArticle = &follow.LatestArticle{
				ID:          model.ArticleID(articleID.String),
				Title:       title.String,
				URL:         url.String,
				PublishedAt: published.Int64,
			}
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// FollowingArticles 返回关注更新流一页：只含当前用户关注的博客，
// 按发布时间倒序、复合 cursor 翻页，排除 offline 源。
func (r *Repository) FollowingArticles(ctx context.Context, userID model.UserID, q follow.PageQuery) ([]*model.Article, error) {
	limit := clampPageLimit(q.Limit)

	sqlBuf := `SELECT ` + articleCols + `
FROM articles a
JOIN follows f ON f.blog_id = a.blog_id AND f.user_id = ?
JOIN blogs b ON b.id = a.blog_id
WHERE b.status != 'offline'`
	args := make([]any, 0, 5)
	args = append(args, userID)
	if at, id, ok := port.DecodeCursor(q.Cursor); ok {
		sqlBuf += ` AND (a.published_at < ? OR (a.published_at = ? AND a.id < ?))`
		args = append(args, at, at, id)
	}
	sqlBuf += ` ORDER BY a.published_at DESC, a.id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := r.db.Read().QueryContext(ctx, sqlBuf, args...)
	if err != nil {
		return nil, fmt.Errorf("query following articles %s: %w", userID, err)
	}
	defer rows.Close()
	articles, err := scanArticles(rows)
	if err != nil {
		return nil, err
	}
	return attachTags(ctx, r, articles)
}
