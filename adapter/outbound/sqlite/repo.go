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
	"blogroam/platform/idgen"
)

// Repository 实现 port.SourceRepository / port.ArticleWriter / port.ArticleReader。
// 写操作一律走 db.Write()（单连接串行），读操作走 db.Read()。
type Repository struct {
	db    *DB
	clock port.Clock

	// 读路径窗口参数（T-3.1 / T-3.3 / T-3.4，B 落地；默认值见下方常量，
	// 组合根从 platform/config 注入覆盖）。
	feedWindowDays int // F-1.1：信息流近 30 天（FEED_WINDOW_DAYS）
	// F-01 §4：同一博客同一自然日最多上首页的文章数（FEED_MAX_PER_BLOG_PER_DAY）；
	// ≤0 表示不限制（仅测试/排障用）。
	feedMaxPerBlogPerDay int
	searchSinceDays      int // F-2.4：搜索近 1 年（X-05 SEARCH_SINCE_DAYS）
	blogTagWindowDays    int // F-03 §4：目录派生 tag 聚合窗口（BLOG_TAG_WINDOW_DAYS）
	blogTagLimit         int // F-03 §4：派生 tag 展示个数（BLOG_TAG_LIMIT）
	blogTagAggSample     int // F-03 §4：单次聚合参与计算的最大文章数（BLOG_TAG_AGG_SAMPLE）
}

var (
	_ port.SourceRepository = (*Repository)(nil)
	_ port.ArticleWriter    = (*Repository)(nil)
	_ port.ArticleReader    = (*Repository)(nil)
)

// 读路径窗口默认值（X-05 §1.1 / §1.2；改默认值先改 X-05）。
const (
	defaultFeedWindowDays = 30
	// F-01 §4：同一博客同一自然日最多上首页的文章数（X-05 FEED_MAX_PER_BLOG_PER_DAY）。
	defaultFeedMaxPerBlogPerDay = 3
	defaultSearchSinceDays      = 365
	defaultBlogTagWindowDays    = 90
	defaultBlogTagLimit         = 8
	defaultBlogTagAggSample     = 500
)

// RepositoryOption 是 NewRepository 的可选参数（变长参数保持既有调用兼容）。
type RepositoryOption func(*Repository)

// WithFeedWindowDays 覆盖信息流时间窗（≤0 = 不设窗，仅测试用）。
func WithFeedWindowDays(days int) RepositoryOption {
	return func(r *Repository) { r.feedWindowDays = days }
}

// WithFeedMaxPerBlogPerDay 覆盖「同一博客同一自然日」展示上限（≤0 = 不限制）。
func WithFeedMaxPerBlogPerDay(n int) RepositoryOption {
	return func(r *Repository) { r.feedMaxPerBlogPerDay = n }
}

// WithSearchSinceDays 覆盖搜索时间范围（≤0 = 不设范围，仅测试用）。
func WithSearchSinceDays(days int) RepositoryOption {
	return func(r *Repository) { r.searchSinceDays = days }
}

// WithBlogTagParams 覆盖目录派生 tag 聚合参数（窗口天数 / 展示个数 / 采样上限）。
func WithBlogTagParams(windowDays, limit, aggSample int) RepositoryOption {
	return func(r *Repository) {
		if windowDays > 0 {
			r.blogTagWindowDays = windowDays
		}
		if limit > 0 {
			r.blogTagLimit = limit
		}
		if aggSample > 0 {
			r.blogTagAggSample = aggSample
		}
	}
}

