package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"blogroam/core/model"
	"blogroam/core/port"
	"blogroam/core/usecase/account"
)

// HTTP 认证端点 httptest：零 DB / 零网络（结构 §10.2），用内存 fake 满足
// account.Store / port.OutboxWriter / port.Clock。

type authFakeClock struct{ t time.Time }

func (c authFakeClock) Now() time.Time { return c.t }

var _ port.Clock = authFakeClock{}

type authFakeMagic struct {
	ml   *account.MagicLink
	used bool
}

type authFakeSession struct {
	s       *account.Session
	revoked bool
}

type authFakeStore struct {
	mu       sync.Mutex
	seq      int
	magic    map[string]*authFakeMagic
	sessions map[string]*authFakeSession
	byEmail  map[string]*account.User
}

func newAuthFakeStore() *authFakeStore {
	return &authFakeStore{
		magic:    map[string]*authFakeMagic{},
		sessions: map[string]*authFakeSession{},
		byEmail:  map[string]*account.User{},
	}
}

func (f *authFakeStore) user(email string) *account.User {
	f.seq++
	return &account.User{
		ID: model.UserID("user-" + email), DisplayName: "Tester",
		Email: email, Role: model.RoleBlogger, Status: model.AccountActive,
	}
}

// GitHub 路径在 HTTP 单测中不触发（github 客户端为 nil），给最小 stub。
func (f *authFakeStore) CreateOAuthState(context.Context, *account.OAuthState) error {
	return nil
}

func (f *authFakeStore) ConsumeOAuthState(context.Context, string, int64) (*account.OAuthState, account.ConsumeResult, error) {
	return nil, account.ConsumeNotFound, nil
}

func (f *authFakeStore) EnsureUserByGitHub(_ context.Context, _, _, _ string, _ int64) (*account.User, error) {
	return &account.User{ID: "gh-user", Role: model.RoleBlogger, Status: model.AccountActive}, nil
}

func (f *authFakeStore) CreateMagicLink(_ context.Context, m *account.MagicLink) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *m
	f.magic[m.TokenHash] = &authFakeMagic{ml: &cp}
	return nil
}

func (f *authFakeStore) ConsumeMagicLink(_ context.Context, hash string, now int64) (*account.MagicLink, account.ConsumeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.magic[hash]
	if !ok {
		return nil, account.ConsumeNotFound, nil
	}
	if row.used {
		return nil, account.ConsumeReplayed, nil
	}
	if row.ml.ExpiresAt <= now {
		return nil, account.ConsumeExpired, nil
	}
	row.used = true
	cp := *row.ml
	return &cp, account.ConsumeOK, nil
}

func (f *authFakeStore) EnsureUserByEmail(_ context.Context, email, displayName string, _ int64) (*account.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.byEmail[email]; ok {
		cp := *u
		return &cp, nil
	}
	u := f.user(email)
	u.DisplayName = displayName
	f.byEmail[email] = u
	cp := *u
	return &cp, nil
}

func (f *authFakeStore) CreateSession(_ context.Context, s *account.Session) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := *s
	f.sessions[s.TokenHash] = &authFakeSession{s: &cp}
	return nil
}

func (f *authFakeStore) PrincipalByToken(_ context.Context, hash string, now int64) (*account.Principal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.sessions[hash]
	if !ok || row.revoked || row.s.ExpiresAt <= now {
		return nil, nil
	}
	for _, u := range f.byEmail {
		if u.ID == row.s.UserID {
			return &account.Principal{
				ID: u.ID, DisplayName: u.DisplayName, Email: u.Email,
				Role: u.Role, Status: u.Status,
			}, nil
		}
	}
	return nil, nil
}

func (f *authFakeStore) RevokeSession(_ context.Context, hash string, _ int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.sessions[hash]
	if !ok || row.revoked {
		return false, nil
	}
	row.revoked = true
	return true, nil
}

// 绑定端点在 auth_test.go 的既有用例里不触发；F-04 v0.2 的绑定测试
// 另见 bind_test.go（独立的内存 fake，覆盖完整三态）。
func (f *authFakeStore) BindGitHub(context.Context, model.UserID, string, int64) (*account.User, error) {
	return nil, account.ErrBindForbidden
}

func (f *authFakeStore) BindEmail(context.Context, model.UserID, string, int64) (*account.User, error) {
	return nil, account.ErrBindForbidden
}

var _ account.Store = (*authFakeStore)(nil)

type authFakeOutbox struct{ msgs []*model.OutboxMessage }

func (f *authFakeOutbox) Enqueue(_ context.Context, m *model.OutboxMessage) error {
	cp := *m
	f.msgs = append(f.msgs, &cp)
	return nil
}

