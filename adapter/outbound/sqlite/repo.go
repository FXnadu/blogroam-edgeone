package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"blogroam/core/model"
	"blogroam/core/port"
	"blogroam/platform/idgen"
)

// Repository 实现 port.SourceRepository / port.ArticleWriter / port.ArticleReader。
// 写操作一律走 db.Write()（单连接串行），读操作走 db.Read()。
type Repository struct {
	db    *DB
	clock port.Clock
}

var (
	_ port.SourceRepository = (*Repository)(nil)
	_ port.ArticleWriter    = (*Repository)(nil)
	_ port.ArticleReader    = (*Repository)(nil)
)

// NewRepository 构造 repository。
func NewRepository(db *DB, clock port.Clock) *Repository {
	return &Repository{db: db, clock: clock}
}

// ---- 通用 ----

// nullIfEmpty 把「空串 = 无值」的领域约定映射为 SQL NULL（时间 0 同理）。
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullIfZero(t int64) any {
	if t == 0 {
		return nil
	}
	return t
}

// ---- port.SourceRepository ----

const sourceCols = `id, name, site_url, feed_url, pending_feed_url, status, description,
	consecutive_failures, last_success_at, last_checked_at, last_failure_reason,
	discovered_from, created_at`

func scanSource(s scanner) (*model.Source, error) {
	var (
		src           model.Source
		pendingFeed   sql.NullString
		description   sql.NullString
		lastSuccess   sql.NullInt64
		lastChecked   sql.NullInt64
		lastFailReason sql.NullString
		discoveredFrom sql.NullString
	)
	if err := s.Scan(&src.ID, &src.Name, &src.SiteURL, &src.FeedURL, &pendingFeed, &src.Status,
		&description, &src.ConsecutiveFailures, &lastSuccess, &lastChecked, &lastFailReason,
		&discoveredFrom, &src.CreatedAt); err != nil {
		return nil, err
	}
	src.PendingFeedURL = pendingFeed.String
	src.Description = description.String
	src.LastSuccessAt = lastSuccess.Int64
	src.LastCheckedAt = lastChecked.Int64
	src.LastFailureReason = lastFailReason.String
	src.DiscoveredFrom = discoveredFrom.String
	return &src, nil
}

type scanner interface {
	Scan(dest ...any) error
}

