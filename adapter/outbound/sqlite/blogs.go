package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"blogroam/core/model"
	"blogroam/core/port"
	"blogroam/core/usecase/directory"
)

// blogs.go 实现 core/usecase/directory 的 Store 契约（F-03 / T-3.4）。
// 口径：
//   - 目录含全部状态（offline 保留记录，E-03-02；「已下架」由前端按
//     status 映射文案）；文章列表对 offline 博客返回空（F-03 §5）；
//   - claimed 是派生值：claims 表存在 status='claimed' 记录（F-03 §4）；
//   - 目录 tags[] 是派生值：近 BLOG_TAG_WINDOW_DAYS 文章 tag 聚合
//     （每博客最多 BLOG_TAG_AGG_SAMPLE 篇参与计算，取前 BLOG_TAG_LIMIT
//     个，按频次降序、同频字典序；不落库，F-03 §4）；
//   - 目录按页码翻页（q.Page → OFFSET，X-01 §1.2）；博客文章列表仍用
//     port.EncodeCursor 的不透明复合游标（(published_at, id)）。

var _ directory.Store = (*Repository)(nil)

const blogCols = `b.id, b.no, b.name, b.site_url, b.status, b.description, b.icon_url,
	b.blog_tags, b.last_success_at, b.created_at, b.origin, b.archived_at`

// blogFilter 组装目录的筛选条件（tag / blog_tag / q），不带分页。
// ListBlogs 与 CountBlogsFiltered 共用同一份，卡片和「共 N 页」才不会各说各话。
func (r *Repository) blogFilter(q directory.ListQuery) (string, []any) {
	args := make([]any, 0, 6)
	conds := make([]string, 0, 3)
	if q.Tag != "" {
		// 派生 tag 精确过滤：与聚合窗口同口径（F-03 §6，tag 语义区别于 /search）。
		since := r.clock.Now().Add(-time.Duration(r.blogTagWindowDays) * 24 * time.Hour).Unix()
		conds = append(conds, `EXISTS (
	SELECT 1 FROM articles a2
	JOIN article_tags t2 ON t2.article_id = a2.id
	WHERE a2.blog_id = b.id AND t2.tag = ? AND a2.published_at >= ?)`)
		args = append(args, q.Tag, since)
	}
	if q.BlogTag != "" {
		// 博客自填标签按完整逗号边界整项过滤（迁移 0016）：与派生 tag 是不同数据源，可叠加。
		conds = append(conds, `instr(',' || b.blog_tags || ',', ',' || ? || ',') > 0`)
		args = append(args, q.BlogTag)
	}
	if q.Q != "" {
		// 成员搜索：博客名 / 站点地址 / 简介三个字段任一命中（与文章搜索
		// 分开，不加时间窗口；wildcard 按字面量转义）。
		like := "%" + escapeLike(q.Q) + "%"
		conds = append(conds, `(b.name LIKE ? ESCAPE '\' OR b.site_url LIKE ? ESCAPE '\' OR ifnull(b.description, '') LIKE ? ESCAPE '\')`)
		args = append(args, like, like, like)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return ` WHERE ` + strings.Join(conds, ` AND `), args
}

// ListBlogs 返回目录一页（last_success_at 倒序，无值排最后）。
func (r *Repository) ListBlogs(ctx context.Context, q directory.ListQuery) ([]*directory.BlogCard, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = defaultFeedLimit
	}
	if limit > maxFeedLimit {
		limit = maxFeedLimit
	}

	where, args := r.blogFilter(q)
	sqlBuf := `SELECT ` + blogCols + `,
	EXISTS(SELECT 1 FROM claims c WHERE c.blog_id = b.id AND c.status = 'claimed') AS claimed
FROM blogs b` + where + `
ORDER BY ifnull(b.last_success_at, 0) DESC, b.id DESC LIMIT ? OFFSET ?`
	args = append(args, limit, blogOffset(q.Page, limit))

	rows, err := r.db.Read().QueryContext(ctx, sqlBuf, args...)
	if err != nil {
		return nil, fmt.Errorf("query blogs: %w", err)
	}
	defer rows.Close()
	var out []*directory.BlogCard
	for rows.Next() {
		card, err := scanBlogCard(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, card)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return r.attachDerivedTags(ctx, out)
}

// blogOffset 把页码换算成 OFFSET；页码小于 1 与失效 cursor 同口径回落第一页
// （E-03-04，不报 4xx）。越界页由 inbound 依匹配条数先收敛，这里不会算出天文数字。
func blogOffset(page, limit int) int {
	if page < 1 {
		page = 1
	}
	return (page - 1) * limit
}

// CountBlogs 返回目录收录的博客总数（含 offline 保留记录，与 ListBlogs
// 的目录口径一致；不受 tag / page 影响）。
func (r *Repository) CountBlogs(ctx context.Context) (int, error) {
	var n int
	if err := r.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM blogs`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count blogs: %w", err)
	}
	return n, nil
}

// CountBlogsFiltered 返回与 ListBlogs 同一套筛选条件命中的条数（忽略分页），
// 供目录分页器算总页数；无筛选时与 CountBlogs 同值。
func (r *Repository) CountBlogsFiltered(ctx context.Context, q directory.ListQuery) (int, error) {
	where, args := r.blogFilter(q)
	var n int
	if err := r.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM blogs b`+where, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count filtered blogs: %w", err)
	}
	return n, nil
}

