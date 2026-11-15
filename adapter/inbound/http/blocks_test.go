package httpapi

// blocks_test.go 覆盖 F-14 的入口层契约（X-01 v1.5 §2「隐藏」/ F-14 §6、UC-14）：
// 401 与骨架占位、隐藏 / 撤销幂等、三态互斥与直接跳转、用户隔离、
// 上限 / offline / 不存在的错误映射、用户态响应不进公共缓存。
// 使用 newTestEnv 的真实 SQLite + 真实用例，不发网络。

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"blogroam/adapter/outbound/sqlite"
	"blogroam/core/model"
)

type blockItemResp struct {
	BlogID         string `json:"blog_id"`
	BlogName       string `json:"blog_name"`
	StateChangedAt string `json:"state_changed_at"`
}

type blocksListResp struct {
	Items      []blockItemResp `json:"items"`
	NextCursor *string         `json:"next_cursor"`
	Total      int             `json:"total"`
}

func decodeBlocks(t *testing.T, rec interface{ Result() *http.Response }) blocksListResp {
	t.Helper()
	resp := rec.Result()
	defer resp.Body.Close()
	var body blocksListResp
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode blocks: %v", err)
	}
	return body
}

func decodeBlockState(t *testing.T, rec interface{ Result() *http.Response }) string {
	t.Helper()
	resp := rec.Result()
	defer resp.Body.Close()
	var body struct {
		State string `json:"state"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode block state: %v", err)
	}
	return body.State
}

func TestBlocksEndpointsRequireLogin(t *testing.T) {
	env := newTestEnv(t)
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/blocks"},
		{http.MethodPost, "/api/v1/blocks/b1"},
		{http.MethodDelete, "/api/v1/blocks/b1"},
	} {
		rec := doReq(env.handler, c.method, c.path, "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: status = %d, want 401", c.method, c.path, rec.Code)
		}
		if code := errCode(t, rec); code != "E-04-10" {
			t.Errorf("%s %s: code = %q, want E-04-10", c.method, c.path, code)
		}
	}
	// 骨架 New(Deps{}) 仍走 501 + taskHints（不破坏既有占位口径）。
	skeleton := New(Deps{})
	if rec := doReq(skeleton, http.MethodGet, "/api/v1/blocks", "", nil); rec.Code != http.StatusNotImplemented {
		t.Errorf("skeleton status = %d, want 501", rec.Code)
	}
}

func TestBlockLifecycleAndIsolation(t *testing.T) {
	env := newTestEnv(t)
	u1 := who("u1", "blogger")
	u2 := who("u2", "blogger")

	// 空态：列表包络 {items:[], next_cursor:null, total:0}。
	rec := doReq(env.handler, http.MethodGet, "/api/v1/blocks", "", u1)
	if rec.Code != http.StatusOK {
		t.Fatalf("empty list status = %d", rec.Code)
	}
	empty := decodeBlocks(t, rec)
	if len(empty.Items) != 0 || empty.Total != 0 || empty.NextCursor != nil {
		t.Fatalf("empty list = %+v", empty)
	}

	// 隐藏幂等（UC-14-01）：两次 POST 都是 200 / blocked，只写一行。
	for i := 0; i < 2; i++ {
		rec = doReq(env.handler, http.MethodPost, "/api/v1/blocks/b1", "", u1)
		if rec.Code != http.StatusOK || decodeBlockState(t, rec) != "blocked" {
			t.Fatalf("block #%d = %d / %q", i+1, rec.Code, rec.Body.String())
		}
	}
	rec = doReq(env.handler, http.MethodGet, "/api/v1/blocks", "", u1)
	list := decodeBlocks(t, rec)
	if len(list.Items) != 1 || list.Total != 1 || list.NextCursor != nil {
		t.Fatalf("list = %+v, want one item + null cursor", list)
	}
	if list.Items[0].BlogID != "b1" || list.Items[0].BlogName == "" || list.Items[0].StateChangedAt == "" {
		t.Fatalf("item = %+v（需要博客名与 ISO 时间做撤销入口）", list.Items[0])
	}

	// 用户隔离（UC-14-08）：u2 看不到 u1 的隐藏项。
	rec = doReq(env.handler, http.MethodGet, "/api/v1/blocks", "", u2)
	if other := decodeBlocks(t, rec); len(other.Items) != 0 || other.Total != 0 {
		t.Fatalf("u2 list = %+v, want empty", other)
	}

	// 撤销幂等（UC-14-02）。
	for i := 0; i < 2; i++ {
		rec = doReq(env.handler, http.MethodDelete, "/api/v1/blocks/b1", "", u1)
		if rec.Code != http.StatusOK || decodeBlockState(t, rec) != "neutral" {
			t.Fatalf("unblock #%d = %d / %q", i+1, rec.Code, rec.Body.String())
		}
	}
	if n := countBlocks(t, env.db); n != 0 {
		t.Fatalf("blocked rows = %d, want 0", n)
	}
	rec = doReq(env.handler, http.MethodGet, "/api/v1/blocks", "", u1)
	if list = decodeBlocks(t, rec); list.Total != 0 {
		t.Fatalf("list after unblock = %+v", list)
	}
}

func TestBlockAndFollowingAreMutuallyExclusive(t *testing.T) {
	env := newTestEnv(t)
	u1 := who("u1", "blogger")
	ctx := context.Background()

	// 关注 → 直接隐藏：state 覆盖，关注列表即时移除，无需先取关（B-14-05）。
	if rec := doReq(env.handler, http.MethodPost, "/api/v1/following/b1", "", u1); rec.Code != http.StatusOK {
		t.Fatalf("follow status = %d", rec.Code)
	}
	if rec := doReq(env.handler, http.MethodPost, "/api/v1/blocks/b1", "", u1); rec.Code != http.StatusOK {
		t.Fatalf("block status = %d", rec.Code)
	}
	rec := doReq(env.handler, http.MethodGet, "/api/v1/following", "", u1)
	var fl followingListResp
	if err := json.NewDecoder(rec.Body).Decode(&fl); err != nil {
		t.Fatalf("decode following: %v", err)
	}
	if len(fl.Items) != 0 || fl.Total != 0 {
		t.Fatalf("following after block = %+v, want empty", fl)
	}
	rec = doReq(env.handler, http.MethodGet, "/api/v1/following/b1", "", u1)
	st, _ := decodeFollowStatus(t, rec)
	if st.Following || st.FollowerCount != 0 {
		t.Fatalf("follow status after block = %+v（隐藏数不得计入关注者数）", st)
	}
	rec = doReq(env.handler, http.MethodGet, "/api/v1/blocks", "", u1)
	if list := decodeBlocks(t, rec); list.Total != 1 {
		t.Fatalf("blocks after block = %+v, want 1", list)
	}

	// 隐藏 → 直接关注：隐藏自动解除（B-14-06）。
	if rec := doReq(env.handler, http.MethodPost, "/api/v1/following/b1", "", u1); rec.Code != http.StatusOK {
		t.Fatalf("follow back status = %d", rec.Code)
	}
	rec = doReq(env.handler, http.MethodGet, "/api/v1/blocks", "", u1)
	if list := decodeBlocks(t, rec); list.Total != 0 {
		t.Fatalf("blocks after follow back = %+v, want empty", list)
	}
	// 全过程始终只有一行关系（C-16）。
	var n int
	if err := env.db.Read().QueryRowContext(ctx, `SELECT count(*) FROM user_blog_states`).Scan(&n); err != nil {
		t.Fatalf("count states: %v", err)
	}
	if n != 1 {
		t.Fatalf("user_blog_states rows = %d, want 1", n)
	}
}

func TestBlockErrorsAndBounds(t *testing.T) {
	env := newTestEnv(t)
	u1 := who("u1", "blogger")
	ctx := context.Background()
	repo := sqlite.NewRepository(env.db, t4Clock)

	// 目标不存在 → 404 E-03-01（与 F-13 §6.3 一致，不用 409）。
	rec := doReq(env.handler, http.MethodPost, "/api/v1/blocks/no-such", "", u1)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "E-03-01" {
		t.Fatalf("missing block: status=%d code=%s", rec.Code, errCode(t, rec))
	}

	// offline → 409 E-14-02，且无副作用。
	if err := repo.Save(ctx, &model.Source{
		ID: "b3", Name: "B-b3", SiteURL: "https://b3.invalid/",
		FeedURL: "https://b3.invalid/feed.xml", Status: model.BlogStatusOffline, CreatedAt: t4Clock.Unix(),
	}); err != nil {
		t.Fatalf("seed offline b3: %v", err)
	}
	rec = doReq(env.handler, http.MethodPost, "/api/v1/blocks/b3", "", u1)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "E-14-02" {
		t.Fatalf("offline block: status=%d code=%s", rec.Code, errCode(t, rec))
	}
	if n := countBlocks(t, env.db); n != 0 {
		t.Fatalf("blocked rows after rejection = %d, want 0", n)
	}

	// 上限：BLOCK_MAX_COUNT=2，隐藏 b1 / b2 后第三个拒绝（E-14-01）。
	if err := repo.Save(ctx, &model.Source{
		ID: "b4", Name: "B-b4", SiteURL: "https://b4.invalid/",
		FeedURL: "https://b4.invalid/feed.xml", Status: model.BlogStatusNormal, CreatedAt: t4Clock.Unix(),
	}); err != nil {
		t.Fatalf("seed b4: %v", err)
	}
	for _, b := range []string{"b1", "b2"} {
		if rec := doReq(env.handler, http.MethodPost, "/api/v1/blocks/"+b, "", u1); rec.Code != http.StatusOK {
			t.Fatalf("block %s status = %d", b, rec.Code)
		}
	}
	rec = doReq(env.handler, http.MethodPost, "/api/v1/blocks/b4", "", u1)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "E-14-01" {
		t.Fatalf("over limit: status=%d code=%s", rec.Code, errCode(t, rec))
	}
	if n := countBlocks(t, env.db); n != 2 {
		t.Fatalf("blocked rows = %d, want 2（被拒绝的写入无副作用）", n)
	}

	// 已有隐藏的源在下架后仍可撤销（B-14-09 / B-14-E5）。
	if err := repo.Save(ctx, &model.Source{
		ID: "b1", Name: "B-b1", SiteURL: "https://b1.invalid/",
		FeedURL: "https://b1.invalid/feed.xml", Status: model.BlogStatusOffline, CreatedAt: t4Clock.Unix(),
	}); err != nil {
		t.Fatalf("offline b1: %v", err)
	}
	rec = doReq(env.handler, http.MethodDelete, "/api/v1/blocks/b1", "", u1)
	if rec.Code != http.StatusOK || decodeBlockState(t, rec) != "neutral" {
		t.Fatalf("unblock offline = %d / %q", rec.Code, rec.Body.String())
	}
	// 撤销后腾出额度，但 offline 源仍不能新增隐藏。
	rec = doReq(env.handler, http.MethodPost, "/api/v1/blocks/b3", "", u1)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "E-14-02" {
		t.Fatalf("offline after quota freed: status=%d code=%s", rec.Code, errCode(t, rec))
	}
}

func TestBlocksAreNotCacheable(t *testing.T) {
	// F-12 E-12-06 / UC-14-09：用户态响应误入公共缓存会串号。
	for _, p := range []string{"/api/v1/blocks", "/api/v1/blocks/b1"} {
		if cacheable(p) {
			t.Errorf("%s should not be cacheable", p)
		}
	}
	if !cacheable("/api/v1/feed") {
		t.Error("/api/v1/feed must stay in the public cache whitelist")
	}
}

func countBlocks(t *testing.T, db *sqlite.DB) int {
	t.Helper()
	var n int
	if err := db.Read().QueryRow(`SELECT count(*) FROM user_blog_states WHERE state='blocked'`).Scan(&n); err != nil {
		t.Fatalf("count blocked: %v", err)
	}
	return n
}