var _ port.OutboxWriter = (*authFakeOutbox)(nil)

func newAuthServer(t *testing.T) (*httptest.Server, *authFakeOutbox) {
	t.Helper()
	ob := &authFakeOutbox{}
	clk := authFakeClock{t: time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)}
	uc := account.New(newAuthFakeStore(), nil, ob, clk, account.Config{
		MagicLinkTTL: 15 * time.Minute, OAuthStateTTL: 10 * time.Minute,
		SessionTTLDays: 30, CookieSecure: false, // 本地 http，Secure 关
	})
	srv := httptest.NewServer(New(Deps{Account: uc, Options: DefaultOptions()}))
	t.Cleanup(srv.Close)
	return srv, ob
}

// noRedirectClient 不自动跟随 302，便于断言 Location / Set-Cookie。
func noRedirectClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func postMagicLink(t *testing.T, srv *httptest.Server, email, redirectTo string) *http.Response {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"email": email, "redirect_to": redirectTo})
	resp, err := http.Post(srv.URL+"/api/v1/auth/magic-link", "application/json",
		bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func magicToken(t *testing.T, m *model.OutboxMessage) string {
	t.Helper()
	var p map[string]string
	if err := json.Unmarshal([]byte(m.Payload), &p); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(p["link"])
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("token")
}

// ---- magic-link 返回体一致（防枚举 UC-04-04）----

func TestAuthMagicLinkResponseConsistent(t *testing.T) {
	srv, ob := newAuthServer(t)

	resp1 := postMagicLink(t, srv, "known@example.com", "/dashboard")
	body1 := readBody(t, resp1)
	resp2 := postMagicLink(t, srv, "unknown@example.com", "/dashboard")
	body2 := readBody(t, resp2)

	if resp1.StatusCode != http.StatusOK || resp2.StatusCode != http.StatusOK {
		t.Fatalf("status = %d / %d, want 200 / 200", resp1.StatusCode, resp2.StatusCode)
	}
	if body1 != body2 || body1 != `{"sent":true}`+"\n" {
		t.Fatalf("response body must be identical: %q / %q", body1, body2)
	}
	if resp1.Header.Get("Content-Type") != resp2.Header.Get("Content-Type") {
		t.Fatal("content-type must be identical")
	}
	if len(ob.msgs) != 2 {
		t.Fatalf("want 2 outbox records regardless of account existence, got %d", len(ob.msgs))
	}
	for _, m := range ob.msgs {
		if m.Kind != model.OutboxKindMagicLink || m.Channel != model.OutboxChannelEmail {
			t.Fatalf("bad outbox record: %+v", m)
		}
	}

	// 非法邮箱 → 400 E-04-05
	bad := postMagicLink(t, srv, "not-an-email", "/")
	var eb errorBody
	_ = json.NewDecoder(bad.Body).Decode(&eb)
	bad.Body.Close()
	if bad.StatusCode != http.StatusBadRequest || eb.Error.Code != "E-04-05" {
		t.Fatalf("invalid email: status=%d code=%q", bad.StatusCode, eb.Error.Code)
	}
}

// ---- verify 302 + Set-Cookie，/auth/me 返回身份 ----

func TestAuthVerify302WithCookieAndMe(t *testing.T) {
	srv, ob := newAuthServer(t)
	postMagicLink(t, srv, "owner@example.com", "/dashboard/feed").Body.Close()
	token := magicToken(t, ob.msgs[0])

	client := noRedirectClient()
	resp, err := client.Get(srv.URL + "/api/v1/auth/magic-link/verify?token=" + url.QueryEscape(token))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	if resp.Header.Get("Location") != "/dashboard/feed" {
		t.Fatalf("Location = %q, want /dashboard/feed", resp.Header.Get("Location"))
	}
	raw := resp.Header.Get("Set-Cookie")
	if !strings.Contains(raw, "HttpOnly") || !strings.Contains(raw, "SameSite=Lax") ||
		!strings.Contains(raw, "blogroam_session=") || strings.Contains(raw, "Secure") {
		t.Fatalf("cookie attributes wrong: %q", raw)
	}
	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatal("missing session cookie")
	}

	// 带 cookie 访问 /auth/me
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/auth/me", nil)
	req.AddCookie(sessionCookie)
	meResp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer meResp.Body.Close()
	if meResp.StatusCode != http.StatusOK {
		t.Fatalf("/auth/me status = %d, want 200", meResp.StatusCode)
	}
	var me struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
		Role        string `json:"role"`
	}
	if err := json.NewDecoder(meResp.Body).Decode(&me); err != nil {
		t.Fatal(err)
	}
	if me.ID == "" || me.DisplayName == "" || me.Role != "blogger" {
		t.Fatalf("bad /auth/me body: %+v", me)
	}

	// 重放同一 token → 400 E-04-08
	replay, err := client.Get(srv.URL + "/api/v1/auth/magic-link/verify?token=" + url.QueryEscape(token))
	if err != nil {
		t.Fatal(err)
	}
	var eb errorBody
	_ = json.NewDecoder(replay.Body).Decode(&eb)
	replay.Body.Close()
	if replay.StatusCode != http.StatusBadRequest || eb.Error.Code != "E-04-08" {
		t.Fatalf("token replay: status=%d code=%q", replay.StatusCode, eb.Error.Code)
	}
}

