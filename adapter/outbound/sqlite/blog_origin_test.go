package sqlite

// 迁移 0012：收录来源（系统订阅 / 用户申请）是落库事实，不是靠
// claims(status='claimed') 反推的猜测。这里锁住四条写入路径与升级回填，
// 防止「补列时把 origin 加进 Save 的白名单」这类回归把它又抹平。

import (
	"context"
	"path/filepath"
	"testing"

	"blogroam/core/model"
	"blogroam/core/usecase/submission"
)

func originOf(t *testing.T, db *DB, id string) model.BlogOrigin {
	t.Helper()
	var got model.BlogOrigin
	if err := db.Read().QueryRow(`SELECT origin FROM blogs WHERE id = ?`, id).Scan(&got); err != nil {
		t.Fatalf("read origin of %s: %v", id, err)
	}
	return got
}

// 三条「系统订阅」写入路径 + 一条「用户申请」写入路径，且抓取回存不覆盖来源。
func TestBlogOriginWritePaths(t *testing.T) {
	db, repo := openTestDB(t)
	ctx := context.Background()
	now := clk.t.Unix()

	// 0002 开发种子：加列时走默认值，属系统订阅。
	if got := originOf(t, db, "01JDYSEED000000000000000A1"); got != model.BlogOriginCurated {
		t.Fatalf("种子源 origin = %q, want curated", got)
	}

	// 后台手动加源（POST /admin/sources）。
	if err := repo.AddSource(ctx, "admin-src", "后台加的源", "https://admin.invalid/",
		"https://admin.invalid/feed.xml", "", "", now); err != nil {
		t.Fatalf("add source: %v", err)
	}
	if got := originOf(t, db, "admin-src"); got != model.BlogOriginCurated {
		t.Fatalf("后台加源 origin = %q, want curated", got)
	}

	// CLI add-source / 抓取侧 Save：INSERT 不写 origin，仍应落到 curated。
	if err := repo.Save(ctx, mustSource("cli-src", model.BlogStatusNormal)); err != nil {
		t.Fatalf("save cli source: %v", err)
	}
	if got := originOf(t, db, "cli-src"); got != model.BlogOriginCurated {
		t.Fatalf("CLI 加源 origin = %q, want curated", got)
	}

	// 用户申请：审核通过（Approve 单事务）必须写 submitted。
	seedUser(t, db, "applicant")
	ss := NewSubmissionStore(db)
	x := &submission.Submission{
		ID: "apply-1", OwnerEmail: "applicant", BlogName: "我自己申请的",
		SiteURL: "https://applicant.invalid/", FeedURL: "https://applicant.invalid/feed.xml",
		Status: submission.StatusPendingReview, CreatedAt: now,
	}
	if err := ss.Create(ctx, x); err != nil {
		t.Fatalf("create submission: %v", err)
	}
	ok, err := ss.Approve(ctx, x, "admin-1", now)
	if err != nil || !ok {
		t.Fatalf("approve = (%v,%v), want (true,nil)", ok, err)
	}
	var submittedID string
	if err := db.Read().QueryRow(`SELECT id FROM blogs WHERE feed_url = ?`, x.FeedURL).
		Scan(&submittedID); err != nil {
		t.Fatalf("find approved blog: %v", err)
	}
	if got := originOf(t, db, submittedID); got != model.BlogOriginSubmitted {
		t.Fatalf("申请通过 origin = %q, want submitted", got)
	}

	// 关键回归：抓取 / 健康状态机回存同一个博客，不能把 submitted 改回 curated。
	src := mustSource(model.SourceID(submittedID), model.BlogStatusNormal)
	src.FeedURL = x.FeedURL
	if err := repo.Save(ctx, src); err != nil {
		t.Fatalf("save back submitted blog: %v", err)
	}
	if got := originOf(t, db, submittedID); got != model.BlogOriginSubmitted {
		t.Fatalf("抓取回存后 origin = %q, want submitted（Save 不得覆盖来源）", got)
	}

	// 目录投影必须带出来源，且不会被 claimed 混淆：本条通过即已认领，
	// 但系统订阅 + 被认领的博客同样是 claimed=true，靠 origin 才分得开。
	card, err := repo.GetBlog(ctx, model.BlogID(submittedID))
	if err != nil {
		t.Fatalf("get blog: %v", err)
	}
	if card.Blog.Origin != model.BlogOriginSubmitted || !card.Claimed {
		t.Fatalf("目录投影 = origin %q / claimed %v, want submitted / true", card.Blog.Origin, card.Claimed)
	}
}

