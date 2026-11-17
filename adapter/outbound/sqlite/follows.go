package sqlite

// follows.go 实现 core/usecase/follow 的 Store 契约（F-13 / F-14 迁移 0006）。
//
// 口径：
//   - 关注目标是 blogs 行；0006 起关注与隐藏共用 user_blog_states 三态表（C-16），
//     本文件所有查询一律带 state='following'（漏一处即泄露被隐藏数，F-14 §4）；
//   - 写操作统一走 relations.go 的 SetState / ClearState，任意两态 UPSERT 直达；
//   - 关注列表按 state_changed_at 倒序（对外字段仍叫 followed_at），
//     复合 cursor (state_changed_at, blog_id)；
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
	"blogroam/core/usecase/relation"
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

// IsFollowing 报告当前用户是否已关注该博客（只认 state='following'）。
func (r *Repository) IsFollowing(ctx context.Context, userID model.UserID, blogID model.BlogID) (bool, error) {
	var one int
	err := r.db.Read().QueryRowContext(ctx,
		`SELECT 1 FROM user_blog_states WHERE user_id = ? AND blog_id = ? AND state = 'following'`,
		userID, blogID).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("query following %s/%s: %w", userID, blogID, err)
	}
	return true, nil
}

// CountFollowing 返回当前用户的关注总数（列表 total 与上限校验用）。
// blocked 行不计入（BLOCK_MAX_COUNT 与 FOLLOW_MAX_COUNT 各自独立）。
func (r *Repository) CountFollowing(ctx context.Context, userID model.UserID) (int, error) {
	return r.CountState(ctx, userID, relation.StateFollowing)
}

// Follow 幂等写入关注关系；已隐藏时 UPSERT 覆盖为 following，隐藏自动解除
// （F-14 §5：任意两态直接跳转，不要求先撤销）。
func (r *Repository) Follow(ctx context.Context, userID model.UserID, blogID model.BlogID) (bool, error) {
	return r.SetState(ctx, userID, blogID, relation.StateFollowing)
}

// Unfollow 幂等删除关注关系；只删 state='following' 的行，
// 绝不误删同一关系上的 blocked（F-14 §5）。
func (r *Repository) Unfollow(ctx context.Context, userID model.UserID, blogID model.BlogID) (bool, error) {
	return r.ClearState(ctx, userID, blogID, relation.StateFollowing)
}

// FollowerCount 返回博客的关注者数（详情页 / 写操作响应展示用）。
// ⚠ blocked 行绝不计入：否则等于对外泄露「多少人隐藏了我」（F-14 §4 / F-13 §7）。
func (r *Repository) FollowerCount(ctx context.Context, blogID model.BlogID) (int, error) {
	var n int
	if err := r.db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM user_blog_states WHERE blog_id = ? AND state = 'following'`,
		blogID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count followers %s: %w", blogID, err)
	}
	return n, nil
}

// ListFollowing 返回关注列表一页（state_changed_at 倒序；对外字段仍叫 followed_at）。
// latest_article 用相关子查询取每博客最新一篇；关注数有上限（FOLLOW_MAX_COUNT），
// 单页最多 100 行，子查询走 idx_articles_blog_time，不会退化为全表扫描。
func (r *Repository) ListFollowing(ctx context.Context, userID model.UserID, q follow.PageQuery) ([]*follow.FollowedBlog, error) {
	limit := clampPageLimit(q.Limit)

	sqlBuf := `
SELECT f.state_changed_at,
       b.id, b.no, b.name, b.site_url, b.status, b.description, b.icon_url,
       b.last_success_at, b.created_at,
       a.id, a.title, a.url, a.published_at
FROM user_blog_states f
JOIN blogs b ON b.id = f.blog_id
LEFT JOIN articles a ON a.id = (
    SELECT a2.id FROM articles a2
    WHERE a2.blog_id = f.blog_id AND a2.review_status = 'approved'
    ORDER BY a2.published_at DESC, a2.id DESC
    LIMIT 1
)
WHERE f.user_id = ? AND f.state = 'following'`
	args := make([]any, 0, 5)
	args = append(args, userID)
	if at, id, ok := port.DecodeCursor(q.Cursor); ok {
		sqlBuf += ` AND (f.state_changed_at < ? OR (f.state_changed_at = ? AND f.blog_id < ?))`
		args = append(args, at, at, id)
	}
	sqlBuf += ` ORDER BY f.state_changed_at DESC, f.blog_id DESC LIMIT ?`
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
			no         sql.NullInt64
			desc       sql.NullString
			icon       sql.NullString
			lastOK     sql.NullInt64
			created    sql.NullInt64
			articleID  sql.NullString
			title      sql.NullString
			url        sql.NullString
			published  sql.NullInt64
		)
		if err := rows.Scan(&followedAt, &b.ID, &no, &b.Name, &b.SiteURL, &b.Status,
			&desc, &icon, &lastOK, &created, &articleID, &title, &url, &published); err != nil {
			return nil, fmt.Errorf("scan following row: %w", err)
		}
		b.No = no.Int64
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
// 按发布时间倒序、复合 cursor 翻页，排除 offline 源与已归档博客；
// q.BlogID 非空时只看该博客。
// 归档过滤不可省：注销归档只写 blogs.archived_at、不改 status（F-04 v0.12 /
// 迁移 0014），归档博客的 status 仍是 normal，故 `!= 'offline'` 挡不住它。
// 与 Feed / searchWhere 同口径——「不进入信息流与搜索」也含关注流。
func (r *Repository) FollowingArticles(ctx context.Context, userID model.UserID, q follow.PageQuery) ([]*model.Article, error) {
	limit := clampPageLimit(q.Limit)

	sqlBuf := `SELECT ` + articleCols + `
FROM articles a
JOIN user_blog_states f ON f.blog_id = a.blog_id AND f.user_id = ? AND f.state = 'following'
JOIN blogs b ON b.id = a.blog_id
WHERE b.status != 'offline' AND b.archived_at IS NULL
	AND a.review_status = 'approved'`
	args := make([]any, 0, 5)
	args = append(args, userID)
	if q.BlogID != "" {
		sqlBuf += ` AND a.blog_id = ?`
		args = append(args, q.BlogID)
	}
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
