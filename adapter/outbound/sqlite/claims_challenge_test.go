package sqlite

// ListChallenges（port.ChallengeReader）存储侧测试：抓取筛除验证文章要用它，
// 口径是「该博客用过的全部验证码，不分状态」。凭证一次性、不挪作他用（C-10），
// 所以终态记录里的值同样只可能出现在验证文章里。

import (
	"context"
	"testing"
)

func TestClaimStoreListChallenges(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t)
	store := NewClaimStore(db)

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Write().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("exec: %v\nSQL: %s", err, q)
		}
	}
	mustExec(`INSERT INTO users (id, email, display_name, created_at) VALUES (?, ?, ?, ?)`,
		"u-chal", "chal@example.com", "Chal", 100)
	for _, id := range []string{"b-mine", "b-other"} {
		mustExec(`INSERT INTO blogs (id, name, site_url, feed_url, status, created_at)
			VALUES (?, ?, ?, ?, 'normal', ?)`,
			id, "Blog "+id, "https://"+id+".invalid/", "https://"+id+".invalid/feed.xml", 100)
	}
	// 同一博客的三个状态 + 已放弃的旧凭证都要返回（放弃后旧文章仍不该上首页）。
	mustExec(`INSERT INTO claims (id, blog_id, user_id, method, challenge, status, created_at)
		VALUES ('c-1', 'b-mine', 'u-chal', 'rss_challenge', 'BR-1111', 'revoked', 101),
		       ('c-2', 'b-mine', 'u-chal', 'rss_challenge', 'BR-2222', 'pending', 102),
		       ('c-3', 'b-mine', 'u-chal', 'meta_tag',      'BR-3333', 'claimed', 103),
		       ('c-4', 'b-other', 'u-chal', 'rss_challenge', 'BR-9999', 'claimed', 104)`)

	got, err := store.ListChallenges(ctx, "b-mine")
	if err != nil {
		t.Fatalf("ListChallenges: %v", err)
	}
	want := []string{"BR-1111", "BR-2222", "BR-3333"}
	if len(got) != len(want) {
		t.Fatalf("ListChallenges = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ListChallenges = %v, want 按 created_at 升序 %v", got, want)
		}
	}

	// 没有认领记录的博客：空集而非 error，抓取侧据此完全跳过筛选。
	none, err := store.ListChallenges(ctx, "b-none")
	if err != nil {
		t.Fatalf("ListChallenges 无认领博客: %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("无认领博客应返回空，实际 %v", none)
	}
}
