package sqlite

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blogroam/core/model"
	"blogroam/core/port"
)

// 仓库级集成测试：真实 SQLite（modernc 纯 Go），临时目录，不依赖外部进程。
// 迁移目录指向仓库 migrations/（测试从包目录出发相对定位）。

type testClock struct{ t time.Time }

func (c testClock) Now() time.Time { return c.t }

var clk = testClock{t: time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)}

func openTestDB(t *testing.T) (*DB, *Repository) {
	t.Helper()
	dir := filepath.Join("..", "..", "..", "migrations")
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.MigrateUp(context.Background(), dir); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	return db, NewRepository(db, clk)
}

// queryPlanDetail 返回 EXPLAIN QUERY PLAN 的 detail 串（判定计划是否走索引用）。
func queryPlanDetail(t *testing.T, db *DB, q string) string {
	t.Helper()
	rows, err := db.Read().Query("EXPLAIN QUERY PLAN " + q)
	if err != nil {
		t.Fatalf("explain %q: %v", q, err)
	}
	defer rows.Close()
	var out string
	for rows.Next() {
		var id, parent int
		var detail, notUsed string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		out += detail + "\n"
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("plan rows: %v", err)
	}
	return out
}

// 热路径索引必须被目标查询实际选中——只断言 sqlite_master 里有名字
// 证明不了 planner 会用，所以这里直接跑 EXPLAIN QUERY PLAN 验真实计划。
// v0.3 后 magic_links / notifications 表已删（迁移 0022），改为验证存活表的索引
// （claims / submissions / email_tokens）。谓词与 ORDER BY 抄自各 Store 的 SQL。
func TestMigrate0017HotPathIndexesUsed(t *testing.T) {
	db, _ := openTestDB(t)
	ctx := context.Background()
	base := clk.t.Unix()

	// 每个谓词播 60 行、其中 40 行属于被查键，让 planner 有区分度。
	for i := range 60 {
		email, at := "other@example.com", base-int64(i)
		if i < 40 {
			email = "a@example.com"
		}
		blogID := fmt.Sprintf("b%d", i)
		if _, err := db.Write().ExecContext(ctx, `
INSERT INTO blogs (id, name, site_url, feed_url, status, created_at)
VALUES (?, ?, ?, ?, 'normal', ?)`,
			blogID, "n-"+blogID, "https://"+blogID+".invalid/",
			"https://"+blogID+".invalid/feed.xml", at); err != nil {
			t.Fatalf("seed blog %s: %v", blogID, err)
		}
		if _, err := db.Write().ExecContext(ctx, `
INSERT INTO claims (id, blog_id, owner_email, method, challenge, status, verified_at, created_at)
VALUES (?, ?, ?, 'meta_tag', ?, 'claimed', ?, ?)`,
			fmt.Sprintf("c%d", i), blogID, email, fmt.Sprintf("ch-%d", i), at, at); err != nil {
			t.Fatalf("seed claims %d: %v", i, err)
		}
		if _, err := db.Write().ExecContext(ctx, `
INSERT INTO submissions (id, owner_email, blog_name, site_url, feed_url, status, created_at)
VALUES (?, ?, '名', ?, ?, 'approved', ?)`,
			fmt.Sprintf("s%d", i), email,
			fmt.Sprintf("https://s%d.invalid/", i), fmt.Sprintf("https://s%d.invalid/feed", i), at); err != nil {
			t.Fatalf("seed submissions %d: %v", i, err)
		}
		if _, err := db.Write().ExecContext(ctx, `
INSERT INTO email_tokens (id, token_hash, email, purpose, created_at, expires_at)
VALUES (?, ?, ?, 'edit_blog', ?, ?)`,
			fmt.Sprintf("e%d", i), fmt.Sprintf("eh%d", i), email, at, at+900); err != nil {
			t.Fatalf("seed email_tokens %d: %v", i, err)
		}
	}

	cases := []struct {
		name, index, query string
	}{
		{"email_tokens 按邮箱+用途", "idx_email_tokens_email",
			`SELECT token_hash, purpose, created_at FROM email_tokens WHERE email = 'a@example.com' AND purpose = 'edit_blog'`},
		{"claims 我的认领", "idx_claims_owner_email",
			`SELECT c.id, c.blog_id FROM claims c JOIN blogs b ON b.id = c.blog_id
WHERE c.owner_email = 'a@example.com' AND c.status = 'claimed'
ORDER BY c.created_at DESC, c.id DESC LIMIT 30`},
		{"submissions 我的申请", "idx_submissions_owner_time",
			`SELECT id FROM submissions WHERE owner_email = 'a@example.com'
ORDER BY created_at DESC, id DESC LIMIT 30`},
	}
	for _, tc := range cases {
		plan := queryPlanDetail(t, db, tc.query)
		if !strings.Contains(plan, tc.index) {
			t.Errorf("%s: 计划未用 %s\n%s", tc.name, tc.index, plan)
		}
		if strings.Contains(plan, "SCAN email_tokens") || strings.Contains(plan, "SCAN claims") ||
			strings.Contains(plan, "SCAN submissions") {
			t.Errorf("%s: 仍在扫全表\n%s", tc.name, plan)
		}
	}
}

