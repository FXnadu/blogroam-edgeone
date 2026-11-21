package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"blogroam/core/model"
	"blogroam/core/port"
	"blogroam/core/usecase/directory"
	"blogroam/core/usecase/feed"
	"blogroam/core/usecase/search"
)

// handlers_test.go 覆盖 T-3.1 / T-3.3 / T-3.4 的契约形状（X-01 v1.0 与
// testdata/api/v1/*.json 冻结样例）。fake 不启数据库、不发网络（结构 §10.2）。

// ---- fakes ----

type fakeReader struct {
	articles []*model.Article
	capped   bool
	lastQ    port.FeedQuery
}

func (f *fakeReader) Feed(_ context.Context, q port.FeedQuery) ([]*model.Article, error) {
	f.lastQ = q
	return f.articles, nil
}

func (f *fakeReader) Search(_ context.Context, q port.SearchQuery) ([]*model.Article, error) {
	return f.articles, nil
}

func (f *fakeReader) SearchResultCapped(context.Context, port.SearchQuery) (bool, error) {
	return f.capped, nil
}

type fakeDirectory struct {
	cards     []*directory.BlogCard
	total     int
	matched   int
	notFound  map[model.BlogID]bool
	articles  map[model.BlogID][]*model.Article
	names     map[model.BlogID]string
	icons     map[model.BlogID]string
	nos       map[model.BlogID]int64
	lastQuery directory.ListQuery
}

func (f *fakeDirectory) ListBlogs(_ context.Context, q directory.ListQuery) ([]*directory.BlogCard, error) {
	f.lastQuery = q
	return f.cards, nil
}

func (f *fakeDirectory) CountBlogs(context.Context) (int, error) {
	if f.total > 0 {
		return f.total, nil
	}
	return len(f.cards), nil
}

func (f *fakeDirectory) CountBlogsFiltered(context.Context, directory.ListQuery) (int, error) {
	if f.matched > 0 {
		return f.matched, nil
	}
	return f.CountBlogs(context.Background())
}

func (f *fakeDirectory) GetBlog(_ context.Context, id model.BlogID) (*directory.BlogCard, error) {
	if f.notFound[id] {
		return nil, directory.ErrNotFound
	}
	for _, c := range f.cards {
		if c.Blog.ID == id {
			return c, nil
		}
	}
	return nil, directory.ErrNotFound
}

func (f *fakeDirectory) GetBlogByNo(_ context.Context, no int64) (*directory.BlogCard, error) {
	for _, c := range f.cards {
		if c.Blog.No == no {
			return c, nil
		}
	}
	return nil, directory.ErrNotFound
}

func (f *fakeDirectory) BlogArticles(_ context.Context, id model.BlogID, q directory.ListQuery) ([]*model.Article, error) {
	f.lastQuery = q
	items := f.articles[id]
	// fake 遵守 limit（模拟 repository 收敛行为），让 handler 的透传可断言。
	if q.Limit > 0 && len(items) > q.Limit {
		items = items[:q.Limit]
	}
	return items, nil
}

func (f *fakeDirectory) NamesOf(_ context.Context, ids []model.BlogID) (map[model.BlogID]string, error) {
	return f.names, nil
}

func (f *fakeDirectory) IconsOf(_ context.Context, ids []model.BlogID) (map[model.BlogID]string, error) {
	return f.icons, nil
}

func (f *fakeDirectory) NosOf(_ context.Context, ids []model.BlogID) (map[model.BlogID]int64, error) {
	return f.nos, nil
}

// nowSec 是固定「当前时间」，保证断言稳定。
var nowSec = time.Date(2026, 11, 13, 18, 30, 0, 0, cst).Unix()

func testArticles() []*model.Article {
	return []*model.Article{
		{ID: "01A", BlogID: "B1", URL: "https://b1.example/p1", NormalizedURL: "https://b1.example/p1",
			Title: "第一篇", Author: "作者甲", PublishedAt: nowSec,
			Summary: "摘要一", Tags: []model.Tag{"Go", "RSS"}},
		{ID: "01B", BlogID: "B1", URL: "https://b1.example/p2", NormalizedURL: "https://b1.example/p2",
			Title: "第二篇", PublishedAt: nowSec - 86400},
		{ID: "01C", BlogID: "B2", URL: "https://b2.example/p3", NormalizedURL: "https://b2.example/p3",
			Title: "第三篇", PublishedAt: nowSec - 86400},
	}
}

