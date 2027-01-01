package httpapi

// T-4.x / T-5.1 的入口层验证：真实 SQLite（仓库 migrations）+ 真实用例 /
// 通知入队，外呼侧（自动检查 / 认领验证 / feed 验证）用 fake，不发网络。
// v0.3 去账号：身份由邮箱一次性令牌证明，doReq 每次按 who() 现场签发一枚令牌
// 放入 X-Email-Token，覆盖 401 / 403、管理端白名单、归属校验、审核决定与包络。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"blogroam/adapter/outbound/sqlite"
	"blogroam/core/model"
	"blogroam/core/port"
	"blogroam/core/usecase/claim"
	"blogroam/core/usecase/directory"
	"blogroam/core/usecase/emailapply"
	"blogroam/core/usecase/feedback"
	"blogroam/core/usecase/health"
	"blogroam/core/usecase/identity"
	"blogroam/core/usecase/notify"
	"blogroam/core/usecase/submission"
	"blogroam/platform/idgen"
)

type fixedClock struct{ t time.Time }

func (c fixedClock) Now() time.Time { return c.t }
func (c fixedClock) Unix() int64    { return c.t.Unix() }

var t4Clock = fixedClock{time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)}

// ---- 外呼侧 fake（不发网络）----

type fakeVerifier struct {
	hit bool
	err error
}

func (v *fakeVerifier) VerifyChallenge(_ context.Context, _, _, _ string) (bool, error) {
	return v.hit, v.err
}

// VerifyOwnership 让同一个 fake 同时满足认领与入驻两条链路的归属校验端口。
func (v *fakeVerifier) VerifyOwnership(_ context.Context, _, _, _, _ string) (bool, error) {
	return v.hit, v.err
}

type fakeFeedChecker struct {
	res port.FeedCheckResult
	err error
}

func (f *fakeFeedChecker) Check(_ context.Context, _, _ string) (port.FeedCheckResult, error) {
	return f.res, f.err
}

type fakeDiscoverer struct{ verify bool }

func (d *fakeDiscoverer) Candidates(_ context.Context, _ *model.Source) ([]port.FeedCandidate, error) {
	return nil, nil
}
func (d *fakeDiscoverer) VerifyFeed(_ context.Context, _ string) (bool, error) {
	return d.verify, nil
}

var _ claim.ChallengeVerifier = (*fakeVerifier)(nil)
var _ submission.ChallengeVerifier = (*fakeVerifier)(nil)
var _ submission.FeedChecker = (*fakeFeedChecker)(nil)
var _ health.FeedDiscoverer = (*fakeDiscoverer)(nil)

// ---- 测试装配 ----

type testEnv struct {
	handler  http.Handler
	db       *sqlite.DB
	ident    *identity.UseCase
	checker  *fakeFeedChecker
	verifier *fakeVerifier
	disc     *fakeDiscoverer
}

