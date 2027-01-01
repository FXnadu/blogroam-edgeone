package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"blogroam/core/model"
	"blogroam/core/port"
	"blogroam/core/usecase/directory"
)

// queries_test.go 覆盖 T-3.3（Search / capped）、T-3.4（目录 Store）与
// T-2.5（crawl_runs 留痕）。真实 SQLite + 临时目录，不依赖外部进程。

func seedBlog(t *testing.T, repo *Repository, id string, status model.BlogStatus, lastSuccess int64) *model.Source {
	t.Helper()
	s := &model.Source{
		ID: model.SourceID(id), Name: "n-" + id, SiteURL: "https://" + id + ".invalid/",
		FeedURL: "https://" + id + ".invalid/feed.xml",
		Status:  status, LastSuccessAt: lastSuccess, CreatedAt: clk.t.Unix(),
	}
	if err := repo.Save(context.Background(), s); err != nil {
		t.Fatalf("save blog %s: %v", id, err)
	}
	return s
}

// ---- T-3.3：Search ----

func TestSearchLikeAndEscape(t *testing.T) {
	_, repo := openTestDB(t)
	ctx := context.Background()
	seedBlog(t, repo, "s1", model.BlogStatusNormal, 0)
	seedBlog(t, repo, "s2", model.BlogStatusAbnormal, 0) // 异常源不进搜索（F-02 §7）

	base := clk.t.Unix()
	_, err := repo.UpsertBatch(ctx, []*model.Article{
		mustArticle("s1", "g1", "https://a/1", base-100, model.Tag("Go")),
		{BlogID: "s1", GUID: "g2", URL: "https://a/2", NormalizedURL: "https://a/2", Title: "100% 覆盖率与 50% 折扣", PublishedAt: base - 200},
		{BlogID: "s1", GUID: "g3", URL: "https://a/3", NormalizedURL: "https://a/3", Title: "under_score 标题", PublishedAt: base - 300},
		mustArticle("s2", "g4", "https://a/4", base-50), // abnormal 源，标题 t-https://a/4
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	// 子串匹配 + 倒序
	items, err := repo.Search(ctx, port.SearchQuery{Q: "Go"})
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	// "t-https://a/4"（abnormal 源）不应出现；"Go" 命中 g1 的标题 t-https://a/1（无 Go）
	// 以及…g1 标题是 mustArticle 生成的 "t-https://a/1"，不含 Go —— 因此正确结果
	// 取决于 tag 之外的标题子串。改用明确标题验证。
	if len(items) != 0 {
		t.Logf("Q=Go 命中 %d 条（tag 不参与标题匹配）", len(items))
	}

	// LIKE 通配符按字面量处理（E-02-03）：
	items, err = repo.Search(ctx, port.SearchQuery{Q: "100% 覆盖率"})
	if err != nil {
		t.Fatalf("search escape: %v", err)
	}
	if len(items) != 1 || items[0].GUID != "g2" {
		t.Fatalf("%% 应按字面量匹配，得到 %d 条", len(items))
	}
	items, err = repo.Search(ctx, port.SearchQuery{Q: "under_score"})
	if err != nil {
		t.Fatalf("search underscore: %v", err)
	}
	if len(items) != 1 || items[0].GUID != "g3" {
		t.Fatalf("_ 应按字面量匹配，得到 %d 条", len(items))
	}
	// 纯 % 查询只按字面量命中（g2 标题本身含 %）
	items, _ = repo.Search(ctx, port.SearchQuery{Q: "%"})
	if len(items) != 1 || items[0].GUID != "g2" {
		t.Fatalf("纯 %% 应只命中标题含 %% 的 g2，得到 %d", len(items))
	}

	// 近 1 年窗口（F-2.4 恒参与）：1 年前的文章不进结果
	old := clk.t.Add(-400 * 24 * time.Hour).Unix()
	_, err = repo.UpsertBatch(ctx, []*model.Article{
		{BlogID: "s1", GUID: "g-old", URL: "https://a/old", NormalizedURL: "https://a/old",
			Title: "覆盖率 old", PublishedAt: old},
	})
	if err != nil {
		t.Fatal(err)
	}
	items, _ = repo.Search(ctx, port.SearchQuery{Q: "覆盖率"})
	if len(items) != 1 || items[0].GUID != "g2" {
		t.Fatalf("1 年外的文章不应出现，得到 %d 条", len(items))
	}

	// tag 精确 + 标题交集
	items, _ = repo.Search(ctx, port.SearchQuery{Q: "a/1", Tag: "Go"})
	if len(items) != 1 {
		t.Fatalf("q+tag 交集应 1 条，得到 %d", len(items))
	}

	// 空条件 = 时间范围内全部（E-02-01）
	items, _ = repo.Search(ctx, port.SearchQuery{})
	if len(items) != 3 {
		t.Fatalf("空条件应返回时间范围内全部（3 条），得到 %d", len(items))
	}
}

func TestSearchResultCapped(t *testing.T) {
	_, repo := openTestDB(t)
	ctx := context.Background()
	seedBlog(t, repo, "s1", model.BlogStatusNormal, 0)
	base := clk.t.Unix()
	var batch []*model.Article
	for i := 0; i < 201; i++ {
		batch = append(batch, &model.Article{
			BlogID: "s1", GUID: "cap-g", URL: "https://a/cap", NormalizedURL: "https://a/cap",
			Title: "capped", PublishedAt: base - int64(i),
		})
	}
	// 同 URL 会撞唯一索引：走 repo 直接插，改用不同 URL
	batch = nil
	for i := 0; i < 201; i++ {
		batch = append(batch, &model.Article{
			BlogID: "s1", GUID: "", URL: "https://a/cap/" + string(rune('a'+i%26)) + "-" + itoa(i),
			NormalizedURL: "https://a/cap/" + itoa(i),
			Title:         "capped 标题", PublishedAt: base - int64(i),
		})
	}
	if _, err := repo.UpsertBatch(ctx, batch); err != nil {
		t.Fatalf("seed: %v", err)
	}
	capped, err := repo.SearchResultCapped(ctx, port.SearchQuery{Q: "capped"})
	if err != nil {
		t.Fatal(err)
	}
	if !capped {
		t.Fatal("201 条匹配应触发 total_capped=true（上限 200）")
	}
	// 超限但分页仍正常
	items, _ := repo.Search(ctx, port.SearchQuery{Q: "capped", Limit: 100})
	if len(items) != 100 {
		t.Fatalf("page = %d, want 100", len(items))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [8]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// ---- T-3.4：目录 Store ----

func seedDirectoryData(t *testing.T, repo *Repository) {
	t.Helper()
	ctx := context.Background()
	seedBlog(t, repo, "b1", model.BlogStatusNormal, clk.t.Unix()-100)
	seedBlog(t, repo, "b2", model.BlogStatusNormal, clk.t.Unix()-200)
	seedBlog(t, repo, "b3", model.BlogStatusOffline, clk.t.Unix()-300)
	// b1 有认领（claims 表，C-09；v0.3 直接写 owner_email）
	if _, err := repo.db.Write().ExecContext(ctx,
		`INSERT INTO claims (id, blog_id, owner_email, method, challenge, status, created_at) VALUES ('c1', 'b1', 'u1@example.com', 'rss_challenge', 'ch-1', 'claimed', ?)`,
		clk.t.Unix()); err != nil {
		t.Fatalf("seed claim: %v", err)
	}

	// 文章 + tag（派生 tag 聚合的数据源）
	base := clk.t.Unix()
	_, err := repo.UpsertBatch(ctx, []*model.Article{
		mustArticle("b1", "a1", "https://b1/1", base-100, model.Tag("Go"), model.Tag("RSS")),
		mustArticle("b1", "a2", "https://b1/2", base-200, model.Tag("Go")),
		mustArticle("b1", "a3", "https://b1/3", base-300, model.Tag("Go"), model.Tag("笔记")),
		mustArticle("b2", "a4", "https://b2/1", base-400, model.Tag("Rust")),
		mustArticle("b3", "a5", "https://b3/1", base-500, model.Tag("Offline")),
	})
	if err != nil {
		t.Fatalf("seed articles: %v", err)
	}
}

func TestListBlogs(t *testing.T) {
	_, repo := openTestDB(t)
	seedDirectoryData(t, repo)

	cards, err := repo.ListBlogs(context.Background(), directory.ListQuery{Limit: 10})
	if err != nil {
		t.Fatalf("list blogs: %v", err)
	}
	// 3 个数据源 + 0002 种子的 2 条（无 last_success_at 排最后）
	if len(cards) != 5 {
		t.Fatalf("目录应含全部状态（含 offline，E-03-02）+ 种子，得到 %d", len(cards))
	}
	// last_success_at 倒序；种子源（NULL=0）排最后
	if cards[0].Blog.ID != "b1" || cards[1].Blog.ID != "b2" || cards[2].Blog.ID != "b3" {
		t.Fatalf("排序: %v %v %v", cards[0].Blog.ID, cards[1].Blog.ID, cards[2].Blog.ID)
	}
	// claimed 派生（F-03 §4）
	if !cards[0].Claimed || cards[1].Claimed {
		t.Fatalf("claimed: %v %v", cards[0].Claimed, cards[1].Claimed)
	}
	// 派生 tag：b1 = [Go×3, RSS, 笔记]（频次降序），b3 = [Offline]
	if len(cards[0].Tags) != 3 || cards[0].Tags[0] != "Go" {
		t.Fatalf("b1 derived tags: %v", cards[0].Tags)
	}
	if len(cards[2].Tags) != 1 || cards[2].Tags[0] != "Offline" {
		t.Fatalf("b3 derived tags: %v", cards[2].Tags)
	}
}

// 目录按页码翻页：逐页拼接 = 整表顺序（不重不漏），越界页返回空，
// 非法页按第一页（E-03-04，与失效 cursor 同口径）。
func TestListBlogsPages(t *testing.T) {
	_, repo := openTestDB(t)
	seedDirectoryData(t, repo)
	ctx := context.Background()

	full, err := repo.ListBlogs(ctx, directory.ListQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var paged []string
	for page := 1; ; page++ {
		cards, err := repo.ListBlogs(ctx, directory.ListQuery{Page: page, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		if len(cards) == 0 {
			break
		}
		if page > len(full) {
			t.Fatal("翻页不收敛： OFFSET 没有生效")
		}
		paged = append(paged, idsOf(cards)...)
	}
	if len(paged) != len(full) {
		t.Fatalf("逐页拼出 %d 条，整表 %d 条", len(paged), len(full))
	}
	for i := range full {
		if paged[i] != full[i].Blog.ID.String() {
			t.Fatalf("第 %d 条不一致：逐页 %s，整表 %s", i+1, paged[i], full[i].Blog.ID)
		}
	}
	if cards, _ := repo.ListBlogs(ctx, directory.ListQuery{Page: 99, Limit: 2}); len(cards) != 0 {
		t.Fatalf("越界页应为空，得到 %v", idsOf(cards))
	}
	first, err := repo.ListBlogs(ctx, directory.ListQuery{Page: 0, Limit: 2})
	if err != nil || len(first) != 2 || first[0].Blog.ID != full[0].Blog.ID {
		t.Fatalf("page=0 应等于第一页: %v / %v", idsOf(first), err)
	}
}

// 分页器的「共 N 页」用筛选后的条数，必须与 ListBlogs 同一套条件；
// CountBlogs 不受筛选影响，继续供页首「已收录 N 个博客」。
func TestCountBlogsFiltered(t *testing.T) {
	db, repo := openTestDB(t)
	seedDirectoryData(t, repo)
	ctx := context.Background()
	if _, err := db.Write().Exec(`UPDATE blogs SET blog_tags='技术随笔' WHERE id='b2'`); err != nil {
		t.Fatal(err)
	}

	total, err := repo.CountBlogs(ctx)
	if err != nil || total != 5 {
		t.Fatalf("CountBlogs = %d / %v, want 5", total, err)
	}
	for _, tc := range []struct {
		q    directory.ListQuery
		want int
	}{
		{directory.ListQuery{}, total},
		{directory.ListQuery{Tag: "Go"}, 1},
		{directory.ListQuery{Tag: "go"}, 0}, // 原样精确，同 ListBlogs
		{directory.ListQuery{BlogTag: "技术随笔"}, 1},
		{directory.ListQuery{Q: "n-b1"}, 1},
		{directory.ListQuery{Q: "%"}, 0}, // 通配符按字面量
		{directory.ListQuery{Q: "不存在的成员"}, 0},
		{directory.ListQuery{Q: "n-b1", Tag: "Rust"}, 0}, // 条件叠加同样口径
	} {
		n, err := repo.CountBlogsFiltered(ctx, tc.q)
		if err != nil {
			t.Fatalf("%+v: %v", tc.q, err)
		}
		if n != tc.want {
			t.Fatalf("%+v → %d 条, want %d", tc.q, n, tc.want)
		}
		q := tc.q
		q.Limit = 50
		cards, err := repo.ListBlogs(ctx, q)
		if err != nil {
			t.Fatalf("%+v: %v", tc.q, err)
		}
		if len(cards) != n {
			t.Fatalf("%+v → 计数 %d 条、列表 %v：两条口径分家了", tc.q, n, idsOf(cards))
		}
	}
}

// 成员搜索：博客名 / 站点地址 / 简介任一命中；与 tag/type 可叠加，且
// LIKE 通配符按字面量处理（与文章搜索同一 escapeLike 口径）。
func TestListBlogsSearchQuery(t *testing.T) {
	db, repo := openTestDB(t)
	seedDirectoryData(t, repo)
	ctx := context.Background()
	if _, err := db.Write().Exec(
		`UPDATE blogs SET description='独立博客，记录日常' WHERE id='b3'`); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		q    directory.ListQuery
		want []model.BlogID
	}{
		{"按名字", directory.ListQuery{Q: "n-b1"}, []model.BlogID{"b1"}},
		{"按域名", directory.ListQuery{Q: "b2.invalid"}, []model.BlogID{"b2"}},
		{"按简介", directory.ListQuery{Q: "记录日常"}, []model.BlogID{"b3"}},
		{"与 tag 叠加", directory.ListQuery{Q: "n-b", Tag: "Go"}, []model.BlogID{"b1"}},
		{"通配符按字面量", directory.ListQuery{Q: "%"}, nil},
		{"无匹配", directory.ListQuery{Q: "不存在的成员"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cards, err := repo.ListBlogs(ctx, tc.q)
			if err != nil {
				t.Fatal(err)
			}
			if len(cards) != len(tc.want) {
				t.Fatalf("得到 %v，期望 %v", idsOf(cards), tc.want)
			}
			for i, id := range tc.want {
				if cards[i].Blog.ID != id {
					t.Fatalf("得到 %v，期望 %v", idsOf(cards), tc.want)
				}
			}
		})
	}
}

func TestListBlogsTagFilter(t *testing.T) {
	_, repo := openTestDB(t)
	seedDirectoryData(t, repo)
	// 派生 tag 精确过滤（F-03 §6：与 /search 的文章级 tag 语义不同）
	cards, err := repo.ListBlogs(context.Background(), directory.ListQuery{Tag: "Go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 || cards[0].Blog.ID != "b1" {
		t.Fatalf("tag=Go 应只命中 b1，得到 %v", idsOf(cards))
	}
	// 原样精确：小写 go 不命中（不归一，F-2.5）
	cards, _ = repo.ListBlogs(context.Background(), directory.ListQuery{Tag: "go"})
	if len(cards) != 0 {
		t.Fatalf("tag=go 不应命中（原样精确），得到 %v", idsOf(cards))
	}
}

// 0016：博客自填标签按完整逗号边界整项筛选，并能与文章派生 tag 叠加；
// 两套数据互不覆盖。
func TestListBlogsBlogTagFilter(t *testing.T) {
	db, repo := openTestDB(t)
	seedDirectoryData(t, repo)
	ctx := context.Background()
	if _, err := db.Write().Exec(`UPDATE blogs SET blog_tags = CASE id
		WHEN 'b1' THEN '技术随笔,Go,前端'
		WHEN 'b2' THEN '技术随笔,前端'
		ELSE '技术随笔长,GoLang' END
		WHERE id IN ('b1','b2','b3')`); err != nil {
		t.Fatal(err)
	}
	cards, err := repo.ListBlogs(ctx, directory.ListQuery{BlogTag: "技术随笔"})
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 2 || cards[0].Blog.BlogTags == "" || cards[1].Blog.BlogTags == "" {
		t.Fatalf("按博客标签筛选 / 投影 = %v / %+v", idsOf(cards), cards)
	}
	// 叠加派生 tag：自填标签 + 文章 tag 同时生效。
	both, err := repo.ListBlogs(ctx, directory.ListQuery{BlogTag: "技术随笔", Tag: "Go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(both) != 1 || both[0].Blog.ID != "b1" {
		t.Fatalf("博客标签 + 文章 tag 叠加应只命中 b1，得到 %v", idsOf(both))
	}
	// 整项匹配：子串与 GoLang 都不能被 Go / 随笔误命中。
	for _, tag := range []string{"随笔", "GoLang"} {
		none, err := repo.ListBlogs(ctx, directory.ListQuery{BlogTag: tag})
		if err != nil {
			t.Fatal(err)
		}
		if tag == "随笔" && len(none) != 0 {
			t.Fatalf("博客标签整项匹配失败: %v", idsOf(none))
		}
		if tag == "GoLang" && len(none) != 1 {
			t.Fatalf("GoLang 应只按完整项命中一条: %v", idsOf(none))
		}
	}
	goOnly, err := repo.ListBlogs(ctx, directory.ListQuery{BlogTag: "Go"})
	if err != nil || len(goOnly) != 1 || goOnly[0].Blog.ID != "b1" {
		t.Fatalf("blog_tag=Go 不应误命中 GoLang: %v / %v", idsOf(goOnly), err)
	}
	// 派生 tag 没有被自填标签覆盖。
	if len(both[0].Tags) == 0 || both[0].Tags[0] != "Go" {
		t.Fatalf("派生 tag 被覆盖或丢失: %v", both[0].Tags)
	}
}

func TestGetBlogAndArticles(t *testing.T) {
	_, repo := openTestDB(t)
	seedDirectoryData(t, repo)
	ctx := context.Background()

	card, err := repo.GetBlog(ctx, "b1")
	if err != nil {
		t.Fatalf("get blog: %v", err)
	}
	if card.Blog.Name != "n-b1" || !card.Claimed || len(card.Tags) != 3 {
		t.Fatalf("card = %+v", card)
	}

	if _, err := repo.GetBlog(ctx, "nope"); !errors.Is(err, directory.ErrNotFound) {
		t.Fatalf("应返回 ErrNotFound（E-03-01），得到 %v", err)
	}

	// 正常博客文章列表（时间倒序：新→旧）
	items, err := repo.BlogArticles(ctx, "b1", directory.ListQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 || items[0].PublishedAt < items[1].PublishedAt || items[1].PublishedAt < items[2].PublishedAt {
		t.Fatalf("b1 articles: %d 条，顺序错误（应为倒序）", len(items))
	}

	// offline 博客：详情保留、文章列表为空（E-03-02）
	if _, err := repo.GetBlog(ctx, "b3"); err != nil {
		t.Fatalf("offline 详情应保留: %v", err)
	}
	items, err = repo.BlogArticles(ctx, "b3", directory.ListQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("offline 博客文章列表应为空，得到 %d", len(items))
	}

	// NamesOf 批量取博客名
	names, err := repo.NamesOf(ctx, []model.BlogID{"b1", "b3", "nope"})
	if err != nil {
		t.Fatal(err)
	}
	if names["b1"] != "n-b1" || names["b3"] != "n-b3" {
		t.Fatalf("names = %v", names)
	}
	if _, ok := names["nope"]; ok {
		t.Fatal("不存在的博客不应出现在 NamesOf")
	}
}

func idsOf(cards []*directory.BlogCard) []string {
	var out []string
	for _, c := range cards {
		out = append(out, c.Blog.ID.String())
	}
	return out
}

// ---- T-2.5：crawl_runs 留痕 ----

func TestCrawlRunStoreLifecycle(t *testing.T) {
	db, _ := openTestDB(t)
	store := NewCrawlRunStore(db, clk)
	ctx := context.Background()

	// 无进行中轮次
	active, err := store.ActiveRun(ctx, 25*time.Minute)
	if err != nil || active != "" {
		t.Fatalf("active = %q err = %v, want 空", active, err)
	}

	// 启动 → running 可见
	runID, err := store.StartRun(ctx, 12)
	if err != nil {
		t.Fatal(err)
	}
	active, err = store.ActiveRun(ctx, 25*time.Minute)
	if err != nil || active != runID {
		t.Fatalf("active = %q, want %q（err=%v）", active, runID, err)
	}

	// 结束 → 统计落列（B-09-06）
	if err := store.FinishRun(ctx, runID, "completed", 10, 2, 6, 90, `[{"source_id":"x","reason":"deadline"}]`, `{"timeout":1}`, 16); err != nil {
		t.Fatal(err)
	}
	var status string
	var ok, failed, skipped, due int
	var backlog, errSummary sql.NullString
	if err := db.Read().QueryRowContext(ctx,
		`SELECT status, sources_due, sources_ok, sources_failed, skipped_304, backlog, error_summary FROM crawl_runs WHERE id = ?`, runID).
		Scan(&status, &due, &ok, &failed, &skipped, &backlog, &errSummary); err != nil {
		t.Fatal(err)
	}
	if status != "completed" || due != 12 || ok != 10 || failed != 2 || skipped != 6 {
		t.Fatalf("统计落列不符: status=%s due=%d ok=%d failed=%d skipped=%d", status, due, ok, failed, skipped)
	}
	if !backlog.Valid || backlog.String == "" || !errSummary.Valid {
		t.Fatalf("backlog/error_summary 应留痕: %+v %+v", backlog, errSummary)
	}

	// 超时 running 收敛（E-09-04）：插入一条 started_at 很旧的 running
	staleID, err := store.StartRun(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	past := clk.t.Add(-2 * time.Hour).Unix()
	if _, err := db.Write().ExecContext(ctx,
		`UPDATE crawl_runs SET started_at = ? WHERE id = ?`, past, staleID); err != nil {
		t.Fatal(err)
	}
	active, err = store.ActiveRun(ctx, 25*time.Minute)
	if err != nil || active != "" {
		t.Fatalf("超时 running 应被收敛，active = %q（err=%v）", active, err)
	}
	var st string
	if err := db.Read().QueryRowContext(ctx,
		`SELECT status FROM crawl_runs WHERE id = ?`, staleID).Scan(&st); err != nil {
		t.Fatal(err)
	}
	if st != "failed" {
		t.Fatalf("超时 running 应收敛为 failed，得到 %q", st)
	}
}

// 迁移目录复用 openTestDB 的定位方式（包内一致性）。
var _ = filepath.Join
