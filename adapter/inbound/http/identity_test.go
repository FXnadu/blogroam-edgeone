package httpapi

// v0.3 邮箱一次性令牌端到端验证：申请 → 邮件落地 → 兑换 → 写操作 → 链式续期，
// 以及三类用途的严格隔离、用后即焚与防枚举口径。全部走真实 SQLite + 真实用例，
// 不发网络（外呼 fake 由 newTestEnv 提供）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"blogroam/core/model"
	"blogroam/core/usecase/identity"
)

// issueRaw 直接签发一枚明文令牌，用于模拟「邮件里的链接」所携带的 token。
func issueRaw(t *testing.T, env *testEnv, email string, purpose model.TokenPurpose, blogID string) string {
	t.Helper()
	plain, _, err := env.ident.Issue(context.Background(), email, purpose, blogID, "/")
	if err != nil {
		t.Fatalf("issue %s token for %s: %v", purpose, email, err)
	}
	return plain
}

func rawReq(env *testEnv, method, path, body, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set(emailTokenHeader, token)
	}
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	return rec
}

// 完整链路：申请邮件验证 → 从 outbox 取链接 token → /edit/{token} 兑换 →
// 提交入驻（写操作）→ 响应头链式续期 → 用新令牌继续读「我的申请」。
func TestEmailTokenFullFlowAndChainedRenewal(t *testing.T) {
	env := newTestEnv(t)
	const email = "newblogger@example.com"

	// 1. 申请邮箱验证令牌：防枚举固定 202，outbox 里出现含 token 的链接。
	rec := rawReq(env, http.MethodPost, "/api/v1/email/verify",
		`{"email":"`+email+`","purpose":"verify_email"}`, "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("email/verify status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	var link string
	if err := env.db.Read().QueryRow(`SELECT payload FROM notification_outbox
		WHERE kind='email_verify' AND recipient=? ORDER BY id DESC LIMIT 1`, "email:"+email).Scan(&link); err != nil {
		t.Fatalf("outbox 未落地: %v", err)
	}
	var payload struct {
		Link string `json:"link"`
	}
	if err := json.Unmarshal([]byte(link), &payload); err != nil || !strings.Contains(payload.Link, "/submit?token=") {
		t.Fatalf("邮件链接异常: %q err=%v", payload.Link, err)
	}
	plain := payload.Link[strings.LastIndex(payload.Link, "token=")+len("token="):]
	if plain == "" {
		t.Fatal("邮件链接缺少 token")
	}

	// 2. /api/v1/edit/{token} 兑换：同一枚令牌只能兑换一次。
	rec = rawReq(env, http.MethodGet, "/api/v1/edit/"+plain, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("edit/{token} status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var exchanged struct {
		Email     string `json:"email"`
		EditToken string `json:"edit_token"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&exchanged); err != nil {
		t.Fatalf("decode edit response: %v", err)
	}
	if exchanged.Email != email || exchanged.EditToken == "" {
		t.Fatalf("edit response = %+v", exchanged)
	}
	if replay := rawReq(env, http.MethodGet, "/api/v1/edit/"+plain, "", ""); replay.Code != http.StatusUnauthorized {
		t.Fatalf("重放已用令牌 status = %d, want 401", replay.Code)
	}

	// 3. 用编辑令牌提交入驻：申请落库归属 = 该邮箱，响应头发来新令牌。
	body := `{"blog_name":"新博客","site_url":"https://fresh.invalid/","feed_url":"https://fresh.invalid/feed.xml"}`
	rec = rawReq(env, http.MethodPost, "/api/v1/submissions", body, exchanged.EditToken)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create submission status = %d, want 201: %s", rec.Code, rec.Body.String())
	}
	next := rec.Header().Get(emailTokenHeader)
	if next == "" || next == exchanged.EditToken {
		t.Fatalf("链式续期响应头异常: %q", next)
	}
	var owner string
	if err := env.db.Read().QueryRow(`SELECT owner_email FROM submissions WHERE blog_name = ?`, "新博客").Scan(&owner); err != nil {
		t.Fatalf("查询申请归属: %v", err)
	}
	if owner != email {
		t.Fatalf("owner_email = %q, want %q", owner, email)
	}
	// 旧令牌已烧掉，重放即 401。
	if replay := rawReq(env, http.MethodPost, "/api/v1/submissions", body, exchanged.EditToken); replay.Code != http.StatusUnauthorized {
		t.Fatalf("重放旧令牌 status = %d, want 401", replay.Code)
	}

	// 4. 新令牌可继续调用写端点（本次为匿名可读的 my 列表，验证身份有效）。
	rec = rawReq(env, http.MethodGet, "/api/v1/submissions/mine", "", next)
	if rec.Code != http.StatusOK {
		t.Fatalf("续期令牌读我的申请 status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "新博客") {
		t.Fatalf("我的申请未包含刚提交的博客: %s", rec.Body.String())
	}
}

// 三类用途严格隔离：admin 令牌不能进前台写、verify_email 令牌不能进后台、
// admin 令牌不能从 /edit/{token} 进入前台。
func TestTokenPurposeIsolation(t *testing.T) {
	env := newTestEnv(t)
	adminToken := issueRaw(t, env, "admin1@example.com", model.PurposeAdmin, "")
	verifyToken := issueRaw(t, env, "u1@example.com", model.PurposeVerifyEmail, "")

	// admin 令牌 → 前台写：403 E-08-01，且不该续期任何令牌。
	rec := rawReq(env, http.MethodGet, "/api/v1/submissions/mine", "", adminToken)
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "E-08-01" {
		t.Fatalf("admin 令牌进前台 status=%d (want 403 E-08-01)", rec.Code)
	}
	if got := rec.Header().Get(emailTokenHeader); got != "" {
		t.Fatalf("被拒请求不应续期令牌，实际 %q", got)
	}

	// verify_email 令牌 → 后台：403 E-08-01，同样不续期。
	rec = rawReq(env, http.MethodGet, "/api/v1/admin/stats", "", verifyToken)
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "E-08-01" {
		t.Fatalf("verify_email 令牌进后台 status=%d (want 403 E-08-01)", rec.Code)
	}
	if got := rec.Header().Get(emailTokenHeader); got != "" {
		t.Fatalf("被拒请求不应续期令牌，实际 %q", got)
	}

	// admin 令牌 → /edit/{token}：401，不让后台入口沦为前台凭证兑换。
	rec = rawReq(env, http.MethodGet, "/api/v1/edit/"+adminToken, "", "")
	if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "E-04-08" {
		t.Fatalf("admin 令牌兑换前台凭证 status=%d (want 401 E-04-08)", rec.Code)
	}

	// 非白名单邮箱即使库中躺有一枚 admin 令牌（历史或伪造），
	// /admin/session 也必须 403，不泄露白名单。
	nonAdmin := "BR-forged-admin-token"
	if _, err := env.db.Write().Exec(`INSERT INTO email_tokens
		(id, token_hash, email, purpose, created_at, expires_at)
		VALUES (?, ?, ?, 'admin', ?, ?)`,
		"et-forged", identity.HashToken(nonAdmin), "u1@example.com",
		t4Clock.Unix(), t4Clock.Unix()+900); err != nil {
		t.Fatalf("seed forged admin token: %v", err)
	}
	rec = rawReq(env, http.MethodPost, "/api/v1/admin/session", `{"token":"`+nonAdmin+`"}`, "")
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "E-08-01" {
		t.Fatalf("非白名单 admin 令牌 status=%d (want 403 E-08-01)", rec.Code)
	}
}

// 管理员令牌经 /admin/session 换取后台凭证后，可访问管理端并链式续期。
func TestAdminSessionAndChainedRenewal(t *testing.T) {
	env := newTestEnv(t)
	plain := issueRaw(t, env, "admin1@example.com", model.PurposeAdmin, "")
	rec := rawReq(env, http.MethodPost, "/api/v1/admin/session", `{"token":"`+plain+`"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("admin/session status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var data struct {
		Email      string `json:"email"`
		AdminToken string `json:"admin_token"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&data); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if data.Email != "admin1@example.com" || data.AdminToken == "" {
		t.Fatalf("admin/session response = %+v", data)
	}
	next := rec.Header().Get(emailTokenHeader)
	if next != data.AdminToken {
		t.Fatalf("admin/session 响应头与 admin_token 不一致: %q vs %q", next, data.AdminToken)
	}
	stats := rawReq(env, http.MethodGet, "/api/v1/admin/stats", "", data.AdminToken)
	if stats.Code != http.StatusOK {
		t.Fatalf("admin/stats status = %d, want 200: %s", stats.Code, stats.Body.String())
	}
	if got := stats.Header().Get(emailTokenHeader); got == "" || got == data.AdminToken {
		t.Fatalf("后台链式续期异常: %q", got)
	}
}

// 已认领博客的编辑链接：给认领人邮箱发出了 edit_blog 令牌，且只发一次。
func TestEditLinkForClaimedBlog(t *testing.T) {
	env := newTestEnv(t)
	rec := rawReq(env, http.MethodPost, "/api/v1/blogs/b1/edit-link", "", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("edit-link status = %d, want 202", rec.Code)
	}
	var payload string
	if err := env.db.Read().QueryRow(`SELECT payload FROM notification_outbox
		WHERE kind='edit_link' AND recipient='email:u1@example.com' LIMIT 1`).Scan(&payload); err != nil {
		t.Fatalf("未给认领人发编辑链接: %v", err)
	}
	var v struct {
		Link    string `json:"link"`
		Purpose string `json:"purpose"`
	}
	if err := json.Unmarshal([]byte(payload), &v); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if v.Purpose != string(model.PurposeEditBlog) || !strings.Contains(v.Link, "/submit?token=") {
		t.Fatalf("编辑链接 payload = %+v", v)
	}
	// 未认领博客不发送（同样 202 防枚举）。
	unclaimed := rawReq(env, http.MethodPost, "/api/v1/blogs/b2/edit-link", "", "")
	if unclaimed.Code != http.StatusAccepted {
		t.Fatalf("unclaimed edit-link status = %d, want 202", unclaimed.Code)
	}
	var n int
	if err := env.db.Read().QueryRow(`SELECT count(*) FROM notification_outbox
		WHERE kind='edit_link' AND recipient='email:u2@example.com'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("未认领博客不应发编辑链接，实际 %d 条", n)
	}
}