// NewRepository 构造 repository。
func NewRepository(db *DB, clock port.Clock, opts ...RepositoryOption) *Repository {
	r := &Repository{
		db:                   db,
		clock:                clock,
		feedWindowDays:       defaultFeedWindowDays,
		feedMaxPerBlogPerDay: defaultFeedMaxPerBlogPerDay,
		searchSinceDays:      defaultSearchSinceDays,
		blogTagWindowDays:    defaultBlogTagWindowDays,
		blogTagLimit:         defaultBlogTagLimit,
		blogTagAggSample:     defaultBlogTagAggSample,
	}
	for _, opt := range opts {
		opt(r)
	}
	return r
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
	discovered_from, created_at, etag, last_modified, icon_url, archived_at`

func scanSource(s scanner) (*model.Source, error) {
	var (
		src            model.Source
		pendingFeed    sql.NullString
		description    sql.NullString
		lastSuccess    sql.NullInt64
		lastChecked    sql.NullInt64
		lastFailReason sql.NullString
		discoveredFrom sql.NullString
		etag           sql.NullString
		lastModified   sql.NullString
		iconURL        sql.NullString
		archivedAt     sql.NullInt64
	)
	if err := s.Scan(&src.ID, &src.Name, &src.SiteURL, &src.FeedURL, &pendingFeed, &src.Status,
		&description, &src.ConsecutiveFailures, &lastSuccess, &lastChecked, &lastFailReason,
		&discoveredFrom, &src.CreatedAt, &etag, &lastModified, &iconURL, &archivedAt); err != nil {
		return nil, err
	}
	src.PendingFeedURL = pendingFeed.String
	src.Description = description.String
	src.LastSuccessAt = lastSuccess.Int64
	src.LastCheckedAt = lastChecked.Int64
	src.LastFailureReason = lastFailReason.String
	src.DiscoveredFrom = discoveredFrom.String
	src.ETag = etag.String
	src.LastModified = lastModified.String
	src.IconURL = iconURL.String
	src.ArchivedAt = archivedAt.Int64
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
WHERE status = 'normal' AND archived_at IS NULL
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

// Save 保存源（全字段 upsert；created_at / icon_url 不回写）。
// **origin（收录来源，迁移 0012）刻意不在 sourceCols 里**：INSERT 不写该列 →
// 走默认 'curated'（CLI add-source 属系统订阅）；ON CONFLICT 也不更新该列 →
// 抓取 / 健康状态机回存不会把 submitted 的博客改回 curated。
// 不要为了「补齐列」把 origin 加进 sourceCols 或 DO UPDATE 列表。
// icon_url 只由 SaveIcon 写入，避免状态机回存 Source 时把已解析图标覆盖为空。
// 首次插入时在同一事务内分配公开编号 no（迁移 0009）；已存在的行不重新取号，
// 抓取 / 健康检查回存不会消耗编号。
func (r *Repository) Save(ctx context.Context, s *model.Source) error {
	tx, err := r.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin save source %s: %w", s.ID, err)
	}
	defer tx.Rollback() //nolint:errcheck // 提交后 Rollback 是 no-op

	var existing int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM blogs WHERE id = ?`, s.ID).Scan(&existing); err != nil {
		return fmt.Errorf("check source %s: %w", s.ID, err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO blogs (`+sourceCols+`)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT (id) DO UPDATE SET
	name = excluded.name, site_url = excluded.site_url, feed_url = excluded.feed_url,
	pending_feed_url = excluded.pending_feed_url, status = excluded.status,
	description = excluded.description, consecutive_failures = excluded.consecutive_failures,
	last_success_at = excluded.last_success_at, last_checked_at = excluded.last_checked_at,
	last_failure_reason = excluded.last_failure_reason, discovered_from = excluded.discovered_from,
	etag = excluded.etag, last_modified = excluded.last_modified`,
		s.ID, s.Name, s.SiteURL, s.FeedURL, nullIfEmpty(s.PendingFeedURL), s.Status,
		nullIfEmpty(s.Description), s.ConsecutiveFailures, nullIfZero(s.LastSuccessAt),
		nullIfZero(s.LastCheckedAt), nullIfEmpty(s.LastFailureReason), nullIfEmpty(s.DiscoveredFrom),
		s.CreatedAt, nullIfEmpty(s.ETag), nullIfEmpty(s.LastModified), nullIfEmpty(s.IconURL),
		nil); err != nil {
		return fmt.Errorf("save source %s: %w", s.ID, err)
	}
	if existing == 0 {
		no, err := nextBlogNo(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE blogs SET no = ? WHERE id = ?`, no, s.ID); err != nil {
			return fmt.Errorf("assign blog no for %s: %w", s.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit save source %s: %w", s.ID, err)
	}
	return nil
}

// SaveIcon 持久化站点图标（迁移 0004）。短 UPDATE 不碰其他列，
// 避免与抓取 / 健康状态机并发写互相覆盖。
func (r *Repository) SaveIcon(ctx context.Context, id model.SourceID, iconURL string) error {
	_, err := r.db.Write().ExecContext(ctx, `
UPDATE blogs SET icon_url = ? WHERE id = ?`, nullIfEmpty(iconURL), id)
	if err != nil {
		return fmt.Errorf("save icon for %s: %w", id, err)
	}
	return nil
}

// SaveValidators 持久化条件请求验证器（T-2.9 剩余 / 迁移 0003）。
// 200 后回填本轮 ETag / Last-Modified；304 时 rss.Client 沿用上一轮传入值，
// 因此同样安全。空串写 NULL（与「无验证器」语义一致）；短 UPDATE 不碰其他列，
// 避免与 feed 自改 / 状态机并发写互相覆盖（F-07 E-07-08）。
func (r *Repository) SaveValidators(ctx context.Context, id model.SourceID, etag, lastModified string) error {
	_, err := r.db.Write().ExecContext(ctx, `
UPDATE blogs SET etag = ?, last_modified = ? WHERE id = ?`,
		nullIfEmpty(etag), nullIfEmpty(lastModified), id)
	if err != nil {
		return fmt.Errorf("save validators for %s: %w", id, err)
	}
	return nil
}

// MarkFailure 记一次失败：计数 +1、记录原因与检查时间。
// 达阈值转 abnormal / 成功清零由 core/usecase/health 的状态机决定
// （T-2.12，经 crawlround.WithHealth 挂载）；此处只落数据。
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

// IDByFeedURL 按规范化 feed_url 查重（C-05：唯一索引的读侧）。
// 返回已收录博客的 id；found=false 表示未收录。admin 加源用（T-5.5）。
func (r *Repository) IDByFeedURL(ctx context.Context, feedURL string) (string, bool, error) {
	var id string
	err := r.db.Read().QueryRowContext(ctx,
		`SELECT id FROM blogs WHERE feed_url = ?`, feedURL).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("lookup by feed_url: %w", err)
	}
	return id, true, nil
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

	// 审核开关在同一事务内读取：本批文章统一按读取瞬间的开关落状态，
	// 避免同一批数据因后台切换而一半待审一半直出。
	reviewStatus := reviewStatusApproved
	var reviewFlag string
	if err := tx.QueryRowContext(ctx,
		`SELECT value FROM settings WHERE key = ?`, settingArticleReviewEnabled).Scan(&reviewFlag); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("read article review setting: %w", err)
		}
	}
	if reviewFlag == "1" {
		reviewStatus = reviewStatusPending
	}

	var inserted []model.ArticleID
	for _, a := range items {
		id := model.ArticleID(idgen.New())
		res, err := tx.ExecContext(ctx, `
INSERT INTO articles (id, blog_id, guid, url, normalized_url, title, author, published_at, summary, first_seen_at, review_status)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT DO NOTHING`,
			id, a.BlogID, nullIfEmpty(a.GUID), a.URL, a.NormalizedURL, a.Title,
			nullIfEmpty(a.Author), a.PublishedAt, nullIfEmpty(a.Summary), now, reviewStatus)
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

// feedDayOffset 是 SQL 侧把 published_at（epoch 秒）换算成「自然日」的时区偏移。
// 必须与展示层 time.Unix(...).In(cst) 的口径一致：本站统一北京时间，中国无夏令时，
// 故用固定 +8 小时；将来若站点换时区，这里与 inbound/http 的 cst 要一起改。
const feedDayOffset = "+8 hours"

// articleColsBare 是 CTE 外层的列名（不带表别名，顺序与 articleCols 一致，
// scanArticles 按位置读取，不能调换）。
const articleColsBare = `id, blog_id, guid, url, normalized_url, title, author,
	published_at, summary, first_seen_at`

// Feed 返回信息流一页：只含正常源（F-1.6）、发布时间倒序、近 30 天窗口
// （F-1.1 / FEED_WINDOW_DAYS，T-3.1 落地）、复合 cursor 翻页（X-01 §1）。
//
// 同一博客同一自然日最多出 feedMaxPerBlogPerDay 篇（F-01 §4 分组规则）：
// 用窗口函数在「博客 + 自然日」分区内按发布时间排名，只保留前 N。排名放在
// cursor 过滤**之前**，所以限制是全局的（第 N+1 篇翻页也取不到），而不是每页
// 各算一次——否则翻一页就能绕开限制。按天分组（day_group）仍是展示层投影。
func (r *Repository) Feed(ctx context.Context, q port.FeedQuery) ([]*model.Article, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = defaultFeedLimit
	}
	if limit > maxFeedLimit {
		limit = maxFeedLimit
	}
	// ≤0 = 不限制：给一个足够大的上界，保持同一条 SQL 形态（不维护两份查询）。
	perDay := r.feedMaxPerBlogPerDay
	if perDay <= 0 {
		perDay = int(^uint(0) >> 1)
	}

	sqlBuf := `WITH ranked AS (
	SELECT ` + articleCols + `,
	       ROW_NUMBER() OVER (
	           PARTITION BY a.blog_id, date(a.published_at, 'unixepoch', '` + feedDayOffset + `')
	           ORDER BY a.published_at DESC, a.id DESC
	       ) AS rn
	FROM articles a
	JOIN blogs b ON b.id = a.blog_id
	WHERE b.status = 'normal' AND b.archived_at IS NULL
		AND a.review_status = 'approved'`
	args := make([]any, 0, 6)
	if r.feedWindowDays > 0 {
		since := r.clock.Now().Add(-time.Duration(r.feedWindowDays) * 24 * time.Hour).Unix()
		sqlBuf += ` AND a.published_at >= ?`
		args = append(args, since)
	}
	if q.Tag != "" {
		sqlBuf += ` AND a.id IN (SELECT article_id FROM article_tags WHERE tag = ?)`
		args = append(args, q.Tag)
	}
	sqlBuf += `
)
SELECT ` + articleColsBare + `
FROM ranked
WHERE rn <= ?`
	args = append(args, perDay)
	if at, id, ok := port.DecodeCursor(q.Cursor); ok {
		sqlBuf += ` AND (published_at < ? OR (published_at = ? AND id < ?))`
		args = append(args, at, at, id)
	}
	sqlBuf += ` ORDER BY published_at DESC, id DESC LIMIT ?`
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

// maxSearchResults 是搜索结果上限（X-01 §3：200 条，超出置 total_capped）。
const maxSearchResults = 200

// likeEscape 是 LIKE 通配符转义用的声明字符（SQL 内写作 ESCAPE '\'）。
const likeEscape = `\`

// escapeLike 把用户输入按字面量处理：转义 %、_ 与转义符本身（F-02 E-02-03）。
func escapeLike(s string) string {
	return strings.NewReplacer(likeEscape, likeEscape+likeEscape, "%", likeEscape+"%", "_", likeEscape+"_").Replace(s)
}

// searchWhere 组装搜索的公共 WHERE（正常源 + 近 1 年 + 可选标题/tag 条件）。
// 前导通配符 LIKE 用不上索引（选型 2.7），P95 靠时间范围裁剪 + 上限 + 限流。
func (r *Repository) searchWhere(q port.SearchQuery) (string, []any) {
	where := `
FROM articles a
JOIN blogs b ON b.id = a.blog_id
WHERE b.status = 'normal' AND b.archived_at IS NULL
	AND a.review_status = 'approved'`
	args := make([]any, 0, 4)
	if r.searchSinceDays > 0 {
		since := r.clock.Now().Add(-time.Duration(r.searchSinceDays) * 24 * time.Hour).Unix()
		where += ` AND a.published_at >= ?`
		args = append(args, since)
	}
	if q.Q != "" {
		where += ` AND a.title LIKE ? ESCAPE '\'`
		args = append(args, "%"+escapeLike(q.Q)+"%")
	}
	if q.Tag != "" {
		where += ` AND a.id IN (SELECT article_id FROM article_tags WHERE tag = ?)`
		args = append(args, q.Tag)
	}
	return where, args
}

