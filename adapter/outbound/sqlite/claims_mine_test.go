package sqlite

import (
	"context"
	"testing"

	"blogroam/core/port"
)

// 个人中心「我的博客」存储侧：只返回本人的 claimed 记录，JOIN 出博客展示字段，
// 认领时间优先 verified_at、缺失时回落 created_at，复合游标可继续翻页。

func TestClaimStoreListMine(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t)
	store := NewClaimStore(db)

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Write().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("exec: %v\nSQL: %s", err, q)
		}
	}
	now := clk.t.Unix()
	mustExec(`INSERT INTO users (id, email, display_name, created_at) VALUES (?, ?, ?, ?)`,
		"u-mine", "mine@example.com", "Mine", now)
	mustExec(`INSERT INTO users (id, email, display_name, created_at) VALUES (?, ?, ?, ?)`,
		"u-other", "other@example.com", "Other", now)
	mustExec(`INSERT INTO blogs (id, name, site_url, feed_url, status, created_at) VALUES (?, ?, ?, ?, 'normal', ?)`,
		"b-old", "Old Blog", "https://old.invalid/", "https://old.invalid/feed.xml", now)
	mustExec(`INSERT INTO blogs (id, name, site_url, feed_url, status, created_at) VALUES (?, ?, ?, ?, 'normal', ?)`,
		"b-new", "New Blog", "https://new.invalid/", "https://new.invalid/feed.xml", now)
	mustExec(`INSERT INTO blogs (id, name, site_url, feed_url, status, created_at) VALUES (?, ?, ?, ?, 'normal', ?)`,
		"b-other", "Other Blog", "https://other.invalid/", "https://other.invalid/feed.xml", now)

	mustExec(`INSERT INTO claims (id, blog_id, user_id, method, challenge, status, created_at, verified_at)
		VALUES (?, ?, ?, 'rss_challenge', ?, 'claimed', ?, ?)`,
		"c-old", "b-old", "u-mine", "BR-old", now-3600, now-3000)
	mustExec(`INSERT INTO claims (id, blog_id, user_id, method, challenge, status, created_at)
		VALUES (?, ?, ?, 'rss_challenge', ?, 'claimed', ?)`,
		"c-new", "b-new", "u-mine", "BR-new", now-60)
	mustExec(`INSERT INTO claims (id, blog_id, user_id, method, challenge, status, created_at)
		VALUES (?, ?, ?, 'rss_challenge', ?, 'pending', ?)`,
		"c-pending", "b-old", "u-mine", "BR-pending", now)
	mustExec(`INSERT INTO claims (id, blog_id, user_id, method, challenge, status, created_at)
		VALUES (?, ?, ?, 'rss_challenge', ?, 'claimed', ?)`,
		"c-other", "b-other", "u-other", "BR-other", now)

	items, err := store.ListMine(ctx, "u-mine", "", 10)
	if err != nil {
		t.Fatalf("ListMine: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("只应返回本人的 claimed 记录，实际 %+v", items)
	}
	// c-new 没有 verified_at，用 created_at；仍应排在有 verified_at 的 c-old 前面。
	if items[0].ClaimID != "c-new" || items[0].Name != "New Blog" || items[0].FeedURL != "https://new.invalid/feed.xml" {
		t.Fatalf("首条应为 c-new 并带出博客字段: %+v", items[0])
	}
	if items[0].ClaimedAt != now-60 {
		t.Fatalf("verified_at 为空时应回落 created_at: %+v", items[0])
	}
	if items[1].ClaimID != "c-old" || items[1].ClaimedAt != now-3000 {
		t.Fatalf("已 verified 的认领时间应取 verified_at: %+v", items[1])
	}

	// 复合游标：limit=1 后拿下一页，不应重复。
	first, err := store.ListMine(ctx, "u-mine", "", 1)
	if err != nil || len(first) != 1 {
		t.Fatalf("首页: %+v err=%v", first, err)
	}
	cursor := port.EncodeCursor(first[0].ClaimedAt, first[0].ClaimID)
	second, err := store.ListMine(ctx, "u-mine", cursor, 1)
	if err != nil {
		t.Fatalf("翻页: %v", err)
	}
	if len(second) != 1 || second[0].ClaimID != "c-old" {
		t.Fatalf("第二页应为 c-old，实际 %+v", second)
	}
}
