package httpapi

// following_test.go 覆盖 F-13 的入口层契约（X-01 §2 / F-13 §6）：
// 全部需登录、关注 / 取关幂等、关注列表与更新流形状、用户隔离、
// 下架 / 上限 / 不存在的错误映射、以及用户态响应不进缓存。

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"blogroam/adapter/outbound/sqlite"
	"blogroam/core/model"
)

type followStatusResp struct {
	BlogID        string `json:"blog_id"`
	Following     bool   `json:"following"`
	FollowerCount int    `json:"follower_count"`
}

type followingItemResp struct {
	BlogID        string `json:"blog_id"`
	Name          string `json:"name"`
	Status        string `json:"status"`
	FollowedAt    string `json:"followed_at"`
	LatestArticle *struct {
		ID          string `json:"id"`
		Title       string `json:"title"`
		URL         string `json:"url"`
		PublishedAt string `json:"published_at"`
	} `json:"latest_article"`
}

type followingListResp struct {
	Items      []followingItemResp `json:"items"`
	NextCursor *string             `json:"next_cursor"`
	Total      int                 `json:"total"`
}

type followingFeedResp struct {
	Items []struct {
		ID          string   `json:"id"`
		Title       string   `json:"title"`
		BlogID      string   `json:"blog_id"`
		BlogName    string   `json:"blog_name"`
		PublishedAt string   `json:"published_at"`
		Tags        []string `json:"tags"`
		DayGroup    string   `json:"day_group"`
	} `json:"items"`
	NextCursor *string  `json:"next_cursor"`
	DayGroups  []string `json:"day_groups"`
}

func decodeFollowStatus(t *testing.T, rec interface {
	Result() *http.Response
}) (followStatusResp, int) {
	t.Helper()
	resp := rec.Result()
	defer resp.Body.Close()
	var body followStatusResp
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode follow status: %v", err)
	}
	return body, resp.StatusCode
}

func TestFollowingEndpointsRequireLogin(t *testing.T) {
	env := newTestEnv(t)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/following"},
		{http.MethodGet, "/api/v1/following/articles"},
		{http.MethodGet, "/api/v1/following/b1"},
		{http.MethodPost, "/api/v1/following/b1"},
		{http.MethodDelete, "/api/v1/following/b1"},
	} {
		rec := doReq(env.handler, c.method, c.path, "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: status = %d, want 401", c.method, c.path, rec.Code)
		}
		if code := errCode(t, rec); code != "E-04-10" {
			t.Errorf("%s %s: code = %q, want E-04-10", c.method, c.path, code)
		}
	}
	// 骨架 New(Deps{}) 仍走 501 占位（不因新增路由破坏既有口径）。
	skeleton := New(Deps{})
	if rec := doReq(skeleton, http.MethodGet, "/api/v1/following", "", nil); rec.Code != http.StatusNotImplemented {
		t.Errorf("skeleton status = %d, want 501", rec.Code)
	}
}