// Search 返回搜索结果一页（T-3.3）：标题子串 + tag 精确、时间倒序、复合 cursor。
func (r *Repository) Search(ctx context.Context, q port.SearchQuery) ([]*model.Article, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = defaultFeedLimit
	}
	if limit > maxFeedLimit {
		limit = maxFeedLimit
	}
	where, args := r.searchWhere(q)
	if at, id, ok := port.DecodeCursor(q.Cursor); ok {
		where += ` AND (a.published_at < ? OR (a.published_at = ? AND a.id < ?))`
		args = append(args, at, at, id)
	}
	sqlBuf := `SELECT ` + articleCols + where + ` ORDER BY a.published_at DESC, a.id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := r.db.Read().QueryContext(ctx, sqlBuf, args...)
	if err != nil {
		return nil, fmt.Errorf("query search: %w", err)
	}
	defer rows.Close()
	articles, err := scanArticles(rows)
	if err != nil {
		return nil, err
	}
	return attachTags(ctx, r, articles)
}

// SearchResultCapped 报告该查询是否触及结果上限（F-02 §6：total_capped，
// 不返回精确总数，避免 COUNT 全表扫描；探测本身受 201 行上限约束）。
// sqlite.Repository 同时满足 search 用例的 Store 接口（结构性实现）。
func (r *Repository) SearchResultCapped(ctx context.Context, q port.SearchQuery) (bool, error) {
	where, args := r.searchWhere(q)
	rows, err := r.db.Read().QueryContext(ctx,
		`SELECT 1 `+where+` LIMIT ?`, append(args, maxSearchResults+1)...)
	if err != nil {
		return false, fmt.Errorf("query search cap: %w", err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return n > maxSearchResults, nil
}

func scanArticles(rows *sql.Rows) ([]*model.Article, error) {
	var out []*model.Article
	for rows.Next() {
		var (
			a       model.Article
			guid    sql.NullString
			author  sql.NullString
			summary sql.NullString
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