func testDeps(t *testing.T, fr *fakeReader, dir *fakeDirectory) Deps {
	t.Helper()
	return Deps{
		Feed:      feed.New(fr),
		Search:    search.New(fr),
		Directory: directory.New(dir),
		Options:   DefaultOptions(),
	}
}

// ---- /api/v1/feed ----

func TestHandleFeedEnvelope(t *testing.T) {
	fr := &fakeReader{articles: testArticles()}
	dir := &fakeDirectory{names: map[model.BlogID]string{"B1": "博客一", "B2": "博客二"}}
	srv := httptest.NewServer(New(testDeps(t, fr, dir)))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/feed?limit=3")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		Items []cardJSON `json:"items"`
		Next  *string    `json:"next_cursor"`
		Days  []string   `json:"day_groups"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Items) != 3 {
		t.Fatalf("items = %d, want 3", len(body.Items))
	}
	// 卡片字段形状（testdata/api/v1/feed.get.json 冻结样例）
	c := body.Items[0]
	if c.ID != "01A" || c.Title != "第一篇" || c.BlogID != "B1" || c.BlogName != "博客一" {
		t.Fatalf("card = %+v", c)
	}
	if c.Author == nil || *c.Author != "作者甲" {
		t.Fatalf("author = %v", c.Author)
	}
	if c.PublishedAt != "2026-11-13T18:30:00+08:00" {
		t.Fatalf("published_at = %q", c.PublishedAt)
	}
	if c.DayGroup != "2026-11-13" {
		t.Fatalf("day_group = %q", c.DayGroup)
	}
	if len(c.Tags) != 2 || c.Tags[0] != "Go" {
		t.Fatalf("tags = %v", c.Tags)
	}
	// 第二篇：author/summary 为 null（可空投影）
	if body.Items[1].Author != nil || body.Items[1].Summary != nil {
		t.Fatalf("空值应为 null: %+v", body.Items[1])
	}
	// day_groups：倒序去重
	if len(body.Days) != 2 || body.Days[0] != "2026-11-13" || body.Days[1] != "2026-11-12" {
		t.Fatalf("day_groups = %v", body.Days)
	}
	// 页满（3 = limit）→ 有 next_cursor
	if body.Next == nil {
		t.Fatal("满页应有 next_cursor")
	}
}

func TestHandleFeedEmptyAndLimitClamp(t *testing.T) {
	fr := &fakeReader{} // 空
	dir := &fakeDirectory{}
	srv := httptest.NewServer(New(testDeps(t, fr, dir)))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/feed?limit=99999&cursor=!!!")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		Items []cardJSON `json:"items"`
		Next  *string    `json:"next_cursor"`
		Days  []string   `json:"day_groups"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("空态不应报错（X-01 §1.1）：status = %d", resp.StatusCode)
	}
	if body.Items == nil || len(body.Items) != 0 {
		t.Fatalf("空列表应为 []，得到 %v", body.Items)
	}
	if body.Next != nil {
		t.Fatal("空列表 next_cursor 应为 null")
	}
	if body.Days == nil || len(body.Days) != 0 {
		t.Fatalf("空 day_groups 应为 []")
	}
	// limit 超上限收敛到 100（E-01-03）；非法 cursor 回落第一页（E-01-02）
	if fr.lastQ.Limit != 100 {
		t.Fatalf("limit 应收敛到 100，得到 %d", fr.lastQ.Limit)
	}
}

// ---- /api/v1/search ----

