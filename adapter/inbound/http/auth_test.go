package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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
	mu        sync.Mutex
	seq       int
	magic     map[string]*authFakeMagic
	sessions  map[string]*authFakeSession
	byEmail   map[string]*account.User
	passwords map[string]string // user_id → bcrypt 哈希（F-04 v0.6）
}

func newAuthFakeStore() *authFakeStore {
	return &authFakeStore{
		magic:     map[string]*authFakeMagic{},
		sessions:  map[string]*authFakeSession{},
		byEmail:   map[string]*account.User{},
		passwords: map[string]string{},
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

// ConsumeMagicLinkByCode：F-04 v0.4 的接口补齐；本文件既有用例只走 token 链接，
// 这里按真实语义实现邮箱 + 派生码匹配，避免 fake 落后于 Store 接口。
func (f *authFakeStore) ConsumeMagicLinkByCode(_ context.Context, email, code string, now int64) (*account.MagicLink, account.ConsumeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for hash, row := range f.magic {
		if row.ml.Email != email || account.CodeOfTokenHash(hash) != code {
			continue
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
	return nil, account.ConsumeNotFound, nil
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
				// 与作用域同源：真实 SQL 从 sessions.scope 取（sqlite/auth.go
				// PrincipalByToken），fake 必须照做，否则 console 会话在这里
				// 会被降级成 reader，覆盖不到单一入口的角色分流。
				Scope:       row.s.Scope,
				HasEmail:    u.HasEmail,
				HasGitHub:   u.HasGitHub,
				HasPassword: f.passwords[u.ID.String()] != "",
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

// ChangeEmail：F-04 v0.11 换绑；本文件既有用例不触发，给最小可用实现。
func (f *authFakeStore) ChangeEmail(_ context.Context, userID model.UserID, email string, _ int64) (*account.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for old, u := range f.byEmail {
		if u.ID != userID {
			continue
		}
		if owner, ok := f.byEmail[email]; ok && owner.ID != userID {
			return nil, account.ErrBindConflict
		}
		delete(f.byEmail, old)
		u.Email, u.HasEmail = email, true
		f.byEmail[email] = u
		cp := *u
		return &cp, nil
	}
	return nil, account.ErrBindForbidden
}

// ---- F-04 v0.6 密码凭证：按真实语义实现（bcrypt 哈希、按 user_id 存取）----

func (f *authFakeStore) userByID(id model.UserID) *account.User {
	for _, u := range f.byEmail {
		if u.ID == id {
			return u
		}
	}
	return nil
}

func (f *authFakeStore) LookupCredentialByEmail(_ context.Context, email string) (*account.User, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.byEmail[email]
	if !ok {
		return nil, "", nil
	}
	cp := *u
	return &cp, f.passwords[u.ID.String()], nil
}

func (f *authFakeStore) PasswordHashOf(_ context.Context, userID model.UserID) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.userByID(userID) == nil {
		return "", account.ErrBindForbidden
	}
	return f.passwords[userID.String()], nil
}

func (f *authFakeStore) SetPasswordHash(_ context.Context, userID model.UserID, passwordHash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.userByID(userID) == nil {
		return account.ErrBindForbidden
	}
	f.passwords[userID.String()] = passwordHash
	return nil
}

func (f *authFakeStore) TouchLastLogin(context.Context, model.UserID, int64) error {
	return nil
}

func (f *authFakeStore) SetAvatarIfEmpty(_ context.Context, userID model.UserID, avatarURL string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.userByID(userID)
	if u == nil {
		return account.ErrBindForbidden
	}
	if u.AvatarURL == "" {
		u.AvatarURL = avatarURL
	}
	return nil
}

func (f *authFakeStore) UpdateDisplayName(_ context.Context, userID model.UserID, displayName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.userByID(userID)
	if u == nil {
		return account.ErrBindForbidden
	}
	u.DisplayName = displayName
	return nil
}

// DeleteAccountData 满足 account.Store 接口（F-04 v0.12）。HTTP 层单测
// 不覆盖注销链路，这里只实现关键防线：账号不存在 / 非 active →
// ErrBindForbidden；最后一个 active 管理员 → ErrLastAdmin；否则匿名化成功。
func (f *authFakeStore) DeleteAccountData(_ context.Context, userID model.UserID, _ string, _ int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.userByID(userID)
	if u == nil || u.Status != model.AccountActive {
		return account.ErrBindForbidden
	}
	if u.Role == model.RoleAdmin {
		admins := 0
		for _, x := range f.byEmail {
			if x.Role == model.RoleAdmin && x.Status == model.AccountActive {
				admins++
			}
		}
		if admins <= 1 {
			return account.ErrLastAdmin
		}
	}
	u.Status = model.AccountDisabled
	u.Role = model.RoleBlogger
	u.HasGitHub = false
	u.HasEmail = false
	u.HasPassword = false
	u.Email = "closed-" + strings.ToLower(userID.String()) + "@example.invalid"
	u.AvatarURL = ""
	u.DeletionScheduledAt = 0
	return nil
}

// ScheduleAccountDeletion / CancelAccountDeletion / ListScheduledDeletionsDue
// 满足 account.Store 接口（F-04 v0.13 冷静期）；HTTP 层单测不覆盖该链路，
// 只实现最小语义：active 账号才能调度 / 取消。
func (f *authFakeStore) ScheduleAccountDeletion(_ context.Context, userID model.UserID, scheduledAt int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.userByID(userID)
	if u == nil || u.Status != model.AccountActive {
		return account.ErrBindForbidden
	}
	u.DeletionScheduledAt = scheduledAt
	return nil
}

func (f *authFakeStore) CancelAccountDeletion(_ context.Context, userID model.UserID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.userByID(userID)
	if u == nil || u.Status != model.AccountActive {
		return account.ErrBindForbidden
	}
	u.DeletionScheduledAt = 0
	return nil
}

func (f *authFakeStore) ListScheduledDeletionsDue(_ context.Context, now int64) ([]*account.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var users []*account.User
	for _, u := range f.byEmail {
		if u.DeletionScheduledAt > 0 && u.DeletionScheduledAt <= now && u.Status == model.AccountActive {
			users = append(users, &account.User{ID: u.ID, Email: u.Email})
		}
	}
	return users, nil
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

// magicCode 取 payload 里的 6 位验证码（F-04 v0.4）。
func magicCode(t *testing.T, m *model.OutboxMessage) string {
	t.Helper()
	var p map[string]string
	if err := json.Unmarshal([]byte(m.Payload), &p); err != nil {
		t.Fatal(err)
	}
	return p["code"]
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

// ---- verify-code（F-04 v0.4）：200 JSON + Set-Cookie ----

func TestAuthVerifyCode200WithCookieAndMe(t *testing.T) {
	srv, ob := newAuthServer(t)
	postMagicLink(t, srv, "coder@example.com", "/blogs").Body.Close()
	code := magicCode(t, ob.msgs[0])
	if len(code) != 6 {
		t.Fatalf("code = %q, want 6 digits", code)
	}

	body, _ := json.Marshal(map[string]string{"email": "coder@example.com", "code": code})
	resp, err := http.Post(srv.URL+"/api/v1/auth/magic-link/verify-code",
		"application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", resp.StatusCode, readBody(t, resp))
	}
	var payload struct {
		OK         bool   `json:"ok"`
		RedirectTo string `json:"redirect_to"`
	}
	if err := json.Unmarshal([]byte(readBody(t, resp)), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.OK || payload.RedirectTo != "/" {
		t.Fatalf("payload = %+v", payload)
	}
	raw := resp.Header.Get("Set-Cookie")
	if !strings.Contains(raw, "HttpOnly") || !strings.Contains(raw, "SameSite=Lax") ||
		!strings.Contains(raw, "blogroam_session=") {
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

	// 带 cookie 访问 /auth/me：验证码登录建立的会话与链接登录等价。
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/auth/me", nil)
	req.AddCookie(sessionCookie)
	meResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer meResp.Body.Close()
	if meResp.StatusCode != http.StatusOK {
		t.Fatalf("/auth/me status = %d", meResp.StatusCode)
	}
}

func TestAuthVerifyCodeErrors(t *testing.T) {
	srv, ob := newAuthServer(t)
	postMagicLink(t, srv, "alice@example.com", "/").Body.Close()
	code := magicCode(t, ob.msgs[0])

	post := func(email, code string) *http.Response {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"email": email, "code": code})
		resp, err := http.Post(srv.URL+"/api/v1/auth/magic-link/verify-code",
			"application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 错码 → 400 E-04-08，且不 Set-Cookie。
	wrong := "000000"
	if wrong == code {
		wrong = "000001"
	}
	resp := post("alice@example.com", wrong)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(readBody(t, resp), "E-04-08") {
		t.Fatalf("wrong code: status=%d body=%s", resp.StatusCode, readBody(t, resp))
	}
	if resp.Header.Get("Set-Cookie") != "" {
		t.Fatal("failed verify-code must not set cookie")
	}

	// 正确验证码登录一次。
	resp = post("alice@example.com", code)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first use: status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	// 重放（同一验证码再用 / 链接再点）→ 400 E-04-08。
	resp = post("alice@example.com", code)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(readBody(t, resp), "E-04-08") {
		t.Fatalf("replay: status=%d body=%s", resp.StatusCode, readBody(t, resp))
	}

	// 邮箱非法 → 400 E-04-05。
	resp = post("not-an-email", code)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(readBody(t, resp), "E-04-05") {
		t.Fatalf("bad email: status=%d body=%s", resp.StatusCode, readBody(t, resp))
	}
}

// ---- verify（v0.5 起仅绑定回调）：登录凭证 / 伪造 token 一律 400 ----
// 登录凭证走链接入口被拒的完整语义在 usecase 层覆盖（TestLinkEntryRejectsLoginCredential）；
// 绑定凭证的 302 流程见 bind_test.go。这里覆盖 http 层错误映射与「不下发 cookie」。

func TestAuthVerifyLinkEntryInvalidToken(t *testing.T) {
	srv, _ := newAuthServer(t)

	client := noRedirectClient()
	resp, err := client.Get(srv.URL + "/api/v1/auth/magic-link/verify?token=forged-login-token")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var eb errorBody
	_ = json.NewDecoder(resp.Body).Decode(&eb)
	if resp.StatusCode != http.StatusBadRequest || eb.Error.Code != "E-04-08" {
		t.Fatalf("forged token: status=%d code=%q", resp.StatusCode, eb.Error.Code)
	}
	if resp.Header.Get("Set-Cookie") != "" {
		t.Fatal("rejected link entry must not set cookie")
	}
}

// ---- 客户端 redirect_to 被忽略（单一登录入口，固定落点 /）----

func TestAuthRedirectIsIgnoredAndLandsOnRoot(t *testing.T) {
	srv, ob := newAuthServer(t)
	postMagicLink(t, srv, "owner@example.com", "https://evil.example").Body.Close()
	code := magicCode(t, ob.msgs[0])

	body, _ := json.Marshal(map[string]string{"email": "owner@example.com", "code": code})
	resp, err := http.Post(srv.URL+"/api/v1/auth/magic-link/verify-code",
		"application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var payload struct {
		OK         bool   `json:"ok"`
		RedirectTo string `json:"redirect_to"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !payload.OK || payload.RedirectTo != "/" {
		t.Fatalf("absolute redirect_to must fall back to /: status=%d payload=%+v",
			resp.StatusCode, payload)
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
	code := magicCode(t, ob.msgs[0])
	body, _ := json.Marshal(map[string]string{"email": "owner@example.com", "code": code})
	verifyResp, err := http.Post(srv.URL+"/api/v1/auth/magic-link/verify-code",
		"application/json", bytes.NewReader(body))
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
	// 未登录 logout → 401 E-04-10，但同样要清 cookie：
	// 异常路径不能把浏览器里的旧 cookie 留着，让用户退不出登录态。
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
	if raw := anon.Header.Get("Set-Cookie"); !strings.Contains(raw, "Max-Age=0") && !strings.Contains(raw, "Max-Age=-1") {
		t.Fatalf("anon logout must clear cookie: %q", raw)
	}

	// 会话已被吊销后再退出（多标签页 / 重复点击）→ 401，但同样要清 cookie。
	again, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/auth/logout", nil)
	again.AddCookie(cookie)
	againResp, err := noRedirectClient().Do(again)
	if err != nil {
		t.Fatal(err)
	}
	defer againResp.Body.Close()
	if againResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("already revoked logout status = %d, want 401", againResp.StatusCode)
	}
	if raw := againResp.Header.Get("Set-Cookie"); !strings.Contains(raw, "Max-Age=0") && !strings.Contains(raw, "Max-Age=-1") {
		t.Fatalf("revoked-session logout must clear cookie: %q", raw)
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
