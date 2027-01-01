package sqlite

// 入驻归属验证的 Store 级验证（F-06 v0.5 / 迁移 0018 / X-02 C-19）：
// 真实 SQLite + 仓库 migrations，不发网络。覆盖凭证签发与 C-10 唯一、
// 状态迁移的条件更新幂等、C-11 把待验证归属计入占用、以及 Approve 复用
// **真实**凭证（否则 F-05 定期复查会把入驻博客全部踢出认领态）。

import (
	"context"
	"testing"

	"blogroam/core/usecase/claim"
	"blogroam/core/usecase/submission"
)

func TestSubmissionStoreIssueAndVerifyOwnership(t *testing.T) {
	db, _ := openTestDB(t)
	ctx := context.Background()
	seedUser(t, db, "u1")
	ss := NewSubmissionStore(db)
	now := clk.t.Unix()

	x := &submission.Submission{
		ID: "s-own", OwnerEmail: "u1", BlogName: "归属测试",
		SiteURL: "https://own.invalid/", FeedURL: "https://own.invalid/feed.xml",
		Status: submission.StatusPendingOwnership, CreatedAt: now,
	}
	if err := ss.Create(ctx, x); err != nil {
		t.Fatalf("create: %v", err)
	}

	// 未签发时三列都应为 NULL，Get 读出零值。
	got, found, err := ss.Get(ctx, x.ID)
	if err != nil || !found {
		t.Fatalf("get = (%v,%v)", found, err)
	}
	if got.Challenge != "" || got.ChallengeMethod != "" || got.OwnershipVerifiedAt != 0 {
		t.Fatalf("未签发即有值: %+v", got)
	}

	if ok, err := ss.SetChallenge(ctx, x.ID, submission.MethodRSSChallenge, "BR-token-1"); err != nil || !ok {
		t.Fatalf("SetChallenge = (%v,%v)", ok, err)
	}
	got, _, _ = ss.Get(ctx, x.ID)
	if got.Challenge != "BR-token-1" || got.ChallengeMethod != submission.MethodRSSChallenge {
		t.Fatalf("凭证未落库: %+v", got)
	}
	// C-10：同一个 token 不能挂到两条申请上。
	other := &submission.Submission{
		ID: "s-own-2", OwnerEmail: "u1", BlogName: "重复凭证",
		SiteURL: "https://own2.invalid/", FeedURL: "https://own2.invalid/feed.xml",
		Status: submission.StatusPendingOwnership, Challenge: "BR-token-1", CreatedAt: now,
	}
	if err := ss.Create(ctx, other); err == nil {
		t.Fatal("idx_submissions_challenge 应拒绝重复 challenge（C-10）")
	}

	// 换方式重新签发：旧 token 腾出，状态仍是待验证归属。
	if ok, err := ss.SetChallenge(ctx, x.ID, submission.MethodMetaTag, "BR-token-2"); err != nil || !ok {
		t.Fatalf("轮换凭证 = (%v,%v)", ok, err)
	}

	if ok, err := ss.MarkOwnershipVerified(ctx, x.ID, now+5); err != nil || !ok {
		t.Fatalf("MarkOwnershipVerified = (%v,%v)", ok, err)
	}
	got, _, _ = ss.Get(ctx, x.ID)
	if got.Status != submission.StatusPendingReview || got.OwnershipVerifiedAt != now+5 {
		t.Fatalf("入队后状态/时间 = %s / %d", got.Status, got.OwnershipVerifiedAt)
	}
	// 凭证与方式保留，供后台回看是怎么验的。
	if got.Challenge != "BR-token-2" || got.ChallengeMethod != submission.MethodMetaTag {
		t.Fatalf("入队后凭证丢失: %+v", got)
	}
	// 幂等：已入队不能再标已验证，也不能再改签凭证。
	if ok, err := ss.MarkOwnershipVerified(ctx, x.ID, now+9); err != nil || ok {
		t.Fatalf("重复标记已验证 = (%v,%v), want false", ok, err)
	}
	if ok, err := ss.SetChallenge(ctx, x.ID, submission.MethodRSSChallenge, "BR-token-3"); err != nil || ok {
		t.Fatalf("入队后签发凭证 = (%v,%v), want false", ok, err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM submissions WHERE id='s-own' AND challenge='BR-token-2'`); n != 1 {
		t.Fatalf("被拒绝的签发不应改库, rows=%d", n)
	}
}

// Approve 必须把申请人**真实放置过**的凭证与方式带进 claims：F-05 定期复查
// 比对的就是这一串，写合成值会让每个入驻博客在连续缺失达阈值后被解除认领。
func TestSubmissionStoreApproveReusesRealChallenge(t *testing.T) {
	db, _ := openTestDB(t)
	ctx := context.Background()
	seedUser(t, db, "u1")
	ss := NewSubmissionStore(db)
	now := clk.t.Unix()

	x := &submission.Submission{
		ID: "s-real", OwnerEmail: "u1", BlogName: "真实凭证",
		SiteURL: "https://real.invalid/", FeedURL: "https://real.invalid/feed.xml",
		Status:          submission.StatusPendingReview,
		ChallengeMethod: submission.MethodMetaTag, Challenge: "BR-real-token",
		OwnershipVerifiedAt: now, CreatedAt: now,
	}
	if err := ss.Create(ctx, x); err != nil {
		t.Fatalf("create: %v", err)
	}
	if ok, err := ss.Approve(ctx, x, "admin-1", now); err != nil || !ok {
		t.Fatalf("approve = (%v,%v)", ok, err)
	}

	var method, token, status string
	if err := db.Read().QueryRow(`SELECT method, challenge, status FROM claims WHERE owner_email='u1'`).
		Scan(&method, &token, &status); err != nil {
		t.Fatal(err)
	}
	if status != string(claim.StatusClaimed) {
		t.Fatalf("claims.status = %s, want claimed", status)
	}
	if method != submission.MethodMetaTag || token != "BR-real-token" {
		t.Fatalf("claims 凭证 = %s/%q, want meta_tag/BR-real-token（须与博主真实放置一致）", method, token)
	}

	// 历史行没有凭证：回落合成值，保证 C-10 唯一约束下仍能收录。
	legacy := &submission.Submission{
		ID: "s-legacy", OwnerEmail: "u1", BlogName: "历史申请",
		SiteURL: "https://legacy.invalid/", FeedURL: "https://legacy.invalid/feed.xml",
		Status: submission.StatusPendingReview, CreatedAt: now,
	}
	if err := ss.Create(ctx, legacy); err != nil {
		t.Fatalf("create legacy: %v", err)
	}
	if ok, err := ss.Approve(ctx, legacy, "admin-1", now); err != nil || !ok {
		t.Fatalf("approve legacy = (%v,%v)", ok, err)
	}
	var legacyMethod, legacyToken string
	if err := db.Read().QueryRow(`SELECT method, challenge FROM claims WHERE owner_email='u1' AND challenge LIKE 'SUB-%'`).
		Scan(&legacyMethod, &legacyToken); err != nil {
		t.Fatalf("历史行应回落合成凭证: %v", err)
	}
	if legacyMethod != submission.MethodRSSChallenge || legacyToken == "" {
		t.Fatalf("合成凭证 = %s/%q", legacyMethod, legacyToken)
	}
}

// C-11 读侧：待验证归属的申请同样占用 feed_url，否则第二条同 feed 申请会
// 撞上部分唯一索引、以 500 而非 E-06-05 返回。
func TestSubmissionFeedTakenCountsPendingOwnership(t *testing.T) {
	db, _ := openTestDB(t)
	ctx := context.Background()
	seedUser(t, db, "u1")
	ss := NewSubmissionStore(db)
	const feed = "https://dup.invalid/feed.xml"

	x := &submission.Submission{
		ID: "s-dup", OwnerEmail: "u1", BlogName: "占位",
		SiteURL: "https://dup.invalid/", FeedURL: feed,
		Status: submission.StatusPendingOwnership, CreatedAt: clk.t.Unix(),
	}
	if err := ss.Create(ctx, x); err != nil {
		t.Fatalf("create: %v", err)
	}
	taken, err := ss.FeedTaken(ctx, feed, "")
	if err != nil || !taken {
		t.Fatalf("FeedTaken(pending_ownership) = (%v,%v), want true", taken, err)
	}
	// 排除自身：重提自己的 feed 不算被占。
	if taken, err := ss.FeedTaken(ctx, feed, x.ID); err != nil || taken {
		t.Fatalf("FeedTaken(exclude 自身) = (%v,%v), want false", taken, err)
	}
	// 已驳回的申请释放 feed_url。
	if ok, err := ss.SetRejected(ctx, x.ID, "不收录", "admin-1", clk.t.Unix()); err != nil || !ok {
		t.Fatalf("set rejected = (%v,%v)", ok, err)
	}
	if taken, err := ss.FeedTaken(ctx, feed, ""); err != nil || taken {
		t.Fatalf("驳回后 FeedTaken = (%v,%v), want false", taken, err)
	}
}
