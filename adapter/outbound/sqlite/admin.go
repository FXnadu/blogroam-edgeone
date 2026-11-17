package sqlite

// admin.go 给管理后台（F-08 / T-5.1）补的统计 / 异常源 / 加源 / 改资料查询。
// 统计口径按 F-08 §4 写死（不受前台 30 天限制）：sources = status!=offline、
// articles = 全量、abnormal = status=abnormal、claims = status=claimed。
// 改资料只按白名单列 UPDATE，**绝不接受 tags（文章 tag）**（E-08-04）；
// blog_tags 是独立的博客自填标签，走同一白名单（迁移 0016）。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"blogroam/core/model"
	"blogroam/core/port"
)

// 文章审核（迁移 0019）：settings 只持久化这一个键，状态只有待审 / 已通过。
const (
	settingArticleReviewEnabled = "article_review_enabled"
	reviewStatusPending         = "pending"
	reviewStatusApproved        = "approved"
)

// Stats 返回 F-08 §4 的四项基础统计（单条 SELECT，避免全表扫描拖慢 serve）。
func (r *Repository) Stats(ctx context.Context) (sources, articles, abnormal, claims int64, err error) {
	err = r.db.Read().QueryRowContext(ctx, `
SELECT
	(SELECT count(*) FROM blogs WHERE status != 'offline'),
	(SELECT count(*) FROM articles),
	(SELECT count(*) FROM blogs WHERE status = 'abnormal'),
	(SELECT count(*) FROM claims WHERE status = 'claimed')`).
		Scan(&sources, &articles, &abnormal, &claims)
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("admin stats: %w", err)
	}
	return sources, articles, abnormal, claims, nil
}

// ListSourcesPaged 按状态列源（status 为空 = 全部），复合 cursor 翻页。
func (r *Repository) ListSourcesPaged(ctx context.Context, status, cursor string, limit int) ([]*model.Source, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	q := `SELECT ` + sourceCols + ` FROM blogs`
	args := make([]any, 0, 5)
	if status != "" {
		q += ` WHERE status = ?`
		args = append(args, status)
	} else {
		q += ` WHERE 1 = 1`
	}
	if at, id, ok := port.DecodeCursor(cursor); ok {
		q += ` AND (COALESCE(last_checked_at, 0) < ? OR (COALESCE(last_checked_at, 0) = ? AND id < ?))`
		args = append(args, at, at, id)
	}
	q += ` ORDER BY COALESCE(last_checked_at, 0) DESC, id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := r.db.Read().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("admin list sources: %w", err)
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

// ArticleReviewEnabled 读取全局审核开关；缺键按关闭处理（0019 已种子 '0'）。
func (r *Repository) ArticleReviewEnabled(ctx context.Context) (bool, error) {
	var v string
	err := r.db.Read().QueryRowContext(ctx,
		`SELECT value FROM settings WHERE key = ?`, settingArticleReviewEnabled).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read article review setting: %w", err)
	}
	return v == "1", nil
}

// SetArticleReviewEnabled 持久化开关（单行 UPSERT，鉴权与校验在入口层）。
func (r *Repository) SetArticleReviewEnabled(ctx context.Context, enabled bool, now int64) error {
	value := "0"
	if enabled {
		value = "1"
	}
	if _, err := r.db.Write().ExecContext(ctx, `
INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		settingArticleReviewEnabled, value, now); err != nil {
		return fmt.Errorf("save article review setting: %w", err)
	}
	return nil
}