// 从 0011 升到 0012 时，按 approved 的 submission 一次性推断回填；
// 未匹配的存量行保持 curated，且枚举 CHECK 生效。
func TestBlogOriginBackfillOnUpgrade(t *testing.T) {
	db, _ := openTestDB(t)
	ctx := context.Background()
	dir := filepath.Join("..", "..", "..", "migrations")

	if _, err := db.MigrateDown(ctx, dir, 11); err != nil {
		t.Fatalf("down to 11: %v", err)
	}
	// 回滚到 0011 时 submissions.user_id 有 FK 到 users，显式补一行。
	if _, err := db.Write().Exec(`INSERT INTO users (id, email, display_name, role, status, created_at)
		VALUES ('legacy-owner', 'legacy@example.com', 'Legacy', 'blogger', 'active', 1)`); err != nil {
		t.Fatalf("seed legacy user: %v", err)
	}
	if _, err := db.Write().Exec(`
INSERT INTO submissions (id, user_id, blog_name, site_url, feed_url, status, created_at)
VALUES ('legacy-sub', 'legacy-owner', '存量申请', 'https://legacy.invalid/',
        'https://legacy.invalid/feed.xml', 'approved', 1)`); err != nil {
		t.Fatalf("seed approved submission: %v", err)
	}
	if _, err := db.Write().Exec(`
INSERT INTO blogs (id, name, site_url, feed_url, status, created_at)
VALUES ('legacy-blog', '存量申请', 'https://legacy.invalid/',
        'https://legacy.invalid/feed.xml', 'normal', 1)`); err != nil {
		t.Fatalf("seed legacy blog: %v", err)
	}
	// 改过 feed 的申请：回填会漏标，按脚本注释保持 curated（不二次猜测）。
	if _, err := db.Write().Exec(`
INSERT INTO submissions (id, user_id, blog_name, site_url, feed_url, status, created_at)
VALUES ('moved-sub', 'legacy-owner', '换过 feed', 'https://moved.invalid/',
        'https://moved.invalid/old.xml', 'approved', 1)`); err != nil {
		t.Fatalf("seed moved submission: %v", err)
	}
	if _, err := db.Write().Exec(`
INSERT INTO blogs (id, name, site_url, feed_url, status, created_at)
VALUES ('moved-blog', '换过 feed', 'https://moved.invalid/',
        'https://moved.invalid/new.xml', 'normal', 1)`); err != nil {
		t.Fatalf("seed moved blog: %v", err)
	}

	if _, err := db.MigrateUp(ctx, dir); err != nil {
		t.Fatalf("up to 12: %v", err)
	}
	if got := originOf(t, db, "legacy-blog"); got != model.BlogOriginSubmitted {
		t.Fatalf("存量回填 origin = %q, want submitted", got)
	}
	if got := originOf(t, db, "moved-blog"); got != model.BlogOriginCurated {
		t.Fatalf("feed 已改的存量行 origin = %q, want curated（留给管理员订正）", got)
	}
	if got := originOf(t, db, "01JDYSEED000000000000000A1"); got != model.BlogOriginCurated {
		t.Fatalf("种子源 origin = %q, want curated", got)
	}
	if _, err := db.Write().Exec(`UPDATE blogs SET origin = 'unknown' WHERE id = 'legacy-blog'`); err == nil {
		t.Fatal("origin 的 CHECK 应拒绝枚举外的值")
	}
}