// GetBlog 返回单个博客详情（不存在 → directory.ErrNotFound，E-03-01）。
func (r *Repository) GetBlog(ctx context.Context, id model.BlogID) (*directory.BlogCard, error) {
	return r.getBlog(ctx, `b.id = ?`, id)
}

// GetBlogByNo 按公开编号（类 QQ 号）取博客详情；不存在同样返回 ErrNotFound。
func (r *Repository) GetBlogByNo(ctx context.Context, no int64) (*directory.BlogCard, error) {
	return r.getBlog(ctx, `b.no = ?`, no)
}

func (r *Repository) getBlog(ctx context.Context, where string, arg any) (*directory.BlogCard, error) {
	row := r.db.Read().QueryRowContext(ctx, `SELECT `+blogCols+`,
	EXISTS(SELECT 1 FROM claims c WHERE c.blog_id = b.id AND c.status = 'claimed') AS claimed
FROM blogs b WHERE `+where, arg)
	card, err := scanBlogCard(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, directory.ErrNotFound
		}
		return nil, fmt.Errorf("query blog %v: %w", arg, err)
	}
	out := []*directory.BlogCard{card}
	if _, err := r.attachDerivedTags(ctx, out); err != nil {
		return nil, err
	}
	return out[0], nil
}

// BlogArticles 返回该博客的文章列表（时间倒序 + 复合 cursor；
// offline 不展示文章 → 空，E-03-02；不存在也返回空，由入口层先查 Get）。
func (r *Repository) BlogArticles(ctx context.Context, id model.BlogID, q directory.ListQuery) ([]*model.Article, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = defaultFeedLimit
	}
	if limit > maxFeedLimit {
		limit = maxFeedLimit
	}
	sqlBuf := `SELECT ` + articleCols + `
FROM articles a
JOIN blogs b ON b.id = a.blog_id
WHERE a.blog_id = ? AND b.status != 'offline' AND a.review_status = 'approved'`
	args := make([]any, 0, 5)
	args = append(args, id)
	if at, curID, ok := port.DecodeCursor(q.Cursor); ok {
		sqlBuf += ` AND (a.published_at < ? OR (a.published_at = ? AND a.id < ?))`
		args = append(args, at, at, curID)
	}
	sqlBuf += ` ORDER BY a.published_at DESC, a.id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := r.db.Read().QueryContext(ctx, sqlBuf, args...)
	if err != nil {
		return nil, fmt.Errorf("query blog articles %s: %w", id, err)
	}
	defer rows.Close()
	articles, err := scanArticles(rows)
	if err != nil {
		return nil, err
	}
	return attachTags(ctx, r, articles)
}

// NamesOf 批量取博客名（卡片 blog_name 投影，避免 N+1）。
func (r *Repository) NamesOf(ctx context.Context, ids []model.BlogID) (map[model.BlogID]string, error) {
	out := make(map[model.BlogID]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := r.db.Read().QueryContext(ctx,
		`SELECT id, name FROM blogs WHERE id IN (`+strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("query blog names: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("scan blog name: %w", err)
		}
		out[model.BlogID(id)] = name
	}
	return out, rows.Err()
}

func (r *Repository) IconsOf(ctx context.Context, ids []model.BlogID) (map[model.BlogID]string, error) {
	out := make(map[model.BlogID]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := r.db.Read().QueryContext(ctx,
		`SELECT id, icon_url FROM blogs WHERE icon_url IS NOT NULL AND id IN (`+strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("query blog icons: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, icon string
		if err := rows.Scan(&id, &icon); err != nil {
			return nil, fmt.Errorf("scan blog icon: %w", err)
		}
		out[model.BlogID(id)] = icon
	}
	return out, rows.Err()
}

// NosOf 批量取博客公开编号（卡片 blog_no 投影，避免 N+1）。
func (r *Repository) NosOf(ctx context.Context, ids []model.BlogID) (map[model.BlogID]int64, error) {
	out := make(map[model.BlogID]int64, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := r.db.Read().QueryContext(ctx,
		`SELECT id, no FROM blogs WHERE no IS NOT NULL AND id IN (`+strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("query blog nos: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id string
			no int64
		)
		if err := rows.Scan(&id, &no); err != nil {
			return nil, fmt.Errorf("scan blog no: %w", err)
		}
		out[model.BlogID(id)] = no
	}
	return out, rows.Err()
}

// scanBlogCard 扫描一行目录投影（兼容 *sql.Rows 与 *sql.Row）。
func scanBlogCard(s scanner) (*directory.BlogCard, error) {
	var (
		b          model.Blog
		no         sql.NullInt64
		des        sql.NullString
		icon       sql.NullString
		lastOk     sql.NullInt64
		created    sql.NullInt64
		claimed    sql.NullInt64
		archivedAt sql.NullInt64
	)
	if err := s.Scan(&b.ID, &no, &b.Name, &b.SiteURL, &b.Status, &des, &icon,
		&b.BlogTags, &lastOk, &created, &b.Origin, &archivedAt, &claimed); err != nil {
		return nil, err
	}
	b.No = no.Int64
	b.Description = des.String
	b.IconURL = icon.String
	b.LastSuccessAt = lastOk.Int64
	b.CreatedAt = created.Int64
	b.ArchivedAt = archivedAt.Int64
	return &directory.BlogCard{Blog: b, Claimed: claimed.Int64 != 0}, nil
}

// attachDerivedTags 批量计算派生 tag（F-03 §4 聚合规则）：
// 近窗口、每博客最多 aggSample 篇参与、按频次降序同频字典序取前 limit 个。
// 用窗口函数限参与文章数（E-03-06：聚合规模有上限）。
func (r *Repository) attachDerivedTags(ctx context.Context, cards []*directory.BlogCard) ([]*directory.BlogCard, error) {
	if len(cards) == 0 {
		return cards, nil
	}
	ids := make([]any, len(cards))
	placeholders := make([]string, len(cards))
	for i, c := range cards {
		ids[i] = c.Blog.ID
		placeholders[i] = "?"
	}
	since := r.clock.Now().Add(-time.Duration(r.blogTagWindowDays) * 24 * time.Hour).Unix()

	// ROW_NUMBER 限定每个博客参与聚合的文章数（最新的 aggSample 篇），
	// 计数后全局按 (cnt DESC, tag ASC) 排序，Go 侧按出现顺序取每博客前 N。
	rows, err := r.db.Read().QueryContext(ctx, `
WITH ranked AS (
	SELECT a.id AS aid, a.blog_id AS bid,
	       ROW_NUMBER() OVER (PARTITION BY a.blog_id ORDER BY a.published_at DESC, a.id DESC) AS rn
	FROM articles a
	WHERE a.published_at >= ? AND a.blog_id IN (`+strings.Join(placeholders, ",")+`)
)
SELECT ranked.bid, t.tag, COUNT(*) AS cnt
FROM ranked
JOIN article_tags t ON t.article_id = ranked.aid
WHERE ranked.rn <= ?
GROUP BY ranked.bid, t.tag
ORDER BY cnt DESC, t.tag ASC`,
		append([]any{since}, append(ids, r.blogTagAggSample)...)...)
	if err != nil {
		return nil, fmt.Errorf("query derived tags: %w", err)
	}
	defer rows.Close()

	counts := make(map[model.BlogID]int)
	for rows.Next() {
		var (
			bid string
			tag string
			cnt int
		)
		if err := rows.Scan(&bid, &tag, &cnt); err != nil {
			return nil, fmt.Errorf("scan derived tag: %w", err)
		}
		id := model.BlogID(bid)
		if counts[id] >= r.blogTagLimit {
			continue // 全局有序：每博客取满 N 个后跳过其余
		}
		counts[id]++
		for _, c := range cards {
			if c.Blog.ID == id {
				c.Tags = append(c.Tags, model.Tag(tag))
				break
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return cards, nil
}