func mustSource(id model.SourceID, status model.BlogStatus) *model.Source {
	return &model.Source{
		ID: id, Name: "n-" + string(id), SiteURL: "https://" + string(id) + ".invalid/",
		FeedURL: "https://" + string(id) + ".invalid/feed.xml",
		Status:  status, CreatedAt: clk.t.Unix(),
	}
}

func mustArticle(blog model.BlogID, guid, url string, published int64, tags ...model.Tag) *model.Article {
	return &model.Article{
		BlogID: blog, GUID: guid, URL: url, NormalizedURL: url,
		Title: "t-" + url, Author: "a", PublishedAt: published,
		Tags: tags,
	}
}

// ---- 连接层（T-1.4 完成条件：per-connection PRAGMA 在新连接上仍生效）----

func TestPragmasEffectiveOnNewConnections(t *testing.T) {
	db, _ := openTestDB(t)
	// busy_timeout：写池单连接，读值确定
	var busy int
	if err := db.Write().QueryRow("PRAGMA busy_timeout").Scan(&busy); err != nil {
		t.Fatalf("read busy_timeout: %v", err)
	}
	if busy != 5000 {
		t.Fatalf("busy_timeout = %d, want 5000", busy)
	}
	// journal_mode 是库级属性，任意连接可读
	var journal string
	if err := db.Read().QueryRow("PRAGMA journal_mode").Scan(&journal); err != nil {
		t.Fatalf("read journal_mode: %v", err)
	}
	if journal != "wal" {
		t.Fatalf("journal_mode = %q, want wal", journal)
	}
	// foreign_keys：用违反外键的写证明其生效（走写池）
	_, err := db.Write().Exec(
		"INSERT INTO articles (id, blog_id, url, normalized_url, title, published_at, first_seen_at) VALUES ('x', 'no-such-blog', 'https://u', 'https://u', 't', 0, 0)")
	if err == nil {
		t.Fatal("FK violation accepted — foreign_keys pragma not effective")
	}
}

func TestReadPoolSpansMultipleConnections(t *testing.T) {
	// 并发查询逼出 >1 条读连接（MaxOpenConns=4），PRAGMA 依旧每连接生效
	db, _ := openTestDB(t)
	errCh := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() {
			var one int
			errCh <- db.Read().QueryRow("SELECT 1").Scan(&one)
		}()
	}
	for i := 0; i < 8; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("concurrent read: %v", err)
		}
	}
}

// ---- 迁移器（T-1.5：可重复执行、可回滚）----

