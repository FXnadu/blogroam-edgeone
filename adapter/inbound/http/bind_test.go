package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"blogroam/core/model"
	"blogroam/core/usecase/account"
)

// F-04 v0.2：绑定端点的 httptest 集成测试（零 DB / 零网络）。
// 不采信用例层自述，直接打 HTTP 看状态码、Location 与 Set-Cookie。

func stringReader(s string) *strings.Reader { return strings.NewReader(s) }

func contains(s, sub string) bool { return strings.Contains(s, sub) }

type bindHTTPStore struct {
	*authFakeStore
	users   []*account.User
	bindErr error // 注入 Store 层冲突，验证 409 错误映射
}

var _ account.Store = (*bindHTTPStore)(nil)

func newBindHTTPStore(id, email string, hasEmail bool) *bindHTTPStore {
	u := &account.User{
		ID: model.UserID(id), DisplayName: "Tester", Email: email,
		Role: model.RoleBlogger, Status: model.AccountActive,
		HasEmail: hasEmail, HasGitHub: true,
	}
	return &bindHTTPStore{authFakeStore: newAuthFakeStore(), users: []*account.User{u}}
}

func (f *bindHTTPStore) PrincipalByToken(_ context.Context, hash string, now int64) (*account.Principal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.sessions[hash]
	if !ok || row.revoked || row.s.ExpiresAt <= now {
		return nil, nil
	}
	for _, u := range f.users {
		if u.ID == row.s.UserID {
			return &account.Principal{
				ID: u.ID, DisplayName: u.DisplayName, Email: u.Email,
				Role: u.Role, Status: u.Status,
				HasGitHub: u.HasGitHub, HasEmail: u.HasEmail,
			}, nil
		}
	}
	return nil, nil
}

// UpdateDisplayName 操作本 fake 自己的 users 行（PrincipalByToken 也读这里），
// 避免继承的 authFakeStore.byEmail 与本 fake 的用户表脱节。
func (f *bindHTTPStore) UpdateDisplayName(_ context.Context, userID model.UserID, displayName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.ID == userID {
			u.DisplayName = displayName
			return nil
		}
	}
	return account.ErrBindForbidden
}

// 头像补位落在本 fake 自己的 users 表（GitHub 绑定的默认头像会用到）。
func (f *bindHTTPStore) SetAvatarIfEmpty(_ context.Context, userID model.UserID, avatarURL string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.ID == userID {
			if u.AvatarURL == "" {
				u.AvatarURL = avatarURL
			}
			return nil
		}
	}
	return account.ErrBindForbidden
}

func (f *bindHTTPStore) BindEmail(_ context.Context, userID model.UserID, email string, _ int64) (*account.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bindErr != nil {
		return nil, f.bindErr
	}
	for _, u := range f.users {
		if u.ID != userID {
			continue
		}
		if u.HasEmail {
			return nil, account.ErrBindAlready
		}
		u.Email, u.HasEmail = email, true
		cp := *u
		return &cp, nil
	}
	return nil, account.ErrBindForbidden
}

// ChangeEmail：F-04 v0.11 换绑，覆盖本 fake 自己的 users 行（PrincipalByToken 读这里）。
func (f *bindHTTPStore) ChangeEmail(_ context.Context, userID model.UserID, email string, _ int64) (*account.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.ID != userID {
			continue
		}
		for _, other := range f.users {
			if other.ID != userID && other.Email == email {
				return nil, account.ErrBindConflict
			}
		}
		u.Email, u.HasEmail = email, true
		cp := *u
		return &cp, nil
	}
	return nil, account.ErrBindForbidden
}

func (f *bindHTTPStore) BindGitHub(ctx context.Context, userID model.UserID, githubID string, now int64) (*account.User, error) {
	if f.bindErr != nil {
		return nil, f.bindErr
	}
	return f.authFakeStore.BindGitHub(ctx, userID, githubID, now)
}

const bindSessionToken = "bind-session-token"

func newBindServer(t *testing.T, store account.Store, gh account.GitHubClient) (*httptest.Server, *authFakeOutbox) {
	t.Helper()
	ob := &authFakeOutbox{}
	clk := authFakeClock{t: time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)}
	uc := account.New(store, gh, ob, clk, account.Config{
		MagicLinkTTL: 15 * time.Minute, OAuthStateTTL: 10 * time.Minute,
		SessionTTLDays: 30, CookieSecure: false,
	})
	srv := httptest.NewServer(New(Deps{Account: uc, Options: DefaultOptions()}))
	t.Cleanup(srv.Close)
	return srv, ob
}

