package sqlite

import (
	"context"
	"testing"

	"blogroam/core/model"
)

// 迁移 0009：公开编号（类 QQ 号）回填 + 分配规则。
func TestBlogNoBackfillAndAllocation(t *testing.T) {
	db, repo := openTestDB(t)
	ctx := context.Background()

	// 种子数据（0002）应被回填成 1001、1002，且计数器对齐最大值。
	var seeds, distinct int
	if err := db.Read().QueryRowContext(ctx,
		`SELECT count(*), count(DISTINCT no) FROM blogs WHERE no IS NOT NULL`).Scan(&seeds, &distinct); err != nil {
		t.Fatalf("count seeds: %v", err)
	}
	if seeds != 2 || distinct != 2 {
		t.Fatalf("种子回填 = %d 条 / %d 个编号，want 2 / 2", seeds, distinct)
	}
	var next int64
	if err := db.Read().QueryRowContext(ctx,
		`SELECT value FROM counters WHERE name = 'blog_no'`).Scan(&next); err != nil {
		t.Fatalf("read counter: %v", err)
	}
	if next != 1002 {
		t.Fatalf("计数器 = %d, want 1002", next)
	}

	// 首次 Save 分配编号；重复 Save（抓取 / 健康回存）不重新取号。
	src := mustSource("01JBLOGNO0000000000000001", model.BlogStatusNormal)
	blogID := model.BlogID(src.ID)
	if err := repo.Save(ctx, src); err != nil {
		t.Fatalf("save: %v", err)
	}
	var no int64
	if err := db.Read().QueryRowContext(ctx,
		`SELECT no FROM blogs WHERE id = ?`, src.ID).Scan(&no); err != nil {
		t.Fatalf("read no: %v", err)
	}
	if no != 1003 {
		t.Fatalf("首次 Save 编号 = %d, want 1003", no)
	}
	if err := repo.Save(ctx, src); err != nil {
		t.Fatalf("save again: %v", err)
	}
	if err := db.Read().QueryRowContext(ctx,
		`SELECT no FROM blogs WHERE id = ?`, src.ID).Scan(&no); err != nil || no != 1003 {
		t.Fatalf("重复 Save 后编号 = %d / %v, want 1003", no, err)
	}

	// AddSource 也走同一计数器，编号连续不复用。
	if err := repo.AddSource(ctx, "01JBLOGNO0000000000000002", "admin", "https://a.invalid/",
		"https://a.invalid/feed.xml", "", "", "", clk.t.Unix()); err != nil {
		t.Fatalf("add source: %v", err)
	}
	card, err := repo.GetBlogByNo(ctx, 1004)
	if err != nil || card.Blog.ID != "01JBLOGNO0000000000000002" {
		t.Fatalf("GetBlogByNo(1004) = %+v / %v", card, err)
	}
	nos, err := repo.NosOf(ctx, []model.BlogID{blogID, card.Blog.ID})
	if err != nil || nos[blogID] != 1003 || nos[card.Blog.ID] != 1004 {
		t.Fatalf("NosOf = %v / %v, want 1003 / 1004", nos, err)
	}
}