// ListPendingArticles 返回待审文章一页（发布时间倒序 + 复合 cursor）。
// 后台列表用，不做源状态过滤：待审文章按入库时间线展示即可。
func (r *Repository) ListPendingArticles(ctx context.Context, cursor string, limit int) ([]*model.Article, error) {
	if limit <= 0 || limit > maxFeedLimit {
		limit = defaultFeedLimit
	}
	q := `SELECT ` + articleCols + `
FROM articles a
WHERE a.review_status = ?`
	args := []any{reviewStatusPending}
	if at, id, ok := port.DecodeCursor(cursor); ok {
		q += ` AND (a.published_at < ? OR (a.published_at = ? AND a.id < ?))`
		args = append(args, at, at, id)
	}
	q += ` ORDER BY a.published_at DESC, a.id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := r.db.Read().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query pending articles: %w", err)
	}
	defer rows.Close()
	return scanArticles(rows)
}

// ApproveArticles 把给定 id 的待审文章批量置为已通过；已通过 / 不存在的 id 忽略。
// 分批 UPDATE，避免超出 SQLite 单语句变量上限。返回实际放行条数。
func (r *Repository) ApproveArticles(ctx context.Context, ids []model.ArticleID) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	tx, err := r.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin approve articles: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // 提交后 Rollback 是 no-op

	const chunkSize = 500
	var approved int64
	for start := 0; start < len(ids); start += chunkSize {
		end := start + chunkSize
		if end > len(ids) {
			end = len(ids)
		}
		part := ids[start:end]
		placeholders := make([]string, len(part))
		args := make([]any, 0, len(part)+2)
		args = append(args, reviewStatusApproved, reviewStatusPending)
		for i, id := range part {
			placeholders[i] = "?"
			args = append(args, id)
		}
		res, err := tx.ExecContext(ctx,
			`UPDATE articles SET review_status = ? WHERE review_status = ? AND id IN (`+
				strings.Join(placeholders, ",")+`)`, args...)
		if err != nil {
			return 0, fmt.Errorf("approve articles: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		approved += n
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit approve articles: %w", err)
	}
	return approved, nil
}

// AddSource 手动加源（F-08 B-08-03；表单无**文章 tag**，但可带博客自填分类）。
// feed_url 唯一由 C-05 索引兜底；重复由入口层先经 FeedTaken 判 E-08-03。
// 公开编号 no 在同一事务内分配（迁移 0009）。
func (r *Repository) AddSource(ctx context.Context, id, name, siteURL, feedURL, description, blogTags string, now int64) error {
	tx, err := r.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin admin add source %s: %w", id, err)
	}
	defer tx.Rollback() //nolint:errcheck // 提交后 Rollback 是 no-op

	no, err := nextBlogNo(ctx, tx)
	if err != nil {
		return err
	}
	// 后台手动加源 = 系统订阅（迁移 0012），显式写 origin，不依赖列默认值。
	if _, err := tx.ExecContext(ctx, `
INSERT INTO blogs (id, no, name, site_url, feed_url, status, description, blog_tags, origin, created_at)
VALUES (?, ?, ?, ?, ?, 'normal', ?, ?, ?, ?)`, id, no, name, siteURL, feedURL,
		nullIfEmpty(description), blogTags, string(model.BlogOriginCurated), now); err != nil {
		return fmt.Errorf("admin add source %s: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit admin add source %s: %w", id, err)
	}
	return nil
}

// patchColumns 是 PATCH 允许的列白名单（F-08 §6；**没有文章 tag**，
// 但含博客自填标签列）。
var patchColumns = map[string]string{
	"name":        "name",
	"site_url":    "site_url",
	"description": "description",
	"feed_url":    "feed_url",
	"status":      "status",
	"blog_tags":   "blog_tags",
}

// PatchSource 按白名单短 UPDATE。返回 false 表示源不存在（E-07-07）。
// 非法列（含 tags）直接忽略，绝不拼接进 SQL（防注入 / 防绕过 UI 写文章 tag）。
func (r *Repository) PatchSource(ctx context.Context, id string, patch map[string]any, now int64) (bool, error) {
	set := make([]string, 0, len(patchColumns)+1)
	args := make([]any, 0, len(patchColumns)+2)
	// 固定顺序遍历，保证 SQL 可预测（map 迭代顺序随机不影响结果，但便于测试）。
	for _, key := range []string{"name", "site_url", "description", "feed_url", "status", "blog_tags"} {
		if v, ok := patch[key]; ok {
			set = append(set, patchColumns[key]+" = ?")
			args = append(args, v)
		}
	}
	if len(set) == 0 {
		// 空 patch：仍要区分「源是否存在」。
		var n int
		if err := r.db.Read().QueryRowContext(ctx,
			`SELECT count(*) FROM blogs WHERE id = ?`, id).Scan(&n); err != nil {
			return false, fmt.Errorf("admin patch source %s: %w", id, err)
		}
		return n > 0, nil
	}
	set = append(set, "last_checked_at = ?")
	args = append(args, now, id)
	res, err := r.db.Write().ExecContext(ctx,
		`UPDATE blogs SET `+strings.Join(set, ", ")+` WHERE id = ?`, args...)
	if err != nil {
		return false, fmt.Errorf("admin patch source %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}
