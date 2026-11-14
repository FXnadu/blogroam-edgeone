package sqlite

import (
	"context"
	"testing"

	"blogroam/core/model"
)

// T-2.12 / T-2.13 持久化侧：真实迁移 + 临时 SQLite，验证状态机依赖的
// 短 UPDATE 与条件更新（E-07-08）语义，不依赖 fake。

func TestHealthStoreUpdateFeedIsConditional(t *testing.T) {
	ctx := context.Background()
	_, repo := openTestDB(t)

	s := mustSource("health-1", model.BlogStatusAbnormal)
	s.FeedURL = "https://health-1.invalid/old.xml"
	s.PendingFeedURL = "https://health-1.invalid/pending.xml"
	s.ConsecutiveFailures = 9
	s.LastFailureReason = "timeout"
	s.ETag = `"v1"`
	s.LastModified = "Wed, 21 Oct 2015 07:28:00 GMT"
	if err := repo.Save(ctx, s); err != nil {
		t.Fatalf("save: %v", err)
	}

	// 旧值不匹配（并发已有他人改过 feed）：不得覆盖。
	changed, err := repo.UpdateFeed(ctx, s.ID, "https://health-1.invalid/stale.xml",
		"https://health-1.invalid/new.xml", "common_path", clk.t.Unix())
	if err != nil || changed {
		t.Fatalf("旧 feed 不匹配时应返回 false: changed=%v err=%v", changed, err)
	}
	cur, found, err := repo.SourceByID(ctx, s.ID)
	if err != nil || !found {
		t.Fatalf("SourceByID: found=%v err=%v", found, err)
	}
	if cur.FeedURL != s.FeedURL || cur.ETag != `"v1"` {
		t.Fatalf("未命中的 UPDATE 不得改任何字段: %+v", cur)
	}

	// 命中：回 normal、计数清零、清 pending、丢弃旧验证器。
	changed, err = repo.UpdateFeed(ctx, s.ID, s.FeedURL,
		"https://health-1.invalid/new.xml", "homepage_link", clk.t.Unix())
	if err != nil || !changed {
		t.Fatalf("条件更新应命中: changed=%v err=%v", changed, err)
	}
	cur, _, _ = repo.SourceByID(ctx, s.ID)
	if cur.FeedURL != "https://health-1.invalid/new.xml" || cur.Status != model.BlogStatusNormal {
		t.Fatalf("未写入新 feed / 未回 normal: %+v", cur)
	}
	if cur.ConsecutiveFailures != 0 || cur.LastFailureReason != "" || cur.PendingFeedURL != "" {
		t.Fatalf("计数 / 原因 / pending 未清零: %+v", cur)
	}
	if cur.ETag != "" || cur.LastModified != "" {
		t.Fatalf("换 feed 后必须丢弃旧验证器: %+v", cur)
	}
	if cur.DiscoveredFrom != "homepage_link" {
		t.Fatalf("discovered_from 未记录: %q", cur.DiscoveredFrom)
	}
}

func TestHealthStoreListByStatusAndSetStatus(t *testing.T) {
	ctx := context.Background()
	_, repo := openTestDB(t)

	bad := mustSource("health-bad", model.BlogStatusAbnormal)
	if err := repo.Save(ctx, bad); err != nil {
		t.Fatalf("save: %v", err)
	}
	list, err := repo.ListByStatus(ctx, model.BlogStatusAbnormal, 10)
	if err != nil {
		t.Fatalf("ListByStatus: %v", err)
	}
	found := false
	for _, s := range list {
		if s.ID == bad.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("异常源应出现在列表中")
	}
	if err := repo.SetStatus(ctx, bad.ID, model.BlogStatusOffline, clk.t.Unix()); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	cur, ok, _ := repo.SourceByID(ctx, bad.ID)
	if !ok || cur.Status != model.BlogStatusOffline {
		t.Fatalf("下架应只改状态: %+v", cur)
	}
	if err := repo.SetStatus(ctx, "not-exist", model.BlogStatusOffline, clk.t.Unix()); err == nil {
		t.Fatal("不存在的源应返回错误（E-07-07）")
	}
}

func TestHealthStoreOwnerOfClaimedOnly(t *testing.T) {
	ctx := context.Background()
	db, repo := openTestDB(t)

	s := mustSource("health-owner", model.BlogStatusNormal)
	if err := repo.Save(ctx, s); err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, found, err := repo.OwnerOf(ctx, s.ID); err != nil || found {
		t.Fatalf("未认领源不应有收件人: found=%v err=%v", found, err)
	}
	if _, err := db.Write().ExecContext(ctx,
		`INSERT INTO users (id, email, display_name, created_at) VALUES (?, ?, ?, ?)`,
		"u-owner", "owner@example.com", "Owner", clk.t.Unix()); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx,
		`INSERT INTO claims (id, blog_id, user_id, method, challenge, status, created_at)
		 VALUES (?, ?, ?, 'rss_challenge', ?, 'claimed', ?)`,
		"c-owner", s.ID, "u-owner", "challenge-owner", clk.t.Unix()); err != nil {
		t.Fatalf("insert claim: %v", err)
	}
	owner, found, err := repo.OwnerOf(ctx, s.ID)
	if err != nil || !found || owner != "u-owner" {
		t.Fatalf("应返回认领人: owner=%q found=%v err=%v", owner, found, err)
	}

	// 站内提示读写（T-4.6 / F-11）：幂等 + 仅本人可标记已读。
	inbox := NewNotificationStore(db)
	if err := inbox.Put(ctx, "u-owner", "source_unhealthy", string(s.ID), `{}`, clk.t.Unix()); err != nil {
		t.Fatalf("inbox put: %v", err)
	}
	if err := inbox.Put(ctx, "u-owner", "source_unhealthy", string(s.ID), `{}`, clk.t.Unix()); err != nil {
		t.Fatalf("inbox put (重复): %v", err)
	}
	items, unread, err := inbox.List(ctx, "u-owner", 10)
	if err != nil || len(items) != 1 || unread != 1 {
		t.Fatalf("站内提示应幂等且未读=1: len=%d unread=%d err=%v", len(items), unread, err)
	}
	ok, err := inbox.MarkRead(ctx, "somebody-else", items[0].ID, clk.t.Unix())
	if err != nil || ok {
		t.Fatalf("非本人标记已读应返回 false: ok=%v err=%v", ok, err)
	}
	ok, err = inbox.MarkRead(ctx, "u-owner", items[0].ID, clk.t.Unix())
	if err != nil || !ok {
		t.Fatalf("本人标记已读应成功: ok=%v err=%v", ok, err)
	}
}
