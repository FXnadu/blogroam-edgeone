package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"blogroam/core/model"
)

// T-2.9 剩余：迁移 0003 的 etag / last_modified 可持久化、可回滚，
// 且 Save 不把验证器冲掉（跨轮条件请求的前提）。
func TestFeedValidatorsRoundTrip(t *testing.T) {
	ctx := context.Background()
	_, repo := openTestDB(t)

	s := mustSource("val-1", model.BlogStatusNormal)
	s.ETag = `"v1"`
	s.LastModified = "Wed, 21 Oct 2015 07:28:00 GMT"
	if err := repo.Save(ctx, s); err != nil {
		t.Fatalf("save: %v", err)
	}
	// 0002 种子里有 2 个源，按 id 精确取本测试源。
	readBack := func() *model.Source {
		t.Helper()
		due, err := repo.ListDue(ctx, clk.t, 100)
		if err != nil {
			t.Fatalf("list due: %v", err)
		}
		for _, src := range due {
			if src.ID == s.ID {
				return src
			}
		}
		t.Fatalf("未读回测试源 %s", s.ID)
		return nil
	}
	if got := readBack(); got.ETag != `"v1"` || got.LastModified != s.LastModified {
		t.Fatalf("验证器未随 Source 读出: %+v", got)
	}

	if err := repo.SaveValidators(ctx, s.ID, `"v2"`, "Thu, 22 Oct 2015 07:28:00 GMT"); err != nil {
		t.Fatalf("save validators: %v", err)
	}
	if got := readBack(); got.ETag != `"v2"` || got.LastModified != "Thu, 22 Oct 2015 07:28:00 GMT" {
		t.Fatalf("验证器回填失败: %+v", got)
	}

	// Save 的 upsert 也带验证器列（crawl 成功记账走 Save），不得写空。
	got := readBack()
	got.ConsecutiveFailures = 2
	if err := repo.Save(ctx, got); err != nil {
		t.Fatalf("save with validators: %v", err)
	}
	if got = readBack(); got.ETag != `"v2"` || got.ConsecutiveFailures != 2 {
		t.Fatalf("Save 冲掉了验证器或失败计数: %+v", got)
	}
}

func TestFeedValidatorsMigrationReversible(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join("..", "..", "..", "migrations")
	db, err := Open(filepath.Join(t.TempDir(), "mig.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.MigrateUp(ctx, dir); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	if !hasColumn(t, db, "etag") || !hasColumn(t, db, "last_modified") {
		t.Fatal("0003 未加上验证器列")
	}
	rolled, err := db.MigrateDown(ctx, dir, 2)
	if err != nil {
		t.Fatalf("migrate down: %v", err)
	}
	// 0022 加入后，回滚到版本 2 会依次降 0022 / 0021 / ... / 0003（共 20 个）。
	want := make([]int, 20)
	for i := range want {
		want[i] = 22 - i
	}
	if len(rolled) != len(want) {
		t.Fatalf("应回滚 20 个，实际 %d: %v", len(rolled), rolled)
	}
	for i := range want {
		if rolled[i] != want[i] {
			t.Fatalf("应回滚 0022..0003，实际 %v", rolled)
		}
	}
	if hasColumn(t, db, "etag") || hasColumn(t, db, "last_modified") {
		t.Fatal("down 未移除验证器列")
	}
	if applied, err := db.MigrateUp(ctx, dir); err != nil || len(applied) != 20 {
		t.Fatalf("重复 up 不幂等: %v %v", applied, err)
	}
}

func hasColumn(t *testing.T, db *DB, name string) bool {
	t.Helper()
	rows, err := db.Read().Query(`PRAGMA table_info(blogs)`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var col, typ string
		var dflt any
		if err := rows.Scan(&cid, &col, &typ, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		if col == name {
			return true
		}
	}
	return false
}