func TestHandleSearchEnvelope(t *testing.T) {
	fr := &fakeReader{articles: testArticles()[:1], capped: true}
	dir := &fakeDirectory{names: map[model.BlogID]string{"B1": "博客一"}}
	srv := httptest.NewServer(New(testDeps(t, fr, dir)))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/search?q=%E6%A0%87%E9%A2%98&tag=Go")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		Items  []cardJSON `json:"items"`
		Next   *string    `json:"next_cursor"`
		Capped bool       `json:"total_capped"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Items) != 1 {
		t.Fatalf("items = %d", len(body.Items))
	}
	if !body.Capped {
		t.Fatal("total_capped 应透传（触及上限）")
	}
}

func TestHandleSearchQueryTooShort(t *testing.T) {
	fr := &fakeReader{}
	srv := httptest.NewServer(New(testDeps(t, fr, &fakeDirectory{})))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/search?q=x")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body errorBody
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400（E-02-02）", resp.StatusCode)
	}
	if body.Error.Code != "E-02-02" {
		t.Fatalf("code = %q, want E-02-02", body.Error.Code)
	}
}

// ---- /api/v1/blogs* ----

func testCards() []*directory.BlogCard {
	t := "2026-11-13T18:41:00+08:00"
	_ = t
	return []*directory.BlogCard{
		{Blog: model.Blog{ID: "B1", Name: "博客一", SiteURL: "https://b1.example/", Status: model.BlogStatusNormal,
			Description: "简介一", LastSuccessAt: time.Date(2026, 11, 13, 18, 41, 0, 0, cst).Unix()},
			Claimed: true, Tags: []model.Tag{"Go", "RSS"}},
		{Blog: model.Blog{ID: "B2", Name: "博客二", SiteURL: "https://b2.example/", Status: model.BlogStatusAbnormal},
			Tags: []model.Tag{}},
	}
}

func TestHandleBlogsQuery(t *testing.T) {
	fr := &fakeReader{}
	dir := &fakeDirectory{cards: testCards()}
	srv := httptest.NewServer(New(testDeps(t, fr, dir)))
	defer srv.Close()

	// 成员搜索关键词透传到 ListQuery.Q，并做 trim；blog_tag 可与之叠加。
	resp, err := http.Get(srv.URL + "/api/v1/blogs?q=%20n-b1%20&blog_tag=%20%E6%8A%80%E6%9C%AF%20")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if dir.lastQuery.Q != "n-b1" {
		t.Fatalf("q = %q, want n-b1", dir.lastQuery.Q)
	}
	if dir.lastQuery.BlogTag != "技术" {
		t.Fatalf("blog_tag = %q, want 技术", dir.lastQuery.BlogTag)
	}
}

func TestHandleBlogsList(t *testing.T) {
	fr := &fakeReader{}
	dir := &fakeDirectory{cards: testCards()}
	srv := httptest.NewServer(New(testDeps(t, fr, dir)))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/v1/blogs")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		Items   []blogJSON `json:"items"`
		Next    *string    `json:"next_cursor"`
		Page    int        `json:"page"`
		Total   int        `json:"total"`
		Matched int        `json:"matched"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(body.Items))
	}
	b := body.Items[0]
	if b.ID != "B1" || b.Name != "博客一" || b.SiteURL != "https://b1.example/" || b.Status != "normal" {
		t.Fatalf("blog = %+v", b)
	}
	if b.LastSuccessAt == nil || *b.LastSuccessAt != "2026-11-13T18:41:00+08:00" {
		t.Fatalf("last_success_at = %v", b.LastSuccessAt)
	}
	if b.Description == nil || *b.Description != "简介一" {
		t.Fatalf("description = %v", b.Description)
	}
	if !b.Claimed || len(b.Tags) != 2 {
		t.Fatalf("claimed/tags = %v/%v", b.Claimed, b.Tags)
	}
	// 空值投影：null 而非空串
	if body.Items[1].LastSuccessAt != nil || body.Items[1].Description != nil {
		t.Fatalf("空值应为 null: %+v", body.Items[1])
	}
	// /blogs 按页码翻页，不再产出游标：next_cursor 恒 null，只为守住通用列表包络。
	if body.Next != nil {
		t.Fatal("/blogs 的 next_cursor 应恒为 null")
	}
	// 目录收录总数（F-03「已收录 N 个博客」）与筛选后条数（分页器算总页数）
	if body.Total != 2 {
		t.Fatalf("total = %d, want 2", body.Total)
	}
	if body.Matched != 2 {
		t.Fatalf("matched = %d, want 2（无筛选时等于 total）", body.Matched)
	}
	if body.Page != 1 {
		t.Fatalf("page = %d, want 1（缺省即第一页）", body.Page)
	}
}