// seedBindSession 在 fake 里放一条有效会话，返回可直接用作 Cookie 的明文 token。
func seedBindSession(t *testing.T, store *bindHTTPStore, userID string) *http.Cookie {
	t.Helper()
	sum := sha256.Sum256([]byte(bindSessionToken))
	hash := hex.EncodeToString(sum[:])
	store.mu.Lock()
	store.sessions[hash] = &authFakeSession{s: &account.Session{
		UserID: model.UserID(userID), TokenHash: hash, CreatedAt: 0, ExpiresAt: 9999999999,
	}}
	store.mu.Unlock()
	return &http.Cookie{Name: sessionCookieName, Value: bindSessionToken}
}

// noRedirectClient 复用 auth_test.go 的同名 helper（禁止自动跟随 302）。

func bindToken(t *testing.T, m *model.OutboxMessage) string {
	t.Helper()
	var p map[string]string
	if err := json.Unmarshal([]byte(m.Payload), &p); err != nil {
		t.Fatalf("decode outbox payload: %v", err)
	}
	u, err := url.Parse(p["link"])
	if err != nil {
		t.Fatalf("parse link: %v", err)
	}
	return u.Query().Get("token")
}

func TestBindEndpointsRequireLogin(t *testing.T) {
	store := newBindHTTPStore("user-1", "", false)
	srv, _ := newBindServer(t, store, nil)
	client := noRedirectClient()

	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/v1/auth/github/bind/start", ""},
		{http.MethodPost, "/api/v1/auth/email/bind", `{"email":"x@example.com"}`},
		{http.MethodGet, "/api/v1/auth/me", ""},
	} {
		req, _ := http.NewRequest(tc.method, srv.URL+tc.path, stringReader(tc.body))
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s want 401, got %d", tc.method, tc.path, res.StatusCode)
		}
	}
}

func TestAuthMeIncludesIdentityFlags(t *testing.T) {
	store := newBindHTTPStore("user-1", "me@example.com", true)
	srv, _ := newBindServer(t, store, nil)
	cookie := seedBindSession(t, store, "user-1")

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/auth/me", nil)
	req.AddCookie(cookie)
	res, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("want 200, got %d", res.StatusCode)
	}
	var body map[string]any
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["email"] != "me@example.com" || body["has_github"] != true || body["has_email"] != true {
		t.Fatalf("/auth/me 缺少身份标记：%+v", body)
	}
	if body["display_name"] != "Tester" || body["role"] != "blogger" {
		t.Fatalf("/auth/me 原有字段被破坏：%+v", body)
	}
}

// 关键安全断言：绑定凭证的 verify 绝不能下发新 cookie / 覆盖当前登录态。
func TestEmailBindFlowNeverOverridesSession(t *testing.T) {
	store := newBindHTTPStore("user-1", "", false)
	srv, ob := newBindServer(t, store, nil)
	cookie := seedBindSession(t, store, "user-1")
	client := noRedirectClient()

	// 1) 已登录申请绑定邮箱。
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/auth/email/bind",
		stringReader(`{"email":"bind@example.com"}`))
	req.AddCookie(cookie)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("POST bind want 200, got %d", res.StatusCode)
	}
	if len(ob.msgs) != 1 {
		t.Fatalf("want 1 outbox msg, got %d", len(ob.msgs))
	}
	var payload map[string]string
	_ = json.Unmarshal([]byte(ob.msgs[0].Payload), &payload)
	if !contains(payload["redirect_to"], "/account/bind/email/user-1") {
		t.Fatalf("凭证未携带服务端绑定意图：%q", payload["redirect_to"])
	}

	// 2) 匿名点击该链接 → 401，且不下发任何 cookie。
	token := bindToken(t, ob.msgs[0])
	verifyURL := srv.URL + "/api/v1/auth/magic-link/verify?token=" + url.QueryEscape(token)
	res2, err := client.Get(verifyURL)
	if err != nil {
		t.Fatal(err)
	}
	_ = res2.Body.Close()
	if res2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("匿名点击绑定凭证 want 401, got %d", res2.StatusCode)
	}
	if len(res2.Cookies()) != 0 {
		t.Fatalf("匿名点击不应下发 cookie，got %+v", res2.Cookies())
	}

	// 3) 重新生成一条，用正确会话点击 → 302 到账号页，仍不下发 cookie。
	req3, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/auth/email/bind",
		stringReader(`{"email":"bind2@example.com"}`))
	req3.AddCookie(cookie)
	req3.Header.Set("Content-Type", "application/json")
	res3, err := client.Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	_ = res3.Body.Close()
	token3 := bindToken(t, ob.msgs[1])
	req4, _ := http.NewRequest(http.MethodGet,
		srv.URL+"/api/v1/auth/magic-link/verify?token="+url.QueryEscape(token3), nil)
	req4.AddCookie(cookie) // 顶层导航会带 SameSite=Lax cookie
	res4, err := client.Do(req4)
	if err != nil {
		t.Fatal(err)
	}
	_ = res4.Body.Close()
	if res4.StatusCode != http.StatusFound {
		t.Fatalf("带会话点击 want 302, got %d", res4.StatusCode)
	}
	if got := res4.Header.Get("Location"); got != "/account?bind=email&ok=1" {
		t.Fatalf("绑定落点不正确：%q", got)
	}
	if len(res4.Cookies()) != 0 {
		t.Fatalf("绑定绝不能下发新 cookie，got %+v", res4.Cookies())
	}

	// 4) 当前会话仍然有效（未被覆盖/注销）。
	req5, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/auth/me", nil)
	req5.AddCookie(cookie)
	res5, err := client.Do(req5)
	if err != nil {
		t.Fatal(err)
	}
	_ = res5.Body.Close()
	if res5.StatusCode != http.StatusOK {
		t.Fatalf("绑定后原会话应仍有效，got %d", res5.StatusCode)
	}
}

