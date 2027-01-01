package sqlite

// T-4.x / T-5.1 的 Store 级验证：真实 SQLite + 仓库 migrations（openTestDB
// 见 sqlite_test.go），不发网络。覆盖 C-09 部分唯一索引、Approve 单事务
// 「通过即已认领」+ 幂等、F-08 统计口径、PATCH 白名单无 tags。

import (
	"context"
	"testing"

	"blogroam/core/model"
	"blogroam/core/usecase/claim"
	"blogroam/core/usecase/submission"
)


// seedUser 保留为 no-op：v0.3 去账号后不再有 users 表，owner 直接用邮箱。
// 保留此签名以便其它测试文件无需改动调用点。
func seedUser(t *testing.T, db *DB, id string) {}

func countRows(t *testing.T, db *DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.Read().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

// C-09：同一博客只允许一个 claimed。MarkClaimed 条件更新消费一次；
// 直接插第二条 claimed 也必须被部分唯一索引拒绝。
func TestClaimStoreMarkClaimedSingleOwner(t *testing.T) {
	db, repo := openTestDB(t)
	ctx := context.Background()
	if err := repo.Save(ctx, mustSource("b1", model.BlogStatusNormal)); err != nil {
		t.Fatalf("seed blog: %v", err)
	}
	cs := NewClaimStore(db)
	now := clk.t.Unix()
	mk := func(id, user string, m claim.Method, ch string) *claim.Claim {
		return &claim.Claim{
			ID: id, BlogID: "b1", OwnerEmail: user, Method: m, Challenge: ch,
			Status: claim.StatusPending, CreatedAt: now, LastCheckedAt: now,
		}
	}
	if err := cs.Create(ctx, mk("c1", "u1@example.com", claim.MethodRSSChallenge, "BR-1")); err != nil {
		t.Fatalf("create c1: %v", err)
	}
	if err := cs.Create(ctx, mk("c2", "u2@example.com", claim.MethodMetaTag, "BR-2")); err != nil {
		t.Fatalf("create c2: %v", err)
	}

	ok1, err := cs.MarkClaimed(ctx, "c1", "b1", now)
	if err != nil || !ok1 {
		t.Fatalf("mark c1 claimed = (%v,%v), want (true,nil)", ok1, err)
	}
	ok2, err := cs.MarkClaimed(ctx, "c2", "b1", now)
	if err != nil || ok2 {
		t.Fatalf("mark c2 claimed = (%v,%v), want (false,nil) — C-09", ok2, err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM claims WHERE blog_id='b1' AND status='claimed'`); n != 1 {
		t.Fatalf("claimed 记录数 = %d, want 1", n)
	}
	if _, found, err := cs.ActiveClaim(ctx, "b1"); err != nil || !found {
		t.Fatalf("ActiveClaim = (%v,%v), want found", found, err)
	}

	// 绕过用例直接插第二条 claimed：部分唯一索引兜底必须拒绝。
	_, err = db.Write().Exec(`
INSERT INTO claims (id, blog_id, owner_email, method, challenge, status, created_at)
VALUES ('c3', 'b1', 'u2@example.com', 'rss_challenge', 'BR-3', 'claimed', ?)`, now)
	if err == nil {
		t.Fatal("idx_claims_blog_claimed 应拒绝第二个 claimed")
	}
}

// F-06 §9：Approve 单事务写 blogs + claims(claimed) + status=approved；
// 重复决定幂等（E-06-07 / UC-06-07）。
func TestSubmissionStoreApproveTransactionAndIdempotent(t *testing.T) {
	db, _ := openTestDB(t)
	ctx := context.Background()
	ss := NewSubmissionStore(db)
	x := &submission.Submission{
		ID: "s1", OwnerEmail: "u1@example.com", BlogName: "新博客",
		SiteURL: "https://new.invalid/", FeedURL: "https://new.invalid/feed.xml",
		IconURL: "https://new.invalid/favicon.ico", BlogTags: "技术随笔,Go,前端",
		Status: submission.StatusPendingReview, CreatedAt: clk.t.Unix(),
	}
	if err := ss.Create(ctx, x); err != nil {
		t.Fatalf("create submission: %v", err)
	}
	// C-11：同一 feed_url 在待审期间再来一条 → 部分唯一索引拒绝。
	dupPending := &submission.Submission{
		ID: "s2", OwnerEmail: "u1@example.com", BlogName: "dup",
		SiteURL: x.SiteURL, FeedURL: x.FeedURL, Status: submission.StatusPendingReview,
		CreatedAt: clk.t.Unix(),
	}
	if err := ss.Create(ctx, dupPending); err == nil {
		t.Fatal("idx_submissions_feed_url 应拒绝重复 feed_url（C-11 待审期）")
	}
	ok, err := ss.Approve(ctx, x, "admin-1", clk.t.Unix())
	if err != nil || !ok {
		t.Fatalf("approve = (%v,%v), want (true,nil)", ok, err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM blogs WHERE feed_url=?`, x.FeedURL); n != 1 {
		t.Fatalf("blogs 新增 = %d, want 1", n)
	}
	// 自填标签与网站头像必须随审核事务带进 blogs，不能丢。
	var gotTags, gotIcon string
	if err := db.Read().QueryRow(`SELECT blog_tags, COALESCE(icon_url, '') FROM blogs WHERE feed_url=?`, x.FeedURL).
		Scan(&gotTags, &gotIcon); err != nil {
		t.Fatal(err)
	}
	if gotTags != "技术随笔,Go,前端" {
		t.Fatalf("blogs 标签 = %q, want 技术随笔,Go,前端", gotTags)
	}
	if gotIcon != x.IconURL {
		t.Fatalf("blogs 网站头像 = %q, want %q", gotIcon, x.IconURL)
	}
	if n := countRows(t, db, `SELECT count(*) FROM claims WHERE status='claimed' AND owner_email='u1@example.com'`); n != 1 {
		t.Fatalf("claims(claimed) = %d, want 1（通过即已认领）", n)
	}
	var status string
	if err := db.Read().QueryRow(`SELECT status FROM submissions WHERE id='s1'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != string(submission.StatusApproved) {
		t.Fatalf("submission status = %s, want approved", status)
	}
	// 重复调用整事务不再写 blogs / claims。
	ok2, err := ss.Approve(ctx, x, "admin-2", clk.t.Unix())
	if err != nil || ok2 {
		t.Fatalf("second approve = (%v,%v), want (false,nil)", ok2, err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM blogs WHERE feed_url=?`, x.FeedURL); n != 1 {
		t.Fatalf("重复通过后 blogs = %d, want 1", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM claims WHERE status='claimed' AND owner_email='u1@example.com'`); n != 1 {
		t.Fatalf("重复通过后 claims = %d, want 1", n)
	}
}

// F-08 §4 统计口径：sources=status!=offline、articles=全量、abnormal、claims claimed。
func TestAdminStatsFourMetrics(t *testing.T) {
	db, repo := openTestDB(t)
	ctx := context.Background()
	// 0002 种子：2 条 normal；再加 1 条 abnormal、1 条 offline。
	if err := repo.Save(ctx, mustSource("ab1", model.BlogStatusAbnormal)); err != nil {
		t.Fatalf("seed abnormal: %v", err)
	}
	if err := repo.Save(ctx, mustSource("off1", model.BlogStatusOffline)); err != nil {
		t.Fatalf("seed offline: %v", err)
	}
	// 全量文章 3 条（含窗口外），统计不受前台 30 天限制。
	if _, err := repo.UpsertBatch(ctx, []*model.Article{
		mustArticle("01JDYSEED000000000000000A1", "g1", "https://a/1", clk.t.Unix()),
		mustArticle("01JDYSEED000000000000000A1", "g2", "https://a/2", clk.t.Unix()-100),
		mustArticle("01JDYSEED000000000000000A1", "g3", "https://a/3", clk.t.Unix()-45*24*3600),
	}); err != nil {
		t.Fatalf("seed articles: %v", err)
	}
	if _, err := db.Write().Exec(`
INSERT INTO claims (id, blog_id, owner_email, method, challenge, status, created_at)
VALUES ('c1', '01JDYSEED000000000000000A1', 'u1@example.com', 'rss_challenge', 'BR-x', 'claimed', ?)`, clk.t.Unix()); err != nil {
		t.Fatalf("seed claim: %v", err)
	}
	if _, err := db.Write().Exec(`
INSERT INTO claims (id, blog_id, owner_email, method, challenge, status, created_at)
VALUES ('c2', '01JDYSEED000000000000000A1', 'u1@example.com', 'rss_challenge', 'BR-y', 'pending', ?)`, clk.t.Unix()); err != nil {
		t.Fatalf("seed pending claim: %v", err)
	}

	sources, articles, abnormal, claims, err := repo.Stats(ctx)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if sources != 3 {
		t.Fatalf("sources = %d, want 3（2 种子 + 1 abnormal，offline 不计）", sources)
	}
	if articles != 3 {
		t.Fatalf("articles = %d, want 3（全量）", articles)
	}
	if abnormal != 1 {
		t.Fatalf("abnormal = %d, want 1", abnormal)
	}
	if claims != 1 {
		t.Fatalf("claims = %d, want 1（只算 claimed）", claims)
	}
}

// PATCH 白名单：tags 字段被忽略（绝不写第二份 tag 数据），未知源返回 false。
func TestAdminPatchSourceWhitelistNoTags(t *testing.T) {
	db, repo := openTestDB(t)
	ctx := context.Background()
	if err := repo.Save(ctx, mustSource("b1", model.BlogStatusNormal)); err != nil {
		t.Fatalf("seed blog: %v", err)
	}
	changed, err := repo.PatchSource(ctx, "b1", map[string]any{
		"name": "改后名称", "tags": []string{"偷写的 tag"}, "site_url": "https://b1.invalid/new",
	}, clk.t.Unix())
	if err != nil || !changed {
		t.Fatalf("patch = (%v,%v), want (true,nil)", changed, err)
	}
	var name, site string
	if err := db.Read().QueryRow(`SELECT name, site_url FROM blogs WHERE id='b1'`).Scan(&name, &site); err != nil {
		t.Fatal(err)
	}
	if name != "改后名称" || site != "https://b1.invalid/new" {
		t.Fatalf("白名单列未生效: name=%q site=%q", name, site)
	}
	// 若 tags 被拼进 SQL，会因 blogs 无 tags 列直接报错；PatchSource 成功
	// 即证明非法列被忽略，绝不写第二份 tag 数据（E-08-04）。
	// 空 patch 也要能区分源是否存在。
	changed, err = repo.PatchSource(ctx, "no-such", map[string]any{}, clk.t.Unix())
	if err != nil || changed {
		t.Fatalf("patch missing = (%v,%v), want (false,nil)", changed, err)
	}
}

// AddSource 重复 feed_url 由 C-05 唯一约束兜底；ListSourcesPaged 支持状态过滤。
func TestAdminAddSourceAndListPaged(t *testing.T) {
	_, repo := openTestDB(t)
	ctx := context.Background()
	if err := repo.AddSource(ctx, "b-new", "新源", "https://new.invalid/",
		"https://new.invalid/feed.xml", "", "技术随笔,Go,前端", clk.t.Unix()); err != nil {
		t.Fatalf("add source: %v", err)
	}
	if err := repo.AddSource(ctx, "b-dup", "重复", "https://dup.invalid/",
		"https://new.invalid/feed.xml", "", "", clk.t.Unix()); err == nil {
		t.Fatal("C-05 应拒绝重复 feed_url")
	}
	all, err := repo.ListSourcesPaged(ctx, "", "", 100)
	if err != nil {
		t.Fatalf("list all: %v", err)
	}
	if len(all) != 3 { // 2 种子 + 1 新增
		t.Fatalf("all sources = %d, want 3", len(all))
	}
	ab, err := repo.ListSourcesPaged(ctx, "abnormal", "", 100)
	if err != nil || len(ab) != 0 {
		t.Fatalf("abnormal list = (%d,%v), want 0", len(ab), err)
	}
}
