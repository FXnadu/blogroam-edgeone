package sqlite

// relations_test.go 覆盖 F-14 / 迁移 0006 三态关系表在真实 SQLite 上的语义。
// 重点是两条容易出错的硬约束：
//   - blocked 行绝不能进 follower_count / 关注列表 / 更新流（F-14 §4 隐私口径）；
//   - ClearState 按状态精确删除，取关不能清掉隐藏、取消隐藏也不能清掉关注。
// 使用真实 migrations（openTestDB），不发网络。

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"blogroam/core/model"
	"blogroam/core/usecase/follow"
	"blogroam/core/usecase/relation"
)

// movingClock 让 SetState 能在两次写入间推进 state_changed_at。
type movingClock struct{ t time.Time }

func (c *movingClock) Now() time.Time { return c.t }

func TestRelationStoreThreeStateTransitions(t *testing.T) {
	db, _ := openTestDB(t)
	ctx := context.Background()
	clock := &movingClock{t: time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)}
	repo := NewRepository(db, clock)
	seedUser(t, db, "u1")
	if err := repo.Save(ctx, mustSource("b1", model.BlogStatusNormal)); err != nil {
		t.Fatalf("seed b1: %v", err)
	}

	// 中性 → 关注；重复写入幂等且不刷新时间。
	if changed, err := repo.SetState(ctx, "u1", "b1", relation.StateFollowing); err != nil || !changed {
		t.Fatalf("set following = (%v,%v), want (true,nil)", changed, err)
	}
	if changed, err := repo.SetState(ctx, "u1", "b1", relation.StateFollowing); err != nil || changed {
		t.Fatalf("duplicate set following = (%v,%v), want (false,nil)", changed, err)
	}
	var created, changedAt int64
	if err := db.Read().QueryRow(
		`SELECT created_at, state_changed_at FROM user_blog_states WHERE user_id='u1' AND blog_id='b1'`,
	).Scan(&created, &changedAt); err != nil {
		t.Fatalf("read state row: %v", err)
	}
	if created != clock.t.Unix() || changedAt != clock.t.Unix() {
		t.Fatalf("created_at=%d state_changed_at=%d, want both %d", created, changedAt, clock.t.Unix())
	}

	// 关注 → 隐藏：覆盖 state，保留 created_at，刷新 state_changed_at。
	clock.t = clock.t.Add(time.Hour)
	if changed, err := repo.SetState(ctx, "u1", "b1", relation.StateBlocked); err != nil || !changed {
		t.Fatalf("set blocked = (%v,%v), want (true,nil)", changed, err)
	}
	if st, _ := repo.StateOf(ctx, "u1", "b1"); st != relation.StateBlocked {
		t.Fatalf("state = %s, want blocked", st)
	}
	var created2, changedAt2 int64
	if err := db.Read().QueryRow(
		`SELECT created_at, state_changed_at FROM user_blog_states WHERE user_id='u1' AND blog_id='b1'`,
	).Scan(&created2, &changedAt2); err != nil {
		t.Fatalf("read state row: %v", err)
	}
	if created2 != created || changedAt2 <= changedAt {
		t.Fatalf("created_at=%d (want %d) / state_changed_at=%d (want > %d)",
			created2, created, changedAt2, changedAt)
	}
	if n := countRows(t, db, `SELECT count(*) FROM user_blog_states`); n != 1 {
		t.Fatalf("rows = %d, want 1（C-16 互斥）", n)
	}

	// 取关不能清掉隐藏。
	if changed, err := repo.ClearState(ctx, "u1", "b1", relation.StateFollowing); err != nil || changed {
		t.Fatalf("clear following on blocked = (%v,%v), want (false,nil)", changed, err)
	}
	if st, _ := repo.StateOf(ctx, "u1", "b1"); st != relation.StateBlocked {
		t.Fatalf("state after mismatched clear = %s, want blocked", st)
	}

	// 隐藏 → 关注；取消隐藏不能清掉关注。
	if changed, err := repo.SetState(ctx, "u1", "b1", relation.StateFollowing); err != nil || !changed {
		t.Fatalf("back to following = (%v,%v), want (true,nil)", changed, err)
	}
	if changed, err := repo.ClearState(ctx, "u1", "b1", relation.StateBlocked); err != nil || changed {
		t.Fatalf("clear blocked on following = (%v,%v), want (false,nil)", changed, err)
	}
	if st, _ := repo.StateOf(ctx, "u1", "b1"); st != relation.StateFollowing {
		t.Fatalf("state after mismatched clear = %s, want following", st)
	}
	if changed, err := repo.ClearState(ctx, "u1", "b1", relation.StateFollowing); err != nil || !changed {
		t.Fatalf("clear following = (%v,%v), want (true,nil)", changed, err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM user_blog_states`); n != 0 {
		t.Fatalf("rows after clear = %d, want 0", n)
	}

	// CHECK 约束与外键：非法 state / 不存在的用户 / 博客一律拒绝。
	for _, q := range []string{
		`INSERT INTO user_blog_states (user_id,blog_id,state,created_at,state_changed_at)
VALUES ('u1','b1','bogus',1,1)`,
		`INSERT INTO user_blog_states (user_id,blog_id,state,created_at,state_changed_at)
VALUES ('no-user','b1','blocked',1,1)`,
		`INSERT INTO user_blog_states (user_id,blog_id,state,created_at,state_changed_at)
VALUES ('u1','no-blog','blocked',1,1)`,
	} {
		if _, err := db.Write().Exec(q); err == nil {
			t.Fatalf("invalid row accepted: %s", q)
		}
	}
}

func TestBlockedNeverLeaksIntoFollowSide(t *testing.T) {
	db, repo := openTestDB(t)
	ctx := context.Background()
	for _, u := range []string{"u1", "u2", "u3"} {
		seedUser(t, db, u)
	}
	for _, b := range []string{"b1", "b2"} {
		if err := repo.Save(ctx, mustSource(model.SourceID(b), model.BlogStatusNormal)); err != nil {
			t.Fatalf("seed %s: %v", b, err)
		}
	}
	// u1 / u3 关注 b1，u2 隐藏 b1；u2 关注 b2。
	for _, k := range []struct {
		user, blog string
		state      relation.State
	}{
		{"u1", "b1", relation.StateFollowing},
		{"u3", "b1", relation.StateFollowing},
		{"u2", "b1", relation.StateBlocked},
		{"u2", "b2", relation.StateFollowing},
	} {
		if changed, err := repo.SetState(ctx, model.UserID(k.user), model.BlogID(k.blog), k.state); err != nil || !changed {
			t.Fatalf("set %+v = (%v,%v)", k, changed, err)
		}
	}
	if _, err := repo.UpsertBatch(ctx, []*model.Article{
		mustArticle("b1", "g1", "https://b1/a", clk.t.Unix()-10),
		mustArticle("b2", "g2", "https://b2/a", clk.t.Unix()-5),
	}); err != nil {
		t.Fatalf("seed articles: %v", err)
	}

	// ⚠ 核心口径：blocked 行不计入关注者数（否则泄露「多少人隐藏了我」）。
	if n, err := repo.FollowerCount(ctx, "b1"); err != nil || n != 2 {
		t.Fatalf("FollowerCount(b1) = %d / %v, want 2（u1+u3，不含 u2 的隐藏）", n, err)
	}
	if n, err := repo.CountFollowing(ctx, "u2"); err != nil || n != 1 {
		t.Fatalf("CountFollowing(u2) = %d / %v, want 1（只算 b2）", n, err)
	}
	if n, err := repo.CountState(ctx, "u2", relation.StateBlocked); err != nil || n != 1 {
		t.Fatalf("CountState(u2,blocked) = %d / %v, want 1", n, err)
	}
	if ok, err := repo.IsFollowing(ctx, "u2", "b1"); err != nil || ok {
		t.Fatalf("IsFollowing(u2,b1) = %v / %v, want false", ok, err)
	}
	list, err := repo.ListFollowing(ctx, "u2", follow.PageQuery{Limit: 100})
	if err != nil || len(list) != 1 || list[0].Blog.ID != "b2" {
		t.Fatalf("ListFollowing(u2) = %+v / %v, want only b2", list, err)
	}
	arts, err := repo.FollowingArticles(ctx, "u2", follow.PageQuery{Limit: 100})
	if err != nil || len(arts) != 1 || arts[0].BlogID != "b2" {
		t.Fatalf("FollowingArticles(u2) = %+v / %v, want only b2", arts, err)
	}
	blocked, err := repo.ListBlocked(ctx, "u2")
	if err != nil || len(blocked) != 1 || blocked[0].BlogID != "b1" {
		t.Fatalf("ListBlocked(u2) = %+v / %v, want b1", blocked, err)
	}
	// 反向隔离：u1 的隐藏清单为空。
	if others, err := repo.ListBlocked(ctx, "u1"); err != nil || len(others) != 0 {
		t.Fatalf("ListBlocked(u1) = %+v / %v, want empty", others, err)
	}
}

func TestListBlockedOrderAndOfflineRetained(t *testing.T) {
	db, repo := openTestDB(t)
	ctx := context.Background()
	seedUser(t, db, "u1")
	seedUser(t, db, "u2")
	for _, s := range []struct {
		id     model.SourceID
		status model.BlogStatus
	}{
		{"b1", model.BlogStatusNormal},
		{"b2", model.BlogStatusOffline}, // 下架后关系保留，便于撤销（B-14-E5）
		{"b3", model.BlogStatusNormal},
	} {
		if err := repo.Save(ctx, mustSource(s.id, s.status)); err != nil {
			t.Fatalf("seed %s: %v", s.id, err)
		}
	}
	// 直接写入以控制 state_changed_at：b1 与 b2 同秒，应再按 blog_id 倒序。
	for _, row := range []struct {
		user, blog string
		at         int64
	}{
		{"u1", "b1", 100}, {"u1", "b2", 200}, {"u1", "b3", 200}, {"u2", "b1", 300},
	} {
		if _, err := db.Write().Exec(
			`INSERT INTO user_blog_states (user_id,blog_id,state,created_at,state_changed_at)
VALUES (?,?,'blocked',?,?)`, row.user, row.blog, row.at, row.at); err != nil {
			t.Fatalf("seed blocked %+v: %v", row, err)
		}
	}
	items, err := repo.ListBlocked(ctx, "u1")
	if err != nil {
		t.Fatalf("list blocked: %v", err)
	}
	want := []struct {
		id string
		at int64
	}{
		{"b3", 200}, {"b2", 200}, {"b1", 100},
	}
	if len(items) != len(want) {
		t.Fatalf("items = %+v, want %d rows", items, len(want))
	}
	for i, w := range want {
		if items[i].BlogID != model.BlogID(w.id) || items[i].ChangedAt != w.at {
			t.Errorf("items[%d] = %+v, want {b:%s at:%d}", i, items[i], w.id, w.at)
		}
		if items[i].Name == "" {
			t.Errorf("items[%d].Name is empty（清单需要博客名做撤销入口）", i)
		}
	}
}

func TestMigration0006MigratesFollowsAndDownKeepsOnlyFollowing(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join("..", "..", "..", "migrations")
	db, err := Open(filepath.Join(t.TempDir(), "mig0006.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.MigrateUp(ctx, dir); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	rolled, err := db.MigrateDown(ctx, dir, 5) // 降 0020..0006，回到 0005 的 follows
	if err != nil || len(rolled) != 15 || rolled[0] != 20 || rolled[1] != 19 || rolled[2] != 18 ||
		rolled[3] != 17 || rolled[4] != 16 || rolled[5] != 15 || rolled[6] != 14 || rolled[7] != 13 ||
		rolled[8] != 12 || rolled[9] != 11 || rolled[10] != 10 || rolled[11] != 9 || rolled[12] != 8 ||
		rolled[13] != 7 || rolled[14] != 6 {
		t.Fatalf("down to 5 = %v / %v, want [20 19 18 17 16 15 14 13 12 11 10 9 8 7 6]", rolled, err)
	}
	if _, err := db.Write().Exec(
		`INSERT INTO users (id, github_id, display_name, role, status, created_at)
VALUES ('u1','g1','甲','blogger','active',1)`); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := db.Write().Exec(
		`INSERT INTO blogs (id,name,site_url,feed_url,status,created_at)
VALUES ('b1','测试源','https://e.invalid/','https://e.invalid/f','normal',1)`); err != nil {
		t.Fatalf("seed blog: %v", err)
	}
	if _, err := db.Write().Exec(
		`INSERT INTO follows (user_id,blog_id,created_at) VALUES ('u1','b1',12345)`); err != nil {
		t.Fatalf("seed legacy follow: %v", err)
	}
	applied, err := db.MigrateUp(ctx, dir) // 重新升 0006..0020，存量关注应迁入
	if err != nil || len(applied) != 15 || applied[0] != 6 || applied[1] != 7 || applied[2] != 8 ||
		applied[3] != 9 || applied[4] != 10 || applied[5] != 11 || applied[6] != 12 ||
		applied[7] != 13 || applied[8] != 14 || applied[9] != 15 || applied[10] != 16 ||
		applied[11] != 17 || applied[12] != 18 || applied[13] != 19 || applied[14] != 20 {
		t.Fatalf("up again = %v / %v, want [6 7 8 9 10 11 12 13 14 15 16 17 18 19 20]", applied, err)
	}
	var state string
	var created, changedAt int64
	if err := db.Read().QueryRow(
		`SELECT state,created_at,state_changed_at FROM user_blog_states WHERE user_id='u1'`,
	).Scan(&state, &created, &changedAt); err != nil {
		t.Fatalf("read migrated row: %v", err)
	}
	if state != "following" || created != 12345 || changedAt != 12345 {
		t.Fatalf("migrated = (%s,%d,%d), want (following,12345,12345)", state, created, changedAt)
	}
	if n := countRows(t, db,
		`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='follows'`); n != 0 {
		t.Fatal("follows table should be dropped after 0006")
	}

	// 降级会丢失 blocked 行（X-05 §4 已登记为固有信息损失）：只迁回 following。
	if _, err := db.Write().Exec(
		`INSERT INTO user_blog_states (user_id,blog_id,state,created_at,state_changed_at)
VALUES ('u1','b1','blocked',12345,99999)`); err == nil {
		t.Fatal("duplicate PK should fail; use a second blog instead")
	}
	if _, err := db.Write().Exec(
		`INSERT INTO blogs (id,name,site_url,feed_url,status,created_at)
VALUES ('b2','测试源2','https://f.invalid/','https://f.invalid/f','normal',1)`); err != nil {
		t.Fatalf("seed b2: %v", err)
	}
	if _, err := db.Write().Exec(
		`INSERT INTO user_blog_states (user_id,blog_id,state,created_at,state_changed_at)
VALUES ('u1','b2','blocked',1,1)`); err != nil {
		t.Fatalf("seed blocked: %v", err)
	}
	if _, err := db.MigrateDown(ctx, dir, 5); err != nil {
		t.Fatalf("down 0006 again: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM follows`); n != 1 {
		t.Fatalf("follows after down = %d, want 1（只迁回 following）", n)
	}
}