func passingCheck() port.FeedCheckResult {
	// NormalizedFeed 留空 = 检查器不改写 feed 地址：站点与 Feed 因此始终同域，
	// 不会被 F-06 v0.5 的「同主域名」校验判成 E-06-12。
	return port.FeedCheckResult{
		SiteReachable: true, FeedParseable: true, ArticleCount: 3,
	}
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.MigrateUp(ctx, filepath.Join("..", "..", "..", "migrations")); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	repo := sqlite.NewRepository(db, t4Clock)

	seedBlog := func(id, feed string) {
		if err := repo.Save(ctx, &model.Source{
			ID: model.SourceID(id), Name: "B-" + id,
			SiteURL: "https://" + id + ".invalid/", FeedURL: feed,
			Status: model.BlogStatusNormal, CreatedAt: t4Clock.Unix(),
		}); err != nil {
			t.Fatalf("seed blog %s: %v", id, err)
		}
	}
	seedBlog("b1", "https://b1.invalid/feed.xml")
	seedBlog("b2", "https://b2.invalid/feed.xml")
	now := t4Clock.Unix()
	// b1 已被 u1@example.com 认领（OwnerOf / 改资料 / feed 自改的归属依据）。
	if _, err := db.Write().Exec(`
INSERT INTO claims (id, blog_id, owner_email, method, challenge, status, created_at)
VALUES ('c-owned', 'b1', 'u1@example.com', 'rss_challenge', 'BR-owned', 'claimed', ?)`, now); err != nil {
		t.Fatalf("seed owner claim: %v", err)
	}
	// 待审入驻 / 待人工兜底认领。
	// 待审行按 F-06 v0.5 必须已验归属（pending_review 只从 pending_ownership 迁入）。
	if _, err := db.Write().Exec(`
INSERT INTO submissions (id, owner_email, blog_name, site_url, feed_url, status, created_at,
	challenge_method, challenge, ownership_verified_at)
VALUES ('s-pending', 'u2@example.com', '待审博客', 'https://x.invalid/', 'https://x.invalid/feed.xml', 'pending_review', ?,
	'rss_challenge', 'BR-seeded-s-pending', ?)`, now, now); err != nil {
		t.Fatalf("seed submission: %v", err)
	}
	if _, err := db.Write().Exec(`
INSERT INTO claims (id, blog_id, owner_email, method, challenge, status, created_at)
VALUES ('c-pending', 'b2', 'u2@example.com', 'meta_tag', 'BR-pending', 'pending', ?)`, now); err != nil {
		t.Fatalf("seed pending claim: %v", err)
	}

	checker := &fakeFeedChecker{res: passingCheck()}
	verifier := &fakeVerifier{hit: true}
	disc := &fakeDiscoverer{verify: true}

	outboxStore := sqlite.NewOutboxStore(db, t4Clock)
	notifyUC := notify.New(outboxStore, t4Clock)
	identUC := identity.New(sqlite.NewTokenStore(db), notifyUC,
		[]string{"admin1@example.com"}, 15*time.Minute, "https://blogroam.example", t4Clock)
	claimUC := claim.New(sqlite.NewClaimStore(db), verifier, notifyUC, idgen.New, t4Clock)
	subUC := submission.New(sqlite.NewSubmissionStore(db), checker, verifier, notifyUC, idgen.New, t4Clock)
	healthUC := health.New(repo, notifyUC, nil, disc, 5, t4Clock)
	dirUC := directory.New(repo)
	// F-15：走真实 notifyUC + OutboxStore，HTTP 测试能直接查库确认落了几条
	// bug_report，不必再 mock 一层。收件人固定值仅为测试注入（生产取 cfg.FeedbackTo）。
	feedbackUC := feedback.New(notifyUC, "hello@blogroam.com", idgen.New, t4Clock)
	emailApplyUC := emailapply.New(notifyUC, "hello@blogroam.com", idgen.New, t4Clock)

	deps := Deps{
		Options:     DefaultOptions(),
		Directory:   dirUC,
		Identity:    identUC,
		Claims:      claimUC,
		Submissions: subUC,
		Health:      healthUC,
		Admin:       repo,
		FeedCheck:   checker,
		Clock:       t4Clock,
		Feedback:    feedbackUC,
		EmailApply:  emailApplyUC,
	}
	return &testEnv{handler: New(deps), db: db, ident: identUC,
		checker: checker, verifier: verifier, disc: disc}
}

// who 把旧测试的 id/role 组合映射到 v0.3 的邮箱身份；admin 角色要求
// 邮箱在 ADMIN_EMAILS 白名单内（见 newTestEnv）。
func who(id, role string) *model.Identity {
	return &model.Identity{Email: id + "@example.com", IsAdmin: role == "admin"}
}