func TestMigrateUpIdempotent(t *testing.T) {
	db, _ := openTestDB(t)
	dir := filepath.Join("..", "..", "..", "migrations")
	ran, err := db.MigrateUp(context.Background(), dir)
	if err != nil {
		t.Fatalf("second migrate up: %v", err)
	}
	if len(ran) != 0 {
		t.Fatalf("second run applied %v, want none", ran)
	}
}

func TestMigrateDownAndUpAgain(t *testing.T) {
	db, _ := openTestDB(t)
	dir := filepath.Join("..", "..", "..", "migrations")
	ctx := context.Background()

	ran, err := db.MigrateDown(ctx, dir, 0)
	if err != nil {
		t.Fatalf("migrate down: %v", err)
	}
	// 全量回滚应包含 [22 21 20 ... 1]（v0.3 新增 0022）。
	want := make([]int, 22)
	for i := range want {
		want[i] = 22 - i
	}
	if len(ran) != len(want) {
		t.Fatalf("down rolled back %d 个, want %d: %v", len(ran), len(want), ran)
	}
	for i := range want {
		if ran[i] != want[i] {
			t.Fatalf("down rolled back %v, want %v", ran, want)
		}
	}
	var n int
	_ = db.Read().QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name='articles'").Scan(&n)
	if n != 0 {
		t.Fatal("articles table still exists after full rollback")
	}

	if _, err := db.MigrateUp(ctx, dir); err != nil {
		t.Fatalf("migrate up again: %v", err)
	}
	// 种子源在 up 后存在（0002）
	var blogs int
	if err := db.Read().QueryRow("SELECT count(*) FROM blogs").Scan(&blogs); err != nil {
		t.Fatalf("count blogs: %v", err)
	}
	if blogs != 2 {
		t.Fatalf("seeded blogs = %d, want 2", blogs)
	}
}

