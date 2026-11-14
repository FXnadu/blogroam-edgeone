package sqlite

import (
	"context"
	"testing"

	"blogroam/core/usecase/claim"
)

// T-4.4 存储侧：真实迁移下只复查 claimed 记录，计数 / 清零 / 解除都走短 UPDATE。

func TestClaimReviewStore(t *testing.T) {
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
		"u-review", "review@example.com", "Reviewer", clk.t.Unix())
	mustExec(`INSERT INTO blogs (id, name, site_url, feed_url, status, created_at)
		VALUES (?, ?, ?, ?, 'normal', ?)`,
		"b-review", "Review Blog", "https://review.invalid/", "https://review.invalid/feed.xml", clk.t.Unix())
	mustExec(`INSERT INTO claims (id, blog_id, user_id, method, challenge, status, created_at)
		VALUES (?, ?, ?, 'rss_challenge', ?, 'claimed', ?)`,
		"c-review", "b-review", "u-review", "BR-review", clk.t.Unix())
	mustExec(`INSERT INTO claims (id, blog_id, user_id, method, challenge, status, created_at)
		VALUES (?, ?, ?, 'rss_challenge', ?, 'pending', ?)`,
		"c-pending", "b-review", "u-review", "BR-pending", clk.t.Unix())

	list, err := store.ListClaimed(ctx, 10)
	if err != nil {
		t.Fatalf("ListClaimed: %v", err)
	}
	if len(list) != 1 || list[0].ID != "c-review" {
		t.Fatalf("只应返回 claimed 记录，实际 %+v", list)
	}

	// 连续缺失：前两次不达阈值，第三次达阈值。
	for i := 1; i <= 3; i++ {
		hit, err := store.RecordReviewMiss(ctx, "c-review", claim.DefaultReviewMissThreshold, clk.t.Unix())
		if err != nil {
			t.Fatalf("RecordReviewMiss #%d: %v", i, err)
		}
		if (i == 3) != hit {
			t.Fatalf("第 %d 次缺失达阈值 = %v", i, hit)
		}
	}
	got, found, err := store.Get(ctx, "c-review")
	if err != nil || !found || got.ConsecutiveMisses != 3 {
		t.Fatalf("计数未落库: %+v found=%v err=%v", got, found, err)
	}

	// 验证码重新出现 → 清零，且不解除。
	if err := store.ClearReviewMisses(ctx, "c-review", clk.t.Unix()); err != nil {
		t.Fatalf("ClearReviewMisses: %v", err)
	}
	got, _, _ = store.Get(ctx, "c-review")
	if got.ConsecutiveMisses != 0 || got.Status != claim.StatusClaimed {
		t.Fatalf("清零后状态异常: %+v", got)
	}

	// 解除：保留记录、只改状态；pending 记录不受影响。
	changed, err := store.SetRevoked(ctx, "c-review", clk.t.Unix())
	if err != nil || !changed {
		t.Fatalf("SetRevoked: changed=%v err=%v", changed, err)
	}
	got, _, _ = store.Get(ctx, "c-review")
	if got.Status != claim.StatusRevoked || got.RevokedAt == 0 {
		t.Fatalf("解除后应保留记录并写 revoked_at: %+v", got)
	}
	list, _ = store.ListClaimed(ctx, 10)
	if len(list) != 0 {
		t.Fatalf("解除后不应再出现在复查列表: %+v", list)
	}
	pending, found, _ := store.Get(ctx, "c-pending")
	if !found || pending.Status != claim.StatusPending || pending.ConsecutiveMisses != 0 {
		t.Fatalf("pending 记录不应被复查计数影响: %+v", pending)
	}
}