// doReq 每次请求现场签发一枚一次性令牌（用后即焚），模拟前端携带 X-Email-Token。
func doReq(env *testEnv, method, path, body string, p *model.Identity) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if p != nil {
		purpose := model.PurposeVerifyEmail
		if p.IsAdmin {
			purpose = model.PurposeAdmin
		}
		plain, _, err := env.ident.Issue(context.Background(), p.Email, purpose, "", "/")
		if err != nil {
			panic("doReq: issue token: " + err.Error())
		}
		req.Header.Set(emailTokenHeader, plain)
	}
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	return rec
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var b errorBody
	if err := json.NewDecoder(rec.Body).Decode(&b); err != nil {
		t.Fatalf("decode error body: %v (status %d body %q)", err, rec.Code, rec.Body.String())
	}
	return b.Error.Code
}

// ---- 无令牌 401（E-04-08）/ 骨架占位不受影响 ----
// 注意：POST /api/v1/submissions 在 v0.3 也要求邮箱令牌，
// 无令牌提交被拒，见 TestSubmissionRequiresEmailToken。

func TestWriteEndpointsRequireLogin(t *testing.T) {
	env := newTestEnv(t)
	cases := []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/submissions/mine", ""},
		{http.MethodPost, "/api/v1/claims", `{"blog_id":"b2","method":"rss_challenge"}`},
		{http.MethodPatch, "/api/v1/blogs/b1", `{"name":"x"}`},
		{http.MethodPatch, "/api/v1/blogs/b1/feed", `{"feed_url":"https://b1.invalid/f.xml"}`},
		{http.MethodGet, "/api/v1/admin/stats", ""},
	}
	for _, c := range cases {
		rec := doReq(env, c.method, c.path, c.body, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: status = %d, want 401", c.method, c.path, rec.Code)
		}
		if code := errCode(t, rec); code != "E-04-08" {
			t.Errorf("%s %s: code = %q, want E-04-08", c.method, c.path, code)
		}
	}
	// 骨架 New(Deps{}) 仍返回 501 占位（既有 server_test.go 口径）。
	if rec := doReq(&testEnv{handler: New(Deps{})}, http.MethodGet, "/api/v1/admin/stats", "", nil); rec.Code != http.StatusNotImplemented {
		t.Errorf("skeleton status = %d, want 501", rec.Code)
	}
}

// ---- admin role 校验（E-08-01）/ 越权 403 ----

func TestAdminRoleAndOwnershipForbidden(t *testing.T) {
	env := newTestEnv(t)
	// 非 admin 访问管理端 → 403。
	for _, c := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/admin/stats", ""},
		{http.MethodGet, "/api/v1/admin/queues?type=submission", ""},
		{http.MethodPost, "/api/v1/admin/sources", ""},
		{http.MethodPost, "/api/v1/admin/submissions/s-pending/decide", `{"approve":true}`},
		{http.MethodPost, "/api/v1/claims/c-pending/decide", `{"approve":true}`},
	} {
		rec := doReq(env, c.method, c.path, c.body, who("u1", "blogger"))
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s %s: status = %d, want 403", c.method, c.path, rec.Code)
		}
		if code := errCode(t, rec); code != "E-08-01" {
			t.Errorf("%s %s: code = %q, want E-08-01", c.method, c.path, code)
		}
	}
	// 改资料 / 改 feed：非认领人 → 403 E-07-01。
	for _, path := range []string{"/api/v1/blogs/b1", "/api/v1/blogs/b1/feed"} {
		rec := doReq(env, http.MethodPatch, path, `{"name":"x"}`, who("u2", "blogger"))
		code := errCode(t, rec)
		if rec.Code != http.StatusForbidden || code != "E-07-01" {
			t.Errorf("PATCH %s: status=%d code=%s, want 403 E-07-01", path, rec.Code, code)
		}
	}
}

// ---- 管理端端点形状（F-08 / X-01 §1.1）----