func TestMigration0016MergesBlogTypeIntoTags(t *testing.T) {
	db, _ := openTestDB(t)
	ctx := context.Background()
	dir := filepath.Join("..", "..", "..", "migrations")

	// 回到 0015（0022 去账号、0021 邮件申请、0020 反馈类型、0019 审核、0018 归属、
	// 0017 索引与 0016 合并一并回滚），准备包含旧主类型的真实存量数据。
	rolled, err := db.MigrateDown(ctx, dir, 15)
	if err != nil || len(rolled) != 7 || rolled[0] != 22 || rolled[1] != 21 || rolled[2] != 20 ||
		rolled[3] != 19 || rolled[4] != 18 || rolled[5] != 17 || rolled[6] != 16 {
		t.Fatalf("down 0022..0016 = %v / %v", rolled, err)
	}
	seedUser(t, db, "u1")
	blogCases := []struct {
		id, typ, tags, want string
	}{
		{"m1", "技术随笔", "Go,前端", "技术随笔,Go,前端"},
		{"m2", "", "Go", "Go"},
		{"m3", "生活记录", "", "生活记录"},
		{"m4", "Go", "前端,Go,后端", "前端,Go,后端"},
		{"m5", "Go", "GoLang,前端", "Go,GoLang,前端"},
		{"m6", "", "", ""},
	}
	for _, tc := range blogCases {
		if _, err := db.Write().Exec(`INSERT INTO blogs
			(id, name, site_url, feed_url, status, blog_type, blog_tags, created_at)
			VALUES (?, ?, ?, ?, 'normal', ?, ?, 1)`,
			tc.id, tc.id, "https://"+tc.id+".invalid/", "https://"+tc.id+".invalid/feed", tc.typ, tc.tags); err != nil {
			t.Fatalf("seed blog %s: %v", tc.id, err)
		}
	}
	// 回滚到 0015 时 submissions 仍是 user_id（0022 已回滚），需先补 users 行满足 FK。
	if _, err := db.Write().Exec(`INSERT INTO users (id, email, display_name, role, status, created_at)
		VALUES ('u1', 'u1@example.com', 'U1', 'blogger', 'active', 1)`); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := db.Write().Exec(`INSERT INTO submissions
		(id, user_id, blog_name, site_url, feed_url, blog_type, blog_tags, status, created_at)
		VALUES ('ms1', 'u1', '申请', 'https://sub.invalid/', 'https://sub.invalid/feed',
		'技术随笔', 'Go,前端', 'approved', 1)`); err != nil {
		t.Fatalf("seed submission: %v", err)
	}
	// 同名的文章派生标签必须原样保留，证明两套数据没有混写。
	if _, err := db.Write().Exec(`INSERT INTO articles
		(id, blog_id, url, normalized_url, title, published_at, first_seen_at)
		VALUES ('ma1', 'm1', 'https://m1.invalid/a', 'https://m1.invalid/a', '文章', 1, 1)`); err != nil {
		t.Fatalf("seed article: %v", err)
	}
	if _, err := db.Write().Exec(`INSERT INTO tags (tag) VALUES ('文章原标签')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`INSERT INTO article_tags (article_id, tag) VALUES ('ma1', '文章原标签')`); err != nil {
		t.Fatal(err)
	}

	applied, err := db.MigrateUp(ctx, dir)
	if err != nil || len(applied) != 7 || applied[0] != 16 || applied[1] != 17 || applied[2] != 18 ||
		applied[3] != 19 || applied[4] != 20 || applied[5] != 21 || applied[6] != 22 {
		t.Fatalf("up 0016..0022 = %v / %v", applied, err)
	}
	assertBlogTags := func(checkSubmission bool) {
		t.Helper()
		for _, tc := range blogCases {
			var got string
			if err := db.Read().QueryRow(`SELECT blog_tags FROM blogs WHERE id = ?`, tc.id).Scan(&got); err != nil {
				t.Fatalf("read blog %s: %v", tc.id, err)
			}
			if got != tc.want {
				t.Fatalf("blog %s tags = %q, want %q", tc.id, got, tc.want)
			}
		}
		if !checkSubmission {
			return
		}
		var submissionTags string
		if err := db.Read().QueryRow(`SELECT blog_tags FROM submissions WHERE id = 'ms1'`).Scan(&submissionTags); err != nil {
			t.Fatal(err)
		}
		if submissionTags != "技术随笔,Go,前端" {
			t.Fatalf("submission tags = %q", submissionTags)
		}
		if n := countRows(t, db, `SELECT count(*) FROM article_tags WHERE article_id='ma1' AND tag='文章原标签'`); n != 1 {
			t.Fatalf("文章派生标签变化，count = %d", n)
		}
	}
	assertBlogTags(true)
	if hasColumn(t, db, "blog_type") {
		t.Fatal("0016 后 blogs.blog_type 仍存在")
	}

	// down 只恢复空类型列；再次 up 不得重复追加已合并标签。
	if _, err := db.MigrateDown(ctx, dir, 15); err != nil {
		t.Fatalf("down 0016 again: %v", err)
	}
	var restoredType, restoredTags string
	if err := db.Read().QueryRow(`SELECT blog_type, blog_tags FROM blogs WHERE id='m1'`).Scan(&restoredType, &restoredTags); err != nil {
		t.Fatal(err)
	}
	if restoredType != "" || restoredTags != "技术随笔,Go,前端" {
		t.Fatalf("down 恢复 = %q / %q", restoredType, restoredTags)
	}
	if _, err := db.MigrateUp(ctx, dir); err != nil {
		t.Fatalf("up 0016 again: %v", err)
	}
	// 0022 不可逆：down/up 后 submissions 数据丢失，只校验 blogs 标签。
	assertBlogTags(false)
	var version int
	if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != 22 {
		t.Fatalf("最终迁移版本 = %d / %v, want 22", version, err)
	}
}

// ---- repository：入库幂等（C-06）----

func TestUpsertBatchIdempotent(t *testing.T) {
	_, repo := openTestDB(t)
	ctx := context.Background()
	src := mustSource("s1", model.BlogStatusNormal)
	if err := repo.Save(ctx, src); err != nil {
		t.Fatalf("save source: %v", err)
	}

	items := []*model.Article{
		mustArticle("s1", "g1", "https://a/1", 100, model.Tag("Go"), model.Tag("RSS")),
		mustArticle("s1", "", "https://a/2", 200),
	}
	first, err := repo.UpsertBatch(ctx, items)
	if err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	if len(first) != 2 {
		t.Fatalf("first upsert inserted %d, want 2", len(first))
	}

	// 重跑同批：GUID / URL 全撞，零新增（需求 4.4：一轮重跑不产生重复）
	second, err := repo.UpsertBatch(ctx, []*model.Article{
		mustArticle("s1", "g1", "https://a/1", 100, model.Tag("Go")),
		mustArticle("s1", "", "https://a/2", 200),
	})
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if len(second) != 0 {
		t.Fatalf("second upsert inserted %d, want 0", len(second))
	}

	var total int
	if err := repo.db.Read().QueryRow("SELECT count(*) FROM articles").Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("articles total = %d, want 2", total)
	}
}

func TestUpsertBatchNullGUIDNoConflict(t *testing.T) {
	// 空 GUID 落 NULL：多条无 GUID 文章不能因空串撞唯一索引（C-06）
	_, repo := openTestDB(t)
	ctx := context.Background()
	src := mustSource("s1", model.BlogStatusNormal)
	_ = repo.Save(ctx, src)
	_ = repo.Save(ctx, mustSource("s2", model.BlogStatusNormal))

	if _, err := repo.UpsertBatch(ctx, []*model.Article{
		mustArticle("s1", "", "https://a/1", 1),
		mustArticle("s2", "", "https://a/2", 1),
	}); err != nil {
		t.Fatalf("two NULL-guid articles: %v", err)
	}
}

// ---- repository：Feed 查询 ----

func TestFeedNormalOnlyDescAndCursor(t *testing.T) {
	_, repo := openTestDB(t)
	ctx := context.Background()
	_ = repo.Save(ctx, mustSource("s1", model.BlogStatusNormal))
	_ = repo.Save(ctx, mustSource("s2", model.BlogStatusAbnormal)) // 异常源不入信息流（F-1.6）
	_ = repo.Save(ctx, mustSource("s3", model.BlogStatusNormal))

	// T-3.1 落地后信息流带 30 天窗口（F-1.1）：时间戳改为相对 clk 的近期值。
	base := clk.t.Unix()
	ins, err := repo.UpsertBatch(ctx, []*model.Article{
		mustArticle("s1", "g1", "https://a/1", base-100, model.Tag("Go")),
		mustArticle("s1", "g2", "https://a/2", base-200),
		mustArticle("s3", "g3", "https://a/3", base-200),        // 与 a/2 同秒：复合 cursor 防重漏
		mustArticle("s2", "g4", "https://a/4", base-300),        // abnormal 源
		mustArticle("s1", "g5", "https://a/5", base-45*24*3600), // 窗口外：不入信息流（F-1.1）
	})
	if err != nil || len(ins) != 5 {
		t.Fatalf("seed articles: %v (inserted %d)", err, len(ins))
	}

	// 第一页 2 条：时间倒序、同秒按 id 倒序，不含 s2 与窗口外文章
	p1, err := repo.Feed(ctx, port.FeedQuery{Limit: 2})
	if err != nil {
		t.Fatalf("feed page1: %v", err)
	}
	if len(p1) != 2 {
		t.Fatalf("page1 len = %d, want 2", len(p1))
	}
	if p1[0].PublishedAt != base-100 || p1[0].BlogID != "s1" {
		t.Fatalf("page1[0] = %+v, want published=%d blog=s1", p1[0], base-100)
	}
	if p1[1].PublishedAt != base-200 {
		t.Fatalf("page1[1].PublishedAt = %d, want %d", p1[1].PublishedAt, base-200)
	}
	if p1[0].Tags == nil || p1[0].Tags[0] != model.Tag("Go") {
		t.Fatalf("tags not attached: %v", p1[0].Tags)
	}

	// 复合 cursor 翻页：与 a/2 同秒的 a/3 必须在第二页出现，且无重复
	//（同秒内按 id 倒序，id 为随机 ULID——第二页内容在 a/2 / a/3 之间不定，
	// 但必须是「另一条」且仍在同秒，这正是复合 cursor 防重漏的行为）
	cursor := port.EncodeCursor(p1[1].PublishedAt, string(p1[1].ID))
	p2, err := repo.Feed(ctx, port.FeedQuery{Limit: 2, Cursor: cursor})
	if err != nil {
		t.Fatalf("feed page2: %v", err)
	}
	if len(p2) != 1 || p2[0].PublishedAt != base-200 {
		t.Fatalf("page2 = %d 条（published=%d），want 1 条（published=%d）", len(p2), p2[len(p2)-1].PublishedAt, base-200)
	}
	if p2[0].ID == p1[1].ID {
		t.Fatal("cursor returned duplicate of page1's last item")
	}
	if p2[0].URL != "https://a/2" && p2[0].URL != "https://a/3" {
		t.Fatalf("page2 item url = %s, want a/2 or a/3", p2[0].URL)
	}

	// tag 精确筛选（原样、不归一）
	withTag, err := repo.Feed(ctx, port.FeedQuery{Tag: "Go"})
	if err != nil {
		t.Fatalf("feed with tag: %v", err)
	}
	if len(withTag) != 1 || withTag[0].URL != "https://a/1" {
		t.Fatalf("tag filter result = %v", withTag)
	}

	// 非法 cursor：回落第一页（E-01-02 语义）
	pFallback, err := repo.Feed(ctx, port.FeedQuery{Cursor: "!!!", Limit: 1})
	if err != nil || len(pFallback) != 1 || pFallback[0].PublishedAt != base-100 {
		t.Fatalf("invalid cursor should fall back to page 1: %v / %v", pFallback, err)
	}
}

// F-01 §4 分组规则：同一博客同一自然日最多上首页 3 篇（FEED_MAX_PER_BLOG_PER_DAY）。
// 限制是全局的：第 4 篇起翻页也取不到；不同自然日、不同博客各自独立计数。
func TestFeedMaxPerBlogPerDay(t *testing.T) {
	db, repo := openTestDB(t)
	ctx := context.Background()
	_ = repo.Save(ctx, mustSource("s1", model.BlogStatusNormal))
	_ = repo.Save(ctx, mustSource("s2", model.BlogStatusNormal))

	const day = int64(24 * 3600)
	base := clk.t.Unix() // 2026-11-13 12:00 UTC = 当天 20:00 CST
	_, err := repo.UpsertBatch(ctx, []*model.Article{
		// s1：当天 5 篇（应只出最新 3 篇）
		mustArticle("s1", "g1", "https://a/1", base-100),
		mustArticle("s1", "g2", "https://a/2", base-200),
		mustArticle("s1", "g3", "https://a/3", base-300),
		mustArticle("s1", "g4", "https://a/4", base-400),
		mustArticle("s1", "g5", "https://a/5", base-500),
		// s1：前一天 2 篇（不占当天配额）
		mustArticle("s1", "g6", "https://a/6", base-day-100),
		mustArticle("s1", "g7", "https://a/7", base-day-200),
		// s2：当天 1 篇（其他博客不受影响）
		mustArticle("s2", "g8", "https://b/1", base-150),
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	cst := time.FixedZone("CST", 8*3600)
	dayOf := func(ts int64) string { return time.Unix(ts, 0).In(cst).Format("2006-01-02") }

	// 一次取全：s2×1 + s1 当天×3 + s1 前一天×2 = 6 条
	all, err := repo.Feed(ctx, port.FeedQuery{Limit: 100})
	if err != nil {
		t.Fatalf("feed: %v", err)
	}
	if len(all) != 6 {
		t.Fatalf("feed len = %d, want 6（s1 当天被压到 3 篇）", len(all))
	}

	perDay := map[string]int{}
	for _, a := range all {
		perDay[string(a.BlogID)+"/"+dayOf(a.PublishedAt)]++
	}
	if got := perDay["s1/"+dayOf(base)]; got != 3 {
		t.Fatalf("s1 当天篇数 = %d, want 3", got)
	}
	if got := perDay["s1/"+dayOf(base-day)]; got != 2 {
		t.Fatalf("s1 前一天篇数 = %d, want 2（跨天应重新计数）", got)
	}
	if got := perDay["s2/"+dayOf(base)]; got != 1 {
		t.Fatalf("s2 当天篇数 = %d, want 1（其他博客不受影响）", got)
	}

	// 被压掉的是当天最旧的两篇
	for _, a := range all {
		if a.URL == "https://a/4" || a.URL == "https://a/5" {
			t.Fatalf("第 4/5 篇不应出现，却返回了 %s", a.URL)
		}
	}

	// 全局性：逐页翻完也拿不到第 4 篇（排名在 cursor 之前完成）
	seen := map[string]bool{}
	var cursor string
	for i := 0; i < 10; i++ {
		page, err := repo.Feed(ctx, port.FeedQuery{Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatalf("page %d: %v", i, err)
		}
		if len(page) == 0 {
			break
		}
		for _, a := range page {
			if seen[string(a.ID)] {
				t.Fatalf("cursor 翻页出现重复：%s", a.ID)
			}
			seen[string(a.ID)] = true
			if a.URL == "https://a/4" || a.URL == "https://a/5" {
				t.Fatalf("翻页绕过了每日上限：%s", a.URL)
			}
		}
		cursor = port.EncodeCursor(page[len(page)-1].PublishedAt, string(page[len(page)-1].ID))
	}
	if len(seen) != 6 {
		t.Fatalf("翻页共取到 %d 条, want 6", len(seen))
	}

	// ≤0 表示不限制（仅测试 / 排障）：同一份数据应返回 8 条
	unlimited := NewRepository(db, clk, WithFeedWindowDays(30), WithFeedMaxPerBlogPerDay(0))
	all2, err := unlimited.Feed(ctx, port.FeedQuery{Limit: 100})
	if err != nil {
		t.Fatalf("feed unlimited: %v", err)
	}
	if len(all2) != 8 {
		t.Fatalf("unlimited len = %d, want 8", len(all2))
	}
}

// ---- repository：源健康数据 ----

func TestListDueOrderingAndMarkFailure(t *testing.T) {
	_, repo := openTestDB(t)
	ctx := context.Background()
	_ = repo.Save(ctx, mustSource("s1", model.BlogStatusNormal))
	_ = repo.Save(ctx, mustSource("s2", model.BlogStatusNormal))
	_ = repo.Save(ctx, mustSource("off", model.BlogStatusOffline)) // 下架不抓

	due, err := repo.ListDue(ctx, clk.t, 100)
	if err != nil {
		t.Fatalf("list due: %v", err)
	}
	// 4 = s1 + s2 + 0002 种子的两条（种子源 status=normal 也应抓）；offline 不算 due
	if len(due) != 4 {
		t.Fatalf("due = %d, want 4（含 2 条种子源；offline 不算 due）", len(due))
	}
	for _, s := range due {
		if s.ID == "off" {
			t.Fatal("offline source must not be due")
		}
	}

	if err := repo.MarkFailure(ctx, "s1", errBoom{}); err != nil {
		t.Fatalf("mark failure: %v", err)
	}
	var failReason string
	var count int
	if err := repo.db.Read().QueryRow(
		"SELECT consecutive_failures, last_failure_reason FROM blogs WHERE id='s1'").Scan(&count, &failReason); err != nil {
		t.Fatal(err)
	}
	if count != 1 || failReason != "boom" {
		t.Fatalf("failure record = (%d, %q), want (1, boom)", count, failReason)
	}
}

type errBoom struct{}

func (errBoom) Error() string { return "boom" }