func TestFollowLifecycleAndIsolation(t *testing.T) {
	env := newTestEnv(t)
	u1 := who("u1", "blogger")
	u2 := who("u2", "blogger")

	// 初始：未关注，关注者数 0。
	rec := doReq(env.handler, http.MethodGet, "/api/v1/following/b1", "", u1)
	st, code := decodeFollowStatus(t, rec)
	if code != http.StatusOK || st.Following || st.FollowerCount != 0 || st.BlogID != "b1" {
		t.Fatalf("initial status = %+v / %d", st, code)
	}

	// 关注：200 + 幂等；重复关注不增加计数。
	for i := 0; i < 2; i++ {
		rec = doReq(env.handler, http.MethodPost, "/api/v1/following/b1", "", u1)
		st, code = decodeFollowStatus(t, rec)
		if code != http.StatusOK || !st.Following || st.FollowerCount != 1 {
			t.Fatalf("follow #%d = %+v / %d", i+1, st, code)
		}
	}

	// 列表：仅本人可见，total 口径正确。
	rec = doReq(env.handler, http.MethodGet, "/api/v1/following", "", u1)
	var list followingListResp
	if err := json.NewDecoder(rec.Body).Decode(&list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if rec.Code != http.StatusOK || len(list.Items) != 1 || list.Total != 1 {
		t.Fatalf("u1 list = %+v / %d", list, rec.Code)
	}
	if list.Items[0].BlogID != "b1" || list.Items[0].Name != "B-b1" || list.Items[0].FollowedAt == "" {
		t.Fatalf("u1 list item = %+v", list.Items[0])
	}
	rec = doReq(env.handler, http.MethodGet, "/api/v1/following", "", u2)
	var other followingListResp
	if err := json.NewDecoder(rec.Body).Decode(&other); err != nil {
		t.Fatalf("decode other list: %v", err)
	}
	if len(other.Items) != 0 || other.Total != 0 {
		t.Fatalf("u2 list = %+v, want empty（用户隔离）", other)
	}
	// 关注状态同样按用户隔离：u2 看 b1 未关注，但关注者数为 1。
	rec = doReq(env.handler, http.MethodGet, "/api/v1/following/b1", "", u2)
	st, code = decodeFollowStatus(t, rec)
	if code != http.StatusOK || st.Following || st.FollowerCount != 1 {
		t.Fatalf("u2 status = %+v / %d, want following=false count=1", st, code)
	}

	// 第二个关注成功；第三个正常博客触发上限（env 的 FOLLOW_MAX_COUNT = 2）。
	if rec := doReq(env.handler, http.MethodPost, "/api/v1/following/b2", "", u1); rec.Code != http.StatusOK {
		t.Fatalf("follow b2 status = %d", rec.Code)
	}
	repo := sqlite.NewRepository(env.db, t4Clock)
	ctx := context.Background()
	if err := repo.Save(ctx, &model.Source{
		ID: "b4", Name: "B-b4", SiteURL: "https://b4.invalid/",
		FeedURL: "https://b4.invalid/feed.xml", Status: model.BlogStatusNormal, CreatedAt: t4Clock.Unix(),
	}); err != nil {
		t.Fatalf("seed b4: %v", err)
	}
	rec = doReq(env.handler, http.MethodPost, "/api/v1/following/b4", "", u1)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "E-13-01" {
		t.Fatalf("over limit: status=%d code=%s", rec.Code, errCode(t, rec))
	}

	// 下架博客不能新增关注（E-13-02）；不存在 → E-03-01。
	if err := repo.Save(ctx, &model.Source{
		ID: "b3", Name: "B-b3", SiteURL: "https://b3.invalid/",
		FeedURL: "https://b3.invalid/feed.xml", Status: model.BlogStatusOffline, CreatedAt: t4Clock.Unix(),
	}); err != nil {
		t.Fatalf("seed b3: %v", err)
	}
	rec = doReq(env.handler, http.MethodPost, "/api/v1/following/b3", "", u1)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "E-13-02" {
		t.Fatalf("offline follow: status=%d code=%s", rec.Code, errCode(t, rec))
	}
	rec = doReq(env.handler, http.MethodPost, "/api/v1/following/no-such", "", u1)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "E-03-01" {
		t.Fatalf("missing follow: status=%d code=%s", rec.Code, errCode(t, rec))
	}

	// 取消关注：幂等；下架博客也允许清理（先关注一个下架博客需直接写关系行）。
	if _, err := env.db.Write().Exec(
		`INSERT INTO user_blog_states (user_id, blog_id, state, created_at, state_changed_at)
VALUES ('u1','b3','following',?,?)`, t4Clock.Unix(), t4Clock.Unix()); err != nil {
		t.Fatalf("seed offline follow: %v", err)
	}
	rec = doReq(env.handler, http.MethodDelete, "/api/v1/following/b3", "", u1)
	st, code = decodeFollowStatus(t, rec)
	if code != http.StatusOK || st.Following {
		t.Fatalf("unfollow offline = %+v / %d", st, code)
	}
	for i := 0; i < 2; i++ {
		rec = doReq(env.handler, http.MethodDelete, "/api/v1/following/b1", "", u1)
		st, code = decodeFollowStatus(t, rec)
		if code != http.StatusOK || st.Following {
			t.Fatalf("unfollow #%d = %+v / %d", i+1, st, code)
		}
	}
	rec = doReq(env.handler, http.MethodDelete, "/api/v1/following/no-such", "", u1)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "E-03-01" {
		t.Fatalf("missing unfollow: status=%d code=%s", rec.Code, errCode(t, rec))
	}
}

func TestFollowingArticlesShapeAndOrder(t *testing.T) {
	env := newTestEnv(t)
	u1 := who("u1", "blogger")
	ctx := context.Background()
	repo := sqlite.NewRepository(env.db, t4Clock)

	// 两个关注 + 一个已下架关注（直接写关系行）+ 一个未关注博客的文章。
	if err := repo.Save(ctx, &model.Source{
		ID: "b3", Name: "B-b3", SiteURL: "https://b3.invalid/",
		FeedURL: "https://b3.invalid/feed.xml", Status: model.BlogStatusOffline, CreatedAt: t4Clock.Unix(),
	}); err != nil {
		t.Fatalf("seed b3: %v", err)
	}
	base := t4Clock.Unix()
	if _, err := repo.UpsertBatch(ctx, []*model.Article{
		{BlogID: "b1", GUID: "g1", URL: "https://b1/old", NormalizedURL: "https://b1/old",
			Title: "B1 较早", PublishedAt: base - 100, Tags: []model.Tag{"Go"}},
		{BlogID: "b1", GUID: "g1b", URL: "https://b1/older", NormalizedURL: "https://b1/older",
			Title: "B1 更早", PublishedAt: base - 200},
		{BlogID: "b2", GUID: "g2", URL: "https://b2/new", NormalizedURL: "https://b2/new",
			Title: "B2 最新", PublishedAt: base - 10},
		{BlogID: "b3", GUID: "g3", URL: "https://b3/offline", NormalizedURL: "https://b3/offline",
			Title: "已下架文章", PublishedAt: base},
	}); err != nil {
		t.Fatalf("seed articles: %v", err)
	}
	for _, blog := range []string{"b1", "b2"} {
		if rec := doReq(env.handler, http.MethodPost, "/api/v1/following/"+blog, "", u1); rec.Code != http.StatusOK {
			t.Fatalf("follow %s status = %d", blog, rec.Code)
		}
	}
	if _, err := env.db.Write().Exec(
		`INSERT INTO user_blog_states (user_id, blog_id, state, created_at, state_changed_at)
VALUES ('u1','b3','following',?,?)`, base, base); err != nil {
		t.Fatalf("seed offline follow: %v", err)
	}

	rec := doReq(env.handler, http.MethodGet, "/api/v1/following/articles", "", u1)
	var feed followingFeedResp
	if err := json.NewDecoder(rec.Body).Decode(&feed); err != nil {
		t.Fatalf("decode feed: %v", err)
	}
	if rec.Code != http.StatusOK || len(feed.Items) != 3 {
		t.Fatalf("feed = %+v / %d, want 3 items（b3 已下架被排除）", feed, rec.Code)
	}
	if feed.Items[0].BlogID != "b2" || feed.Items[0].BlogName != "B-b2" {
		t.Fatalf("feed[0] = %+v, want b2 newest", feed.Items[0])
	}
	if feed.Items[1].BlogID != "b1" || len(feed.Items[1].Tags) != 1 || feed.Items[1].Tags[0] != "Go" {
		t.Fatalf("feed[1] = %+v, want b1 with Go tag", feed.Items[1])
	}
	if len(feed.DayGroups) == 0 || feed.Items[0].DayGroup == "" {
		t.Fatalf("day_groups missing: %+v", feed.DayGroups)
	}

	// 关注列表里的 latest_article：b2 最新；下架 b3 不展示最新文章。
	rec = doReq(env.handler, http.MethodGet, "/api/v1/following", "", u1)
	var list followingListResp
	if err := json.NewDecoder(rec.Body).Decode(&list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	byID := map[string]followingItemResp{}
	for _, it := range list.Items {
		byID[it.BlogID] = it
	}
	if byID["b2"].LatestArticle == nil || byID["b2"].LatestArticle.URL != "https://b2/new" {
		t.Fatalf("b2 latest = %+v", byID["b2"].LatestArticle)
	}
	if byID["b3"].LatestArticle != nil {
		t.Fatal("offline blog in following list must not expose latest_article")
	}
	if list.Total != 3 {
		t.Fatalf("list total = %d, want 3", list.Total)
	}

	// 取消关注 b2 后，更新流只剩 b1（已加载的下一页不会串入取消关注内容）。
	if rec := doReq(env.handler, http.MethodDelete, "/api/v1/following/b2", "", u1); rec.Code != http.StatusOK {
		t.Fatalf("unfollow b2 status = %d", rec.Code)
	}
	rec = doReq(env.handler, http.MethodGet, "/api/v1/following/articles", "", u1)
	var after followingFeedResp
	if err := json.NewDecoder(rec.Body).Decode(&after); err != nil {
		t.Fatalf("decode feed after: %v", err)
	}
	if len(after.Items) != 2 || after.Items[0].BlogID != "b1" || after.Items[1].BlogID != "b1" {
		t.Fatalf("feed after unfollow = %+v, want only b1 articles", after.Items)
	}

	// 复合 cursor 翻页：limit=1 连续翻页不重不漏。
	rec = doReq(env.handler, http.MethodGet, "/api/v1/following/articles?limit=1", "", u1)
	var p1 followingFeedResp
	if err := json.NewDecoder(rec.Body).Decode(&p1); err != nil {
		t.Fatalf("decode p1: %v", err)
	}
	if len(p1.Items) != 1 || p1.NextCursor == nil {
		t.Fatalf("p1 = %+v, want 1 item + cursor", p1)
	}
	rec = doReq(env.handler, http.MethodGet, "/api/v1/following/articles?limit=1&cursor="+*p1.NextCursor, "", u1)
	var p2 followingFeedResp
	if err := json.NewDecoder(rec.Body).Decode(&p2); err != nil {
		t.Fatalf("decode p2: %v", err)
	}
	if len(p2.Items) != 1 || p2.Items[0].ID == p1.Items[0].ID {
		t.Fatalf("p2 = %+v, want a different item", p2.Items)
	}
}