func TestAdminEndpointsShape(t *testing.T) {
	env := newTestEnv(t)
	admin := who("admin1", "admin")

	// stats：四项口径直接对象。
	rec := doReq(env, http.MethodGet, "/api/v1/admin/stats", "", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("stats status = %d", rec.Code)
	}
	var stats map[string]int64
	_ = json.NewDecoder(rec.Body).Decode(&stats)
	for _, k := range []string{"sources", "articles", "abnormal", "claims"} {
		if _, ok := stats[k]; !ok {
			t.Fatalf("stats 缺字段 %q: %v", k, stats)
		}
	}

	// queues：通用包络 + 冻结字段。
	for _, tc := range []struct{ typ, wantField string }{
		{"submission", "blog_name"},
		{"claim", "challenge"},
	} {
		rec := doReq(env, http.MethodGet, "/api/v1/admin/queues?type="+tc.typ, "", admin)
		if rec.Code != http.StatusOK {
			t.Fatalf("queues %s status = %d", tc.typ, rec.Code)
		}
		var page struct {
			Items      []map[string]any `json:"items"`
			NextCursor *string          `json:"next_cursor"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&page); err != nil {
			t.Fatalf("decode queues %s: %v", tc.typ, err)
		}
		if len(page.Items) == 0 {
			t.Fatalf("queues %s items 为空，种子数据应出现", tc.typ)
		}
		if _, ok := page.Items[0][tc.wantField]; !ok {
			t.Fatalf("queues %s 条目缺字段 %q: %v", tc.typ, tc.wantField, page.Items[0])
		}
		if _, ok := page.Items[0]["created_at"]; !ok {
			t.Fatalf("queues %s 条目缺 created_at", tc.typ)
		}
	}

	// sources：status 过滤 + 通用包络。
	rec = doReq(env, http.MethodGet, "/api/v1/admin/sources?status=normal", "", admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("sources status = %d", rec.Code)
	}
	var srcPage struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.NewDecoder(rec.Body).Decode(&srcPage)
	// 0002 种子 2 条 + b1/b2 = 4 条 normal；只断言包络与冻结字段。
	if len(srcPage.Items) < 2 {
		t.Fatalf("normal sources = %d, want >= 2", len(srcPage.Items))
	}
	for _, k := range []string{"id", "name", "site_url", "feed_url", "status", "consecutive_failures", "last_checked_at"} {
		if _, ok := srcPage.Items[0][k]; !ok {
			t.Fatalf("source 条目缺字段 %q: %v", k, srcPage.Items[0])
		}
	}

	// 加源：201 {blog_id}；tags 字段被拒（E-08-04）。
	rec = doReq(env, http.MethodPost, "/api/v1/admin/sources",
		`{"blog_name":"新源","site_url":"https://new.invalid/","feed_url":"https://new.invalid/feed.xml","tags":["x"]}`, admin)
	code := errCode(t, rec)
	if rec.Code != http.StatusBadRequest || code != "E-08-04" {
		t.Errorf("add source with tags: status=%d code=%s, want 400 E-08-04", rec.Code, code)
	}

	// 审核决定（X-01 §2 路径 + 任务别名路径）。
	rec = doReq(env, http.MethodPost, "/api/v1/admin/submissions/s-pending/decide",
		`{"approve":true}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("decide submission: status=%d body=%s", rec.Code, rec.Body.String())
	}
	// 通过即已认领：blogs + claims(claimed) 各 +1。
	var n int
	_ = env.db.Read().QueryRow(`SELECT count(*) FROM claims WHERE status='claimed' AND owner_email='u2@example.com'`).Scan(&n)
	if n != 1 {
		t.Fatalf("通过后 u2@example.com 的 claimed = %d, want 1", n)
	}
	rec = doReq(env, http.MethodPost, "/api/v1/admin/claims/c-pending/decide",
		`{"approve":false,"reason":"材料不足"}`, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("decide claim: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

// ---- feed 自改：验证失败不覆盖原值（T-4.5 / F-07 E-07-03）----

func TestChangeFeedInvalidDoesNotOverwrite(t *testing.T) {
	env := newTestEnv(t)
	env.disc.verify = false // 真实 health.UseCase 的 VerifyFeed 判不通过
	rec := doReq(env, http.MethodPatch, "/api/v1/blogs/b1/feed",
		`{"feed_url":"https://b1.invalid/new.xml"}`, who("u1", "blogger"))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("change feed invalid: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if code := errCode(t, rec); code != "E-07-03" {
		t.Fatalf("change feed code = %q, want E-07-03", code)
	}
	var feed, pending string
	_ = env.db.Read().QueryRow(`SELECT feed_url, COALESCE(pending_feed_url,'') FROM blogs WHERE id='b1'`).Scan(&feed, &pending)
	if feed != "https://b1.invalid/feed.xml" {
		t.Fatalf("验证失败覆盖了原 feed_url: %q", feed)
	}
	if pending != "" {
		t.Fatalf("验证失败应清空 pending_feed_url, got %q", pending)
	}
	// 直接对真实 health.UseCase 断言 ErrFeedInvalid（同一状态机）。
	huc := health.New(sqlite.NewRepository(env.db, t4Clock), nil, nil, &fakeDiscoverer{verify: false}, 5, t4Clock)
	if _, err := huc.ChangeFeed(context.Background(), model.SourceID("b1"),
		"https://b1.invalid/other.xml", "self"); !errors.Is(err, health.ErrFeedInvalid) {
		t.Fatalf("health.ChangeFeed err = %v, want ErrFeedInvalid", err)
	}
}

// ---- 认领发起 + 服务端 verify ----

func TestClaimEndpoints(t *testing.T) {
	env := newTestEnv(t)

	// 入驻提交：201 + status=pending_ownership + auto_check_result。
	// F-06 v0.5：自动检查通过只到「待验证归属」，验过才进人工队列。
	rec := doReq(env, http.MethodPost, "/api/v1/submissions",
		`{"blog_name":"我的博客","site_url":"https://new.invalid/","feed_url":"https://new.invalid/feed.xml"}`,
		who("u1", "blogger"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create submission: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&created)
	if created["status"] != "pending_ownership" {
		t.Fatalf("create submission status = %v, want pending_ownership", created["status"])
	}
	if _, ok := created["auto_check_result"]; !ok {
		t.Fatal("create submission 缺 auto_check_result")
	}

	// 认领发起（X-01 §2 路径）→ 返回 challenge；verify 由服务端判定。
	rec = doReq(env, http.MethodPost, "/api/v1/blogs/b2/claims",
		`{"method":"rss_challenge"}`, who("u2", "blogger"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create claim: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var c map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&c)
	claimID, _ := c["claim_id"].(string)
	challenge, _ := c["challenge"].(string)
	if claimID == "" || challenge == "" {
		t.Fatalf("create claim 缺 claim_id/challenge: %v", c)
	}
	// verify 请求体不携带「已验证」声明；命中由服务端 fake verifier 判定。
	rec = doReq(env, http.MethodPost, "/api/v1/claims/"+claimID+"/verify",
		`{"verified":false}`, who("u2", "blogger"))
	if rec.Code != http.StatusOK {
		t.Fatalf("verify claim: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var verified map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&verified)
	if verified["status"] != "claimed" {
		t.Fatalf("verify claim status = %v, want claimed（服务端抓取判定，不接受客户端声明）", verified["status"])
	}
	// 个人中心「我的博客」：claims JOIN blogs，只返回本人的 claimed 记录。
	rec = doReq(env, http.MethodGet, "/api/v1/claims/mine", "", who("u2", "blogger"))
	if rec.Code != http.StatusOK {
		t.Fatalf("list my claims: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var mine struct {
		Items      []map[string]any `json:"items"`
		NextCursor *string          `json:"next_cursor"`
	}
	_ = json.NewDecoder(rec.Body).Decode(&mine)
	if len(mine.Items) != 1 || mine.Items[0]["blog_id"] != "b2" {
		t.Fatalf("my claims 应只含本人的 b2: %+v", mine.Items)
	}
	if name, _ := mine.Items[0]["name"].(string); name == "" || mine.Items[0]["claimed_at"] == "" {
		t.Fatalf("my claims 缺博客展示字段: %+v", mine.Items[0])
	}
	// 认领结果通知入队（both / user 收件人）。
	var kinds int
	_ = env.db.Read().QueryRow(`SELECT count(*) FROM notification_outbox WHERE kind='claim_result' AND channel='both'`).Scan(&kinds)
	if kinds == 0 {
		t.Fatal("认领结果未写入 notification_outbox")
	}
}

func TestSubmissionIconEndpoints(t *testing.T) {
	env := newTestEnv(t)
	p := who("u1", "blogger")

	rec := doReq(env, http.MethodPost, "/api/v1/submissions",
		`{"blog_name":"B","site_url":"https://icon.invalid/","feed_url":"https://icon.invalid/f.xml","icon_url":"javascript:alert(1)"}`, p)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "E-06-01" {
		t.Fatalf("非法网站头像 = %d / %s", rec.Code, rec.Body.String())
	}

	rec = doReq(env, http.MethodPost, "/api/v1/submissions",
		`{"blog_name":"B","site_url":"https://icon.invalid/","feed_url":"https://icon.invalid/f.xml","icon_url":"https://icon.invalid/favicon.ico"}`, p)
	if rec.Code != http.StatusCreated {
		t.Fatalf("带网站头像提交 = %d / %s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&created)
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatal("create 响应缺 id")
	}

	rec = doReq(env, http.MethodGet, "/api/v1/submissions/mine", "", p)
	var page struct {
		Items []struct {
			ID      string `json:"id"`
			IconURL string `json:"icon_url"`
		} `json:"items"`
	}
	_ = json.NewDecoder(rec.Body).Decode(&page)
	if len(page.Items) != 1 || page.Items[0].ID != id || page.Items[0].IconURL != "https://icon.invalid/favicon.ico" {
		t.Fatalf("网站头像投影 = %+v", page.Items)
	}

	rec = doReq(env, http.MethodPost, "/api/v1/admin/submissions/"+id+"/decide",
		`{"approve":false,"reason":"请修改头像"}`, who("admin1", "admin"))
	if rec.Code != http.StatusOK {
		t.Fatalf("拒绝申请 = %d / %s", rec.Code, rec.Body.String())
	}
	rec = doReq(env, http.MethodPatch, "/api/v1/submissions/"+id,
		`{"icon_url":"https://cdn.example.com/icon.svg"}`, p)
	if rec.Code != http.StatusOK {
		t.Fatalf("修改网站头像 = %d / %s", rec.Code, rec.Body.String())
	}
	var patched struct {
		IconURL string `json:"icon_url"`
	}
	_ = json.NewDecoder(rec.Body).Decode(&patched)
	if patched.IconURL != "https://cdn.example.com/icon.svg" {
		t.Fatalf("修改后的网站头像 = %q", patched.IconURL)
	}
}

// ---- 博客自填标签（迁移 0016）：文章 tag 仍拒绝，博客标签可写可读 ----
func TestBlogTagsEndpoints(t *testing.T) {
	env := newTestEnv(t)
	p := who("u1", "blogger")

	// 文章 tag 出现即拒绝（F-2.5 / E-06-01），与自填分类是两回事。
	rec := doReq(env, http.MethodPost, "/api/v1/submissions",
		`{"blog_name":"B","site_url":"https://x.invalid/","feed_url":"https://x.invalid/f.xml","tags":["Go"]}`, p)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "E-06-01" {
		t.Fatalf("带 tags 提交 = %d / %s", rec.Code, rec.Body.String())
	}

	// 带自填标签提交 → 201；标签在服务端规范化（去空、去重）。
	rec = doReq(env, http.MethodPost, "/api/v1/submissions",
		`{"blog_name":"我的博客","site_url":"https://x.invalid/","feed_url":"https://x.invalid/f.xml",
		  "blog_tags":"技术随笔, Go, 前端、Go"}`, p)
	if rec.Code != http.StatusCreated {
		t.Fatalf("带分类提交 = %d / %s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	_ = json.NewDecoder(rec.Body).Decode(&created)
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatal("create 响应缺 id")
	}

	// 我的申请投影带出博客标签。
	rec = doReq(env, http.MethodGet, "/api/v1/submissions/mine", "", p)
	var page struct {
		Items []struct {
			BlogTags []string `json:"blog_tags"`
		} `json:"items"`
	}
	_ = json.NewDecoder(rec.Body).Decode(&page)
	if len(page.Items) != 1 || len(page.Items[0].BlogTags) != 3 ||
		page.Items[0].BlogTags[0] != "技术随笔" || page.Items[0].BlogTags[1] != "Go" || page.Items[0].BlogTags[2] != "前端" {
		t.Fatalf("博客标签投影 = %+v", page.Items)
	}

	// PATCH 携带 tags 仍被拒；blog_tags 才是合法键。
	rec = doReq(env, http.MethodPatch, "/api/v1/submissions/"+id, `{"tags":["x"]}`, p)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH 带 tags = %d / %s", rec.Code, rec.Body.String())
	}

	// 后台加源：tags 拒绝（E-08-04），自填标签放行并落库。
	admin := who("admin1", "admin")
	rec = doReq(env, http.MethodPost, "/api/v1/admin/sources",
		`{"blog_name":"A","site_url":"https://a.invalid/","feed_url":"https://a.invalid/f.xml","tags":["x"]}`, admin)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "E-08-04" {
		t.Fatalf("后台加源带 tags = %d / %s", rec.Code, rec.Body.String())
	}
	rec = doReq(env, http.MethodPost, "/api/v1/admin/sources",
		`{"blog_name":"A","site_url":"https://a.invalid/","feed_url":"https://a.invalid/f.xml",
		  "blog_tags":"生活记录、摄影、旅行"}`, admin)
	if rec.Code != http.StatusCreated {
		t.Fatalf("后台加源带博客标签 = %d / %s", rec.Code, rec.Body.String())
	}
	var gotTags string
	if err := env.db.Read().QueryRow(`SELECT blog_tags FROM blogs WHERE name='A'`).
		Scan(&gotTags); err != nil {
		t.Fatal(err)
	}
	if gotTags != "生活记录,摄影,旅行" {
		t.Fatalf("后台加源标签落库 = %q", gotTags)
	}
}

// v0.3 去账号：无令牌一律 401，不静默建号、不落申请。
func TestSubmissionRequiresEmailToken(t *testing.T) {
	env := newTestEnv(t)
	body := `{"blog_name":"免注册博客","site_url":"https://anon.invalid/","feed_url":"https://anon.invalid/feed.xml","email":"newblogger@example.com"}`
	rec := doReq(env, http.MethodPost, "/api/v1/submissions", body, nil)
	if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "E-04-08" {
		t.Fatalf("无令牌提交 = %d / %s, want 401 E-04-08", rec.Code, rec.Body.String())
	}
	var n int
	if err := env.db.Read().QueryRow(`SELECT count(*) FROM submissions WHERE blog_name='免注册博客'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("无令牌提交不应落库，实际 %d 条", n)
	}
}

// 持令牌提交时忽略 body.email，归属以令牌绑定的邮箱为准；
// 令牌用后即焚并链式续期，新令牌可继续写，旧令牌重放 401。
func TestSubmissionIgnoresBodyEmailAndChainsToken(t *testing.T) {
	env := newTestEnv(t)
	body := `{"blog_name":"令牌提交","site_url":"https://token.invalid/","feed_url":"https://token.invalid/feed.xml","email":"attacker@example.com"}`
	plain, _, err := env.ident.Issue(context.Background(), "u2@example.com", model.PurposeVerifyEmail, "", "/")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/submissions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(emailTokenHeader, plain)
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("持令牌提交 status = %d: %s", rec.Code, rec.Body.String())
	}
	var owner string
	if err := env.db.Read().QueryRow(`SELECT owner_email FROM submissions WHERE blog_name='令牌提交'`).Scan(&owner); err != nil {
		t.Fatalf("申请未落库: %v", err)
	}
	if owner != "u2@example.com" {
		t.Fatalf("申请归属 = %q, want u2@example.com", owner)
	}
	next := rec.Header().Get(emailTokenHeader)
	if next == "" || next == plain {
		t.Fatalf("写操作未链式续期新令牌: %q", next)
	}
	// 旧令牌重放必须 401。
	replay := httptest.NewRequest(http.MethodGet, "/api/v1/submissions/mine", nil)
	replay.Header.Set(emailTokenHeader, plain)
	replayRec := httptest.NewRecorder()
	env.handler.ServeHTTP(replayRec, replay)
	if replayRec.Code != http.StatusUnauthorized {
		t.Fatalf("旧令牌重放应 401，得到 %d", replayRec.Code)
	}
	// 新令牌可继续访问。
	follow := httptest.NewRequest(http.MethodGet, "/api/v1/submissions/mine", nil)
	follow.Header.Set(emailTokenHeader, next)
	followRec := httptest.NewRecorder()
	env.handler.ServeHTTP(followRec, follow)
	if followRec.Code != http.StatusOK {
		t.Fatalf("续期令牌应可用，得到 %d / %s", followRec.Code, followRec.Body.String())
	}
}

// 邮件提交入驻：匿名可提，入 outbox 发到站方邮箱，不下发会话、不建 submission。
func TestEmailApplyAnonymousSubmission(t *testing.T) {
	env := newTestEnv(t)
	var before int
	if err := env.db.Read().QueryRow(`SELECT count(*) FROM submissions`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	content := "联系邮箱：reader@example.com\n博客名称：邮件提交的博客\n站点地址：https://mail.example/\nFeed 地址：https://mail.example/feed.xml"
	body, err := json.Marshal(map[string]string{"content": content})
	if err != nil {
		t.Fatal(err)
	}
	rec := doReq(env, http.MethodPost, "/api/v1/email-apply", string(body), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("邮件提交 status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Set-Cookie"); got != "" {
		t.Fatalf("邮件提交不应下发会话 cookie，实际 = %q", got)
	}
	var resp struct {
		Accepted      bool   `json:"accepted"`
		ApplicationID string `json:"application_id"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("解码响应: %v", err)
	}
	if !resp.Accepted || resp.ApplicationID == "" {
		t.Fatalf("响应未标记受理: %+v", resp)
	}
	var n int
	if err := env.db.Read().QueryRow(`SELECT count(*) FROM notification_outbox WHERE kind='email_apply' AND recipient='email:hello@blogroam.com'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("邮件申请未入队: count = %d", n)
	}
	// 原文原样进 payload，后端不解析字段。
	var payload string
	if err := env.db.Read().QueryRow(`SELECT payload FROM notification_outbox WHERE kind='email_apply'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(payload), &parsed); err != nil {
		t.Fatalf("payload 非 JSON: %v", err)
	}
	if parsed.Content != content {
		t.Fatalf("原文未入队: %q", parsed.Content)
	}
	// 邮件提交不建 submission 行（测试库预置了一条，数量应不变）。
	var submissions int
	if err := env.db.Read().QueryRow(`SELECT count(*) FROM submissions`).Scan(&submissions); err != nil {
		t.Fatal(err)
	}
	if submissions != before {
		t.Fatalf("邮件提交不应建 submission 行: %d → %d", before, submissions)
	}
}

func TestEmailApplyValidation(t *testing.T) {
	env := newTestEnv(t)
	cases := []struct {
		name string
		body string
		code string
	}{
		{"空内容", `{"content":"   "}`, "E-16-01"},
		{"无 content 字段", `{}`, "E-16-01"},
		{"内容超长", `{"content":"` + strings.Repeat("字", 8001) + `"}`, "E-16-02"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doReq(env, http.MethodPost, "/api/v1/email-apply", tc.body, nil)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.code) {
				t.Fatalf("响应缺错误码 %s: %s", tc.code, rec.Body.String())
			}
		})
	}
}
