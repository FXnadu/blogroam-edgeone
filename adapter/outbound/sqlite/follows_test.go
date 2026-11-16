package sqlite

// follows_test.go 覆盖 F-13 / 迁移 0006 三态表上的关注侧语义：幂等关注、
// 关注列表（含每博客最新一篇）、更新流排序与 offline / 归档排除、复合 cursor、
// 外键。
// 0006 起关注与隐藏共用 user_blog_states，所有种子行都要显式写
// state='following'，否则关注侧查询会按 F-14 §4 的口径把它们排除。
// 使用真实 SQLite + 仓库 migrations（openTestDB 见 sqlite_test.go），不发网络。

import (
	"context"
	"testing"

	"blogroam/core/model"
	"blogroam/core/port"
	"blogroam/core/usecase/follow"
)

func TestFollowStoreLifecycleAndIdempotent(t *testing.T) {
	db, repo := openTestDB(t)
	ctx := context.Background()
	seedUser(t, db, "u1")
	seedUser(t, db, "u2")
	if err := repo.Save(ctx, mustSource("b1", model.BlogStatusNormal)); err != nil {
		t.Fatalf("seed b1: %v", err)
	}

	inserted, err := repo.Follow(ctx, "u1", "b1")
	if err != nil || !inserted {
		t.Fatalf("first follow = (%v,%v), want (true,nil)", inserted, err)
	}
	// C-16：重复关注幂等，不新增行，也不刷新 state_changed_at。
	inserted, err = repo.Follow(ctx, "u1", "b1")
	if err != nil || inserted {
		t.Fatalf("duplicate follow = (%v,%v), want (false,nil)", inserted, err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM user_blog_states`); n != 1 {
		t.Fatalf("user_blog_states = %d, want 1", n)
	}
	if ok, _ := repo.IsFollowing(ctx, "u1", "b1"); !ok {
		t.Fatal("IsFollowing = false, want true")
	}
	if n, _ := repo.CountFollowing(ctx, "u1"); n != 1 {
		t.Fatalf("CountFollowing u1 = %d, want 1", n)
	}
	if n, _ := repo.FollowerCount(ctx, "b1"); n != 1 {
		t.Fatalf("FollowerCount b1 = %d, want 1", n)
	}

	// 第二个用户关注同一博客：计数按博客累计，列表按用户隔离。
	if _, err := repo.Follow(ctx, "u2", "b1"); err != nil {
		t.Fatalf("u2 follow: %v", err)
	}
	if n, _ := repo.FollowerCount(ctx, "b1"); n != 2 {
		t.Fatalf("FollowerCount b1 = %d, want 2", n)
	}
	if n, _ := repo.CountFollowing(ctx, "u1"); n != 1 {
		t.Fatalf("CountFollowing u1 = %d, want 1 (按用户隔离)", n)
	}

	removed, err := repo.Unfollow(ctx, "u1", "b1")
	if err != nil || !removed {
		t.Fatalf("unfollow = (%v,%v), want (true,nil)", removed, err)
	}
	removed, err = repo.Unfollow(ctx, "u1", "b1")
	if err != nil || removed {
		t.Fatalf("duplicate unfollow = (%v,%v), want (false,nil)", removed, err)
	}
	if n, _ := repo.FollowerCount(ctx, "b1"); n != 1 {
		t.Fatalf("FollowerCount b1 = %d, want 1 after unfollow", n)
	}

	// C-14：外键兜底，拒绝不存在的用户 / 博客。
	if _, err := db.Write().Exec(
		`INSERT INTO user_blog_states (user_id, blog_id, state, created_at, state_changed_at)
VALUES ('no-user','b1','following',1,1)`); err == nil {
		t.Fatal("FK should reject missing user")
	}
	if _, err := db.Write().Exec(
		`INSERT INTO user_blog_states (user_id, blog_id, state, created_at, state_changed_at)
VALUES ('u1','no-blog','following',1,1)`); err == nil {
		t.Fatal("FK should reject missing blog")
	}
}

func TestFollowStoreListLatestArticleAndCursor(t *testing.T) {
	db, repo := openTestDB(t)
	ctx := context.Background()
	seedUser(t, db, "u1")
	seedUser(t, db, "u2")
	for _, s := range []struct {
		id     model.SourceID
		status model.BlogStatus
	}{
		{"b1", model.BlogStatusNormal},
		{"b2", model.BlogStatusAbnormal},
		{"b3", model.BlogStatusOffline},
	} {
		if err := repo.Save(ctx, mustSource(s.id, s.status)); err != nil {
			t.Fatalf("seed %s: %v", s.id, err)
		}
	}
	base := clk.t.Unix()
	if _, err := repo.UpsertBatch(ctx, []*model.Article{
		mustArticle("b1", "g1", "https://b1/old", base-30),
		mustArticle("b1", "g2", "https://b1/new", base-10),
		mustArticle("b2", "g3", "https://b2/new", base-5),
		mustArticle("b3", "g4", "https://b3/offline", base),
	}); err != nil {
		t.Fatalf("seed articles: %v", err)
	}
	// 直接写入三态行以控制 state_changed_at 顺序（仓储 Follow 统一用同一时钟）。
	// b1 最早关注、b3 最新关注；另有一个 u2 的关注不应出现在 u1 列表。
	// state 必须显式写 'following'，否则 ListFollowing 按 F-14 §4 口径排除。
	for _, row := range []struct {
		user, blog string
		at         int64
	}{
		{"u1", "b1", 100}, {"u1", "b2", 200}, {"u1", "b3", 300}, {"u2", "b1", 400},
	} {
		if _, err := db.Write().Exec(
			`INSERT INTO user_blog_states (user_id, blog_id, state, created_at, state_changed_at)
VALUES (?,?,'following',?,?)`,
			row.user, row.blog, row.at, row.at); err != nil {
			t.Fatalf("seed follow %+v: %v", row, err)
		}
	}

	page, err := repo.ListFollowing(ctx, "u1", follow.PageQuery{Limit: 2})
	if err != nil {
		t.Fatalf("list page1: %v", err)
	}
	if len(page) != 2 || page[0].Blog.ID != "b3" || page[1].Blog.ID != "b2" {
		t.Fatalf("page1 = %+v, want [b3,b2]（关注时间倒序）", page)
	}
	if page[0].LatestArticle != nil {
		t.Fatal("offline blog should hide latest_article")
	}
	if page[1].LatestArticle == nil || page[1].LatestArticle.URL != "https://b2/new" {
		t.Fatalf("b2 latest = %+v, want https://b2/new", page[1].LatestArticle)
	}

	cursor := port.EncodeCursor(page[1].FollowedAt, page[1].Blog.ID.String())
	page2, err := repo.ListFollowing(ctx, "u1", follow.PageQuery{Limit: 2, Cursor: cursor})
	if err != nil {
		t.Fatalf("list page2: %v", err)
	}
	if len(page2) != 1 || page2[0].Blog.ID != "b1" {
		t.Fatalf("page2 = %+v, want [b1]", page2)
	}
	if page2[0].LatestArticle == nil || page2[0].LatestArticle.URL != "https://b1/new" {
		t.Fatalf("b1 latest = %+v, want https://b1/new", page2[0].LatestArticle)
	}

	// 非法 cursor 回落第一页（与 F-01 E-01-02 同口径）。
	fallback, err := repo.ListFollowing(ctx, "u1", follow.PageQuery{Limit: 2, Cursor: "!!!"})
	if err != nil || len(fallback) != 2 || fallback[0].Blog.ID != "b3" {
		t.Fatalf("invalid cursor fallback = %+v / %v", fallback, err)
	}
}

func TestFollowStoreFollowingArticlesOrderAndOffline(t *testing.T) {
	db, repo := openTestDB(t)
	ctx := context.Background()
	seedUser(t, db, "u1")
	seedUser(t, db, "u2")
	for _, s := range []struct {
		id     model.SourceID
		status model.BlogStatus
	}{
		{"b1", model.BlogStatusNormal},
		{"b2", model.BlogStatusAbnormal},
		{"b3", model.BlogStatusOffline},
		{"b4", model.BlogStatusNormal}, // 未关注
	} {
		if err := repo.Save(ctx, mustSource(s.id, s.status)); err != nil {
			t.Fatalf("seed %s: %v", s.id, err)
		}
	}
	base := clk.t.Unix()
	if _, err := repo.UpsertBatch(ctx, []*model.Article{
		mustArticle("b1", "g1", "https://b1/1", base-100, model.Tag("Go")),
		mustArticle("b1", "g2", "https://b1/2", base-45*24*3600), // 窗口外，仍应出现（关注流不设 30 天）
		mustArticle("b2", "g3", "https://b2/3", base-10),
		mustArticle("b3", "g4", "https://b3/4", base), // offline：排除
		mustArticle("b4", "g5", "https://b4/5", base+10),
	}); err != nil {
		t.Fatalf("seed articles: %v", err)
	}
	for _, blog := range []string{"b1", "b2", "b3"} {
		if _, err := repo.Follow(ctx, "u1", model.BlogID(blog)); err != nil {
			t.Fatalf("follow %s: %v", blog, err)
		}
	}
	if _, err := repo.Follow(ctx, "u2", "b4"); err != nil {
		t.Fatalf("u2 follow b4: %v", err)
	}

	page1, err := repo.FollowingArticles(ctx, "u1", follow.PageQuery{Limit: 2})
	if err != nil {
		t.Fatalf("following page1: %v", err)
	}
	if len(page1) != 2 || page1[0].URL != "https://b2/3" || page1[1].URL != "https://b1/1" {
		t.Fatalf("page1 = %+v, want [b2/3, b1/1]", page1)
	}
	if page1[1].BlogID != "b1" || len(page1[1].Tags) != 1 || page1[1].Tags[0] != "Go" {
		t.Fatalf("tags not loaded on followed article: %+v", page1[1])
	}

	cursor := port.EncodeCursor(page1[1].PublishedAt, page1[1].ID.String())
	page2, err := repo.FollowingArticles(ctx, "u1", follow.PageQuery{Limit: 2, Cursor: cursor})
	if err != nil {
		t.Fatalf("following page2: %v", err)
	}
	if len(page2) != 1 || page2[0].URL != "https://b1/2" {
		t.Fatalf("page2 = %+v, want [b1/2]（离线与未关注源均排除）", page2)
	}
	if len(page2[0].Tags) != 0 {
		t.Fatalf("page2 tags = %v, want empty", page2[0].Tags)
	}

	// 关注者本人可见 tag；另一用户关注 b4 后只看到 b4。
	u2Feed, err := repo.FollowingArticles(ctx, "u2", follow.PageQuery{Limit: 10})
	if err != nil || len(u2Feed) != 1 || u2Feed[0].URL != "https://b4/5" {
		t.Fatalf("u2 feed = %+v / %v, want only b4/5", u2Feed, err)
	}
}

// 归档博客不得出现在关注更新流（F-04 v0.12 / UC-04-18）。
// 归档只写 blogs.archived_at、不改 status（迁移 0014），归档行的 status
// 仍是 normal，所以 `status != 'offline'` 挡不住它——这条是回归护栏。
func TestFollowStoreFollowingArticlesExcludesArchived(t *testing.T) {
	db, repo := openTestDB(t)
	ctx := context.Background()
	seedUser(t, db, "u1")
	for _, id := range []model.SourceID{"b1", "b2"} {
		if err := repo.Save(ctx, mustSource(id, model.BlogStatusNormal)); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
		if _, err := repo.Follow(ctx, "u1", model.BlogID(id)); err != nil {
			t.Fatalf("follow %s: %v", id, err)
		}
	}
	base := clk.t.Unix()
	if _, err := repo.UpsertBatch(ctx, []*model.Article{
		mustArticle("b1", "g1", "https://b1/1", base-100),
		mustArticle("b2", "g2", "https://b2/2", base),
	}); err != nil {
		t.Fatalf("seed articles: %v", err)
	}

	// b2 归档：与 DeleteAccountData 的写法一致，只置 archived_at。
	if _, err := db.Write().ExecContext(ctx,
		`UPDATE blogs SET archived_at = ? WHERE id = 'b2'`, base); err != nil {
		t.Fatalf("archive b2: %v", err)
	}
	var status string
	if err := db.Read().QueryRowContext(ctx,
		`SELECT status FROM blogs WHERE id = 'b2'`).Scan(&status); err != nil {
		t.Fatalf("load b2 status: %v", err)
	}
	if status != string(model.BlogStatusNormal) {
		t.Fatalf("b2 status = %s, want normal（归档不改 status 是本用例的前提）", status)
	}

	page, err := repo.FollowingArticles(ctx, "u1", follow.PageQuery{Limit: 10})
	if err != nil {
		t.Fatalf("following articles: %v", err)
	}
	if len(page) != 1 || page[0].URL != "https://b1/1" {
		t.Fatalf("page = %+v, want only b1/1（归档博客须排除）", page)
	}
}