// ---- 开放重定向回落 /（E-04-12）----

func TestAuthRedirectWhitelistFallsBackToRoot(t *testing.T) {
	srv, ob := newAuthServer(t)
	postMagicLink(t, srv, "owner@example.com", "https://evil.example").Body.Close()
	token := magicToken(t, ob.msgs[0])
	resp, err := noRedirectClient().Get(srv.URL + "/api/v1/auth/magic-link/verify?token=" + url.QueryEscape(token))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/" {
		t.Fatalf("absolute redirect_to must fall back to /: status=%d loc=%q",
			resp.StatusCode, resp.Header.Get("Location"))
	}
}

// ---- /auth/me 未登录 → 401 E-04-10 ----

func TestAuthMe401WithoutCookie(t *testing.T) {
	srv, _ := newAuthServer(t)
	resp, err := http.Get(srv.URL + "/api/v1/auth/me")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var eb errorBody
	_ = json.NewDecoder(resp.Body).Decode(&eb)
	if resp.StatusCode != http.StatusUnauthorized || eb.Error.Code != "E-04-10" {
		t.Fatalf("status=%d code=%q, want 401 E-04-10", resp.StatusCode, eb.Error.Code)
	}
	// 伪造 cookie 同样 401
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/auth/me", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "forged"})
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("forged cookie status = %d, want 401", r2.StatusCode)
	}
}

// ---- logout：200 + 清 cookie；之后 /auth/me 401 ----

func TestAuthLogout(t *testing.T) {
	srv, ob := newAuthServer(t)
	postMagicLink(t, srv, "owner@example.com", "/").Body.Close()
	token := magicToken(t, ob.msgs[0])
	verifyResp, err := noRedirectClient().Get(srv.URL + "/api/v1/auth/magic-link/verify?token=" + url.QueryEscape(token))
	if err != nil {
		t.Fatal(err)
	}
	verifyResp.Body.Close()
	var cookie *http.Cookie
	for _, c := range verifyResp.Cookies() {
		if c.Name == sessionCookieName {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("missing session cookie from verify")
	}

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/auth/logout", nil)
	req.AddCookie(cookie)
	logoutResp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer logoutResp.Body.Close()
	if logoutResp.StatusCode != http.StatusOK {
		t.Fatalf("logout status = %d, want 200", logoutResp.StatusCode)
	}
	if raw := logoutResp.Header.Get("Set-Cookie"); !strings.Contains(raw, "Max-Age=0") && !strings.Contains(raw, "Max-Age=-1") {
		t.Fatalf("logout must clear cookie: %q", raw)
	}
	// 旧 cookie 已失效
	meReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/auth/me", nil)
	meReq.AddCookie(cookie)
	meResp, err := noRedirectClient().Do(meReq)
	if err != nil {
		t.Fatal(err)
	}
	meResp.Body.Close()
	if meResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("after logout /auth/me = %d, want 401", meResp.StatusCode)
	}
	// 未登录 logout → 401 E-04-10
	anon, err := http.Post(srv.URL+"/api/v1/auth/logout", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var eb errorBody
	_ = json.NewDecoder(anon.Body).Decode(&eb)
	anon.Body.Close()
	if anon.StatusCode != http.StatusUnauthorized || eb.Error.Code != "E-04-10" {
		t.Fatalf("anon logout: status=%d code=%q", anon.StatusCode, eb.Error.Code)
	}
}

// ---- 骨架 Deps{} 仍返回 501 + task=T-2.1（与既有 server_test.go 一致）----

func TestAuthSkeletonPlaceholder(t *testing.T) {
	srv := httptest.NewServer(New(Deps{}))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/api/v1/auth/me")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var eb errorBody
	_ = json.NewDecoder(resp.Body).Decode(&eb)
	if resp.StatusCode != http.StatusNotImplemented || eb.Error.Code != "E-90-01" ||
		eb.Error.Details["task"] != "T-2.1" {
		t.Fatalf("skeleton: status=%d code=%q task=%v",
			resp.StatusCode, eb.Error.Code, eb.Error.Details["task"])
	}
}
