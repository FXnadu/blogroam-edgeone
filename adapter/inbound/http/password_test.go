package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"blogroam/core/usecase/account"
)

// F-04 v0.6 密码登录的 HTTP 集成测试（零 DB / 零网络）。
// 覆盖：设置 → 登录闭环（cookie / redirect_to / has_password）、三种登录
// 失败形态响应完全一致（防枚举）、设密端点的鉴权与校验错误映射。

// newAuthPasswordServer 返回带可控 store 与 outbox 的服务器
// （newAuthServer 的变体，便于复用验证码链路建会话 + 断言库内状态）。
func newAuthPasswordServer(t *testing.T) (*httptest.Server, *authFakeStore, *authFakeOutbox) {
	t.Helper()
	store := newAuthFakeStore()
	ob := &authFakeOutbox{}
	clk := authFakeClock{t: time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)}
	uc := account.New(store, nil, ob, clk, account.Config{
		MagicLinkTTL: 15 * time.Minute, OAuthStateTTL: 10 * time.Minute,
		SessionTTLDays: 30, CookieSecure: false,
	})
	srv := httptest.NewServer(New(Deps{Account: uc, Options: DefaultOptions()}))
	t.Cleanup(srv.Close)
	return srv, store, ob
}

// loginByCode 用验证码链路建一个会话（真实入口，不直接种 cookie），
// 返回该会话 cookie；同时隐式创建 byEmail 账号。
func loginByCode(t *testing.T, srv *httptest.Server, ob *authFakeOutbox, email string) *http.Cookie {
	t.Helper()
	resp := postMagicLink(t, srv, email, "/")
	resp.Body.Close()
	code := magicCode(t, ob.msgs[len(ob.msgs)-1])
	body, _ := json.Marshal(map[string]string{"email": email, "code": code})
	verify, err := http.Post(srv.URL+"/api/v1/auth/magic-link/verify-code",
		"application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer verify.Body.Close()
	if verify.StatusCode != http.StatusOK {
		t.Fatalf("verify-code: status=%d body=%s", verify.StatusCode, readBody(t, verify))
	}
	for _, c := range verify.Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	t.Fatal("verify-code did not set session cookie")
	return nil
}

func postJSON(t *testing.T, srv *httptest.Server, path string, body any, cookie *http.Cookie) *http.Response {
	t.Helper()
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func sessionCookieOf(t *testing.T, resp *http.Response) *http.Cookie {
	t.Helper()
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	return nil
}

// ---- 设置 → 密码登录 → /auth/me 闭环 ----

func TestAuthPasswordSetThenLoginFullFlow(t *testing.T) {
	srv, store, ob := newAuthPasswordServer(t)
	cookie := loginByCode(t, srv, ob, "pw@example.com")

	// 首次设置密码：不需要旧密码，登录会话即证明。
	set := postJSON(t, srv, "/api/v1/auth/password",
		map[string]string{"new_password": "correct horse battery"}, cookie)
	if set.StatusCode != http.StatusOK {
		t.Fatalf("set password: status=%d body=%s", set.StatusCode, readBody(t, set))
	}
	set.Body.Close()
	if hash := store.passwords["user-pw@example.com"]; hash == "" {
		t.Fatal("password hash not persisted in store")
	}

	// 密码登录成功：200 JSON + 新会话 cookie + 服务端净化的 redirect_to。
	login := postJSON(t, srv, "/api/v1/auth/password/login",
		map[string]string{"email": "pw@example.com", "password": "correct horse battery", "redirect_to": "/dashboard"}, nil)
	defer login.Body.Close()
	if login.StatusCode != http.StatusOK {
		t.Fatalf("password login: status=%d body=%s", login.StatusCode, readBody(t, login))
	}
	var payload struct {
		OK         bool   `json:"ok"`
		RedirectTo string `json:"redirect_to"`
	}
	if err := json.Unmarshal([]byte(readBody(t, login)), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.OK || payload.RedirectTo != "/dashboard" {
		t.Fatalf("payload = %+v", payload)
	}
	newCookie := sessionCookieOf(t, login)
	if newCookie == nil || newCookie.Value == "" || newCookie.Value == cookie.Value {
		t.Fatal("password login must issue a fresh session cookie")
	}

	// 新会话的 /auth/me 报告 has_password（账号页据此渲染「修改密码」入口）。
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/auth/me", nil)
	req.AddCookie(newCookie)
	meResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer meResp.Body.Close()
	var me struct {
		Email       string `json:"email"`
		HasPassword bool   `json:"has_password"`
	}
	if err := json.Unmarshal([]byte(readBody(t, meResp)), &me); err != nil {
		t.Fatal(err)
	}
	if me.Email != "pw@example.com" || !me.HasPassword {
		t.Fatalf("/auth/me = %+v, want has_password=true", me)
	}
}

// ---- 登录失败：三种形态的响应完全一致（E-04-18 防枚举）----

func TestAuthPasswordLoginFailuresUniform(t *testing.T) {
	srv, _, ob := newAuthPasswordServer(t)
	cookie := loginByCode(t, srv, ob, "uniform@example.com")
	set := postJSON(t, srv, "/api/v1/auth/password",
		map[string]string{"new_password": "correct horse battery"}, cookie)
	set.Body.Close()

	cases := []map[string]string{
		{"email": "uniform@example.com", "password": "wrong password"},
		{"email": "ghost@example.com", "password": "correct horse battery"},
		{"email": "uniform@example.com", "password": ""},
	}
	var firstCode, firstMessage string
	for i, c := range cases {
		resp := postJSON(t, srv, "/api/v1/auth/password/login", c, nil)
		body := readBody(t, resp)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("case %d: status=%d body=%s, want 401", i, resp.StatusCode, body)
		}
		var eb errorBody
		if err := json.Unmarshal([]byte(body), &eb); err != nil {
			t.Fatalf("case %d: body=%s not JSON: %v", i, body, err)
		}
		if eb.Error.Code != "E-04-18" {
			t.Fatalf("case %d: code=%q, want E-04-18", i, eb.Error.Code)
		}
		if resp.Header.Get("Set-Cookie") != "" {
			t.Fatalf("case %d: failed login must not set cookie", i)
		}
		if i == 0 {
			firstCode, firstMessage = eb.Error.Code, eb.Error.Message
		} else if eb.Error.Code != firstCode || eb.Error.Message != firstMessage {
			// request_id 天然逐请求不同，不在防枚举口径内（X-03 §1）。
			t.Fatalf("case %d: code/message differ: %q/%q vs %q/%q",
				i, eb.Error.Code, eb.Error.Message, firstCode, firstMessage)
		}
	}

	// 邮箱非法 → 400 E-04-05（与验证码登录同口径）。
	resp := postJSON(t, srv, "/api/v1/auth/password/login",
		map[string]string{"email": "not-an-email", "password": "x"}, nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(readBody(t, resp), "E-04-05") {
		t.Fatalf("invalid email: status=%d body=%s", resp.StatusCode, readBody(t, resp))
	}
}

// ---- 设密端点的鉴权 / 校验错误映射 ----

func TestAuthPasswordSetErrors(t *testing.T) {
	srv, _, ob := newAuthPasswordServer(t)
	cookie := loginByCode(t, srv, ob, "setter@example.com")

	// 未登录 → 401 E-04-10。
	resp := postJSON(t, srv, "/api/v1/auth/password",
		map[string]string{"new_password": "correct horse battery"}, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("anonymous set: status=%d", resp.StatusCode)
	}

	// 弱密码（过短）→ 400 E-04-19。
	resp = postJSON(t, srv, "/api/v1/auth/password",
		map[string]string{"new_password": "short"}, cookie)
	body := readBody(t, resp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "E-04-19") {
		t.Fatalf("weak password: status=%d body=%s", resp.StatusCode, body)
	}

	// 弱密码（超过 72 字节）→ 400 E-04-19。
	resp = postJSON(t, srv, "/api/v1/auth/password",
		map[string]string{"new_password": strings.Repeat("x", 73)}, cookie)
	body = readBody(t, resp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "E-04-19") {
		t.Fatalf("too long password: status=%d body=%s", resp.StatusCode, body)
	}

	// 首次设置成功，随后修改时旧密码错误 → 403 E-04-20。
	set := postJSON(t, srv, "/api/v1/auth/password",
		map[string]string{"new_password": "correct horse battery"}, cookie)
	set.Body.Close()
	change := postJSON(t, srv, "/api/v1/auth/password",
		map[string]string{"current_password": "wrong current", "new_password": "new password 42"}, cookie)
	body = readBody(t, change)
	change.Body.Close()
	if change.StatusCode != http.StatusForbidden || !strings.Contains(body, "E-04-20") {
		t.Fatalf("wrong current password: status=%d body=%s", change.StatusCode, body)
	}

	// 旧密码正确 → 200。
	change2 := postJSON(t, srv, "/api/v1/auth/password",
		map[string]string{"current_password": "correct horse battery", "new_password": "new password 42"}, cookie)
	change2.Body.Close()
	if change2.StatusCode != http.StatusOK {
		t.Fatalf("legit change: status=%d body=%s", change2.StatusCode, readBody(t, change2))
	}
}