// ListDue 返回应抓取的源：status=normal，最久未检查者优先（NULL 最先）。
// 「due」的调度口径（interval / next_crawl）由 F-09 / T-2.5 演进；v1 每轮全量。
func (r *Repository) ListDue(ctx context.Context, _ time.Time, limit int) ([]*model.Source, error) {
	if limit <= 0 {
		limit = 1000
	}
	rows, err := r.db.Read().QueryContext(ctx, `
SELECT `+sourceCols+` FROM blogs
WHERE status = 'normal'
ORDER BY last_checked_at ASC
LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list due sources: %w", err)
	}
	defer rows.Close()
	var out []*model.Source
	for rows.Next() {
		s, err := scanSource(rows)
		if err != nil {
			return nil, fmt.Errorf("scan source: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Save 保存源（全字段 upsert；created_at 不回写）。
func (r *Repository) Save(ctx context.Context, s *model.Source) error {
	_, err := r.db.Write().ExecContext(ctx, `
INSERT INTO blogs (`+sourceCols+`)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT (id) DO UPDATE SET
	name = excluded.name, site_url = excluded.site_url, feed_url = excluded.feed_url,
	pending_feed_url = excluded.pending_feed_url, status = excluded.status,
	description = excluded.description, consecutive_failures = excluded.consecutive_failures,
	last_success_at = excluded.last_success_at, last_checked_at = excluded.last_checked_at,
	last_failure_reason = excluded.last_failure_reason, discovered_from = excluded.discovered_from`,
		s.ID, s.Name, s.SiteURL, s.FeedURL, nullIfEmpty(s.PendingFeedURL), s.Status,
		nullIfEmpty(s.Description), s.ConsecutiveFailures, nullIfZero(s.LastSuccessAt),
		nullIfZero(s.LastCheckedAt), nullIfEmpty(s.LastFailureReason), nullIfEmpty(s.DiscoveredFrom),
		s.CreatedAt)
	if err != nil {
		return fmt.Errorf("save source %s: %w", s.ID, err)
	}
	return nil
}

// MarkFailure 记一次失败：计数 +1、记录原因与检查时间。
// 状态机（连续达阈值转 abnormal）属 F-07 / T-2.12，此处只落数据。
func (r *Repository) MarkFailure(ctx context.Context, id model.SourceID, reason error) error {
	now := r.clock.Now().Unix()
	_, err := r.db.Write().ExecContext(ctx, `
UPDATE blogs SET
	consecutive_failures = consecutive_failures + 1,
	last_checked_at = ?,
	last_failure_reason = ?
WHERE id = ?`, now, reason.Error(), id)
	if err != nil {
		return fmt.Errorf("mark failure for %s: %w", id, err)
	}
	return nil
}

// ---- port.ArticleWriter ----

// UpsertBatch 幂等批量入库：ON CONFLICT DO NOTHING（C-06：GUID 优先 + 规范化 URL 回退）。
// 冲突一律忽略、不更新旧值（F-10）；返回新插入文章的 ID（由本层生成 ULID，
// 结构 §4.1「id 生成形式由适配层决定」）。空 GUID 落 NULL，避免空串撞唯一索引。
func (r *Repository) UpsertBatch(ctx context.Context, items []*model.Article) ([]model.ArticleID, error) {
	if len(items) == 0 {
		return nil, nil
	}
	now := r.clock.Now().Unix()
	tx, err := r.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin upsert: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // 提交后 Rollback 是 no-op

	var inserted []model.ArticleID
	for _, a := range items {
		id := model.ArticleID(idgen.New())
		res, err := tx.ExecContext(ctx, `
INSERT INTO articles (id, blog_id, guid, url, normalized_url, title, author, published_at, summary, first_seen_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT DO NOTHING`,
			id, a.BlogID, nullIfEmpty(a.GUID), a.URL, a.NormalizedURL, a.Title,
			nullIfEmpty(a.Author), a.PublishedAt, nullIfEmpty(a.Summary), now)
		if err != nil {
			return nil, fmt.Errorf("insert article (url=%s): %w", a.URL, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return nil, fmt.Errorf("rows affected: %w", err)
		}
		if n == 0 {
			continue // 已存在：幂等跳过，不改旧值
		}
		a.ID = id
		inserted = append(inserted, id)
		for _, tag := range a.Tags {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO tags (tag) VALUES (?) ON CONFLICT DO NOTHING`, string(tag)); err != nil {
				return nil, fmt.Errorf("insert tag %q: %w", tag, err)
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO article_tags (article_id, tag) VALUES (?, ?) ON CONFLICT DO NOTHING`,
				id, string(tag)); err != nil {
				return nil, fmt.Errorf("link tag %q: %w", tag, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit upsert: %w", err)
	}
	return inserted, nil
}

// ---- port.ArticleReader ----

const articleCols = `a.id, a.blog_id, a.guid, a.url, a.normalized_url, a.title, a.author,
	a.published_at, a.summary, a.first_seen_at`

// 默认与上限取自 X-01 §3（limit 默认 30 / 上限 100）；配置化收敛由读 API 层（T-3.1）统一。
const (
	defaultFeedLimit = 30
	maxFeedLimit     = 100
)

// Feed 返回信息流一页：只含正常源（F-1.6）、发布时间倒序、复合 cursor 翻页（X-01 §1）。
// 最小纵切口径：30 天窗口、按天分组、tag 语义细化随 T-3.1（B）落地；此处保证
// 分页契约（不重不漏）与可见性口径可用。
func (r *Repository) Feed(ctx context.Context, q port.FeedQuery) ([]*model.Article, error) {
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
WHERE b.status = 'normal'`
	args := make([]any, 0, 4)
	if q.Tag != "" {
		sqlBuf += ` AND a.id IN (SELECT article_id FROM article_tags WHERE tag = ?)`
		args = append(args, q.Tag)
	}
	if at, id, ok := port.DecodeCursor(q.Cursor); ok {
		sqlBuf += ` AND (a.published_at < ? OR (a.published_at = ? AND a.id < ?))`
		args = append(args, at, at, id)
	}
	sqlBuf += ` ORDER BY a.published_at DESC, a.id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := r.db.Read().QueryContext(ctx, sqlBuf, args...)
	if err != nil {
		return nil, fmt.Errorf("query feed: %w", err)
	}
	defer rows.Close()
	articles, err := scanArticles(rows)
	if err != nil {
		return nil, err
	}
	return attachTags(ctx, r, articles)
}

// Search 属 T-3.3（后端 B）：范围裁剪 + 结果上限 + LIKE 转义在彼处落地。
func (r *Repository) Search(context.Context, port.SearchQuery) ([]*model.Article, error) {
	return nil, errors.New("sqlite: Search 未实现（T-3.3，后端 B）")
}

func scanArticles(rows *sql.Rows) ([]*model.Article, error) {
	var out []*model.Article
	for rows.Next() {
		var (
			a        model.Article
			guid     sql.NullString
			author   sql.NullString
			summary  sql.NullString
		)
		if err := rows.Scan(&a.ID, &a.BlogID, &guid, &a.URL, &a.NormalizedURL, &a.Title,
			&author, &a.PublishedAt, &summary, &a.FirstSeenAt); err != nil {
			return nil, fmt.Errorf("scan article: %w", err)
		}
		a.GUID = guid.String
		a.Author = author.String
		a.Summary = summary.String
		out = append(out, &a)
	}
	return out, rows.Err()
}

// attachTags 为一页文章批量装载 tag（一次查询，避免 N+1）。
func attachTags(ctx context.Context, r *Repository, articles []*model.Article) ([]*model.Article, error) {
	if len(articles) == 0 {
		return articles, nil
	}
	placeholders := ""
	args := make([]any, 0, len(articles))
	for i, a := range articles {
		if i > 0 {
			placeholders += ","
		}
		placeholders += "?"
		args = append(args, a.ID)
	}
	rows, err := r.db.Read().QueryContext(ctx,
		`SELECT article_id, tag FROM article_tags WHERE article_id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("query article tags: %w", err)
	}
	defer rows.Close()
	byID := make(map[model.ArticleID][]model.Tag, len(articles))
	for rows.Next() {
		var (
			articleID string
			tag       string
		)
		if err := rows.Scan(&articleID, &tag); err != nil {
			return nil, fmt.Errorf("scan article tag: %w", err)
		}
		byID[model.ArticleID(articleID)] = append(byID[model.ArticleID(articleID)], model.Tag(tag))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, a := range articles {
		a.Tags = byID[a.ID]
	}
	return articles, nil
}