// 页码分页（F-03 §6）：page 透传、非法回落第一页、越界收敛到最后一页，
// 且带筛选时用筛选后的条数算页数（total 仍是全目录收录数）。
func TestHandleBlogsPaging(t *testing.T) {
	fr := &fakeReader{}
	dir := &fakeDirectory{cards: testCards(), total: 100, matched: 35}
	srv := httptest.NewServer(New(testDeps(t, fr, dir)))
	defer srv.Close()

	// DefaultOptions 的 limit=30：全目录 100 条 → 4 页；筛到 35 条 → 2 页。
	cases := []struct {
		query string
		want  int // 响应里的 page
	}{
		{"", 1},
		{"?page=2", 2},
		{"?page=4", 4},
		{"?page=9", 4},      // 越界 → 最后一页
		{"?page=0", 1},      // 小于 1 → 第一页
		{"?page=abc", 1},    // 非数字 → 第一页（E-03-04）
		{"?q=go&page=9", 2}, // 带筛选 → 用 matched 算页数
		{"?blog_tag=%E6%8A%80%E6%9C%AF&page=2", 2},
	}
	for _, tc := range cases {
		resp, err := http.Get(srv.URL + "/api/v1/blogs" + tc.query)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Page    int `json:"page"`
			Total   int `json:"total"`
			Matched int `json:"matched"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if body.Page != tc.want {
			t.Fatalf("%q → page = %d, want %d", tc.query, body.Page, tc.want)
		}
		if dir.lastQuery.Page != tc.want {
			t.Fatalf("%q → 下传 page = %d, want %d", tc.query, dir.lastQuery.Page, tc.want)
		}
		filtered := strings.Contains(tc.query, "q=") || strings.Contains(tc.query, "blog_tag=")
		wantMatched := 100
		if filtered {
			wantMatched = 35
		}
		if body.Matched != wantMatched {
			t.Fatalf("%q → matched = %d, want %d", tc.query, body.Matched, wantMatched)
		}
		if body.Total != 100 {
			t.Fatalf("%q → total = %d, want 100（全目录收录数不随筛选变）", tc.query, body.Total)
		}
	}
}

func TestHandleBlogDetail(t *testing.T) {
	fr := &fakeReader{}
	dir := &fakeDirectory{cards: testCards()}
	srv := httptest.NewServer(New(testDeps(t, fr, dir)))
	defer srv.Close()

	// 存在
	resp, _ := http.Get(srv.URL + "/api/v1/blogs/B1")
	var body struct {
		Blog    blogJSON `json:"blog"`
		Claimed bool     `json:"claimed"`
		Tags    []string `json:"tags"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if body.Blog.ID != "B1" || !body.Claimed || len(body.Tags) != 2 {
		t.Fatalf("detail = %+v", body)
	}

	// 不存在 → 404 E-03-01
	resp2, _ := http.Get(srv.URL + "/api/v1/blogs/NOPE")
	var errBody errorBody
	_ = json.NewDecoder(resp2.Body).Decode(&errBody)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound || errBody.Error.Code != "E-03-01" {
		t.Fatalf("404 E-03-01: status=%d code=%q", resp2.StatusCode, errBody.Error.Code)
	}
}

func TestHandleBlogArticles(t *testing.T) {
	fr := &fakeReader{}
	dir := &fakeDirectory{
		cards:    testCards(),
		articles: map[model.BlogID][]*model.Article{"B1": testArticles()},
		names:    map[model.BlogID]string{"B1": "博客一"},
	}
	srv := httptest.NewServer(New(testDeps(t, fr, dir)))
	defer srv.Close()

	resp, _ := http.Get(srv.URL + "/api/v1/blogs/B1/articles?limit=2")
	var body struct {
		Items []cardJSON `json:"items"`
		Next  *string    `json:"next_cursor"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if len(body.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(body.Items))
	}
	if body.Items[0].BlogName != "博客一" || body.Items[0].DayGroup == "" {
		t.Fatalf("卡片投影不完整: %+v", body.Items[0])
	}
	if body.Next == nil {
		t.Fatal("满页应有 next_cursor")
	}

	// 博客不存在 → 404（E-03-01）
	resp2, _ := http.Get(srv.URL + "/api/v1/blogs/NOPE/articles")
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp2.StatusCode)
	}
}