// 公开登录入口伪造绑定 redirect_to：必须回落 /，走普通登录而不是绑定。
func TestPublicMagicLinkRejectsForgedBindRedirect(t *testing.T) {
	store := newBindHTTPStore("user-1", "me@example.com", true)
	srv, ob := newBindServer(t, store, nil)
	cookie := seedBindSession(t, store, "user-1")
	client := noRedirectClient()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/auth/magic-link",
		stringReader(`{"email":"attacker@example.com","redirect_to":"/account/bind/email/user-1"}`))
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("公开申请 want 200（防枚举同响应）, got %d", res.StatusCode)
	}
	if len(ob.msgs) != 1 {
		t.Fatalf("want 1 outbox msg, got %d", len(ob.msgs))
	}
	var payload map[string]string
	_ = json.Unmarshal([]byte(ob.msgs[0].Payload), &payload)
	if payload["redirect_to"] != "/" {
		t.Fatalf("伪造绑定意图未回落 /：%q", payload["redirect_to"])
	}

	// v0.5：公开申请伪造的绑定意图被回落为**普通登录凭证**——payload 只有
	// code、不含 link（link 仅服务端签发的绑定凭证携带），天然无法走绑定分支。
	if payload["link"] != "" {
		t.Fatalf("伪造凭证不得携带 link：%q", payload["link"])
	}
	if payload["code"] == "" {
		t.Fatal("回落为登录凭证后 payload 应含 code")
	}
	// 链接入口只放行绑定凭证；伪造 token 走该入口一律 400，不下发 cookie。
	req2, _ := http.NewRequest(http.MethodGet,
		srv.URL+"/api/v1/auth/magic-link/verify?token=forged-bind-token", nil)
	req2.AddCookie(cookie)
	res2, err := client.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	_ = res2.Body.Close()
	if res2.StatusCode != http.StatusBadRequest {
		t.Fatalf("伪造凭证走链接入口应 400，got %d", res2.StatusCode)
	}
	if len(res2.Cookies()) != 0 {
		t.Fatal("被拒的链接入口不得下发 session cookie")
	}
}

func TestBindConflictMapsTo409(t *testing.T) {
	store := newBindHTTPStore("user-1", "", false)
	store.bindErr = account.ErrBindConflict
	srv, ob := newBindServer(t, store, nil)
	cookie := seedBindSession(t, store, "user-1")
	client := noRedirectClient()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/auth/email/bind",
		stringReader(`{"email":"taken@example.com"}`))
	req.AddCookie(cookie)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	// 申请阶段不查重（避免枚举）；冲突在点击链接时呈现。
	if res.StatusCode != http.StatusOK {
		t.Fatalf("申请阶段应仍返回 200，got %d", res.StatusCode)
	}
	req2, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/auth/magic-link/verify?token="+
		url.QueryEscape(bindToken(t, ob.msgs[0])), nil)
	req2.AddCookie(cookie)
	res2, err := client.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	_ = res2.Body.Close()
	// 已登录用户点击绑定链接撞冲突：不写 JSON 错误页，302 回账号页由前端展示
	// 「注销旧账号释放 / 联系站长合并」两条路径（F-04 §6 / E-04-16）。
	if res2.StatusCode != http.StatusFound {
		t.Fatalf("绑定冲突 want 302 回账号页, got %d", res2.StatusCode)
	}
	if got := res2.Header.Get("Location"); got != "/account?bind_error=E-04-16" {
		t.Fatalf("绑定冲突落点不正确：%q", got)
	}
	if len(res2.Cookies()) != 0 {
		t.Fatal("绑定冲突不得下发新 cookie")
	}
}

func TestGitHubBindStartUnconfigured(t *testing.T) {
	store := newBindHTTPStore("user-1", "me@example.com", true)
	srv, _ := newBindServer(t, store, nil)
	cookie := seedBindSession(t, store, "user-1")

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/auth/github/bind/start", nil)
	req.AddCookie(cookie)
	res, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("未配置 GitHub 凭据 want 503, got %d", res.StatusCode)
	}
}
