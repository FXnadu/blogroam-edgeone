package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// T-3.3 剩余 / X-04 S-04：三档限流、429 错误码、写操作同源校验。
// 用占位端点做载体，避免依赖读路径用例；骨架 New(Deps{}) 保持零行为变化。

func doGet(t *testing.T, url string, headers map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	return resp
}

func doPost(t *testing.T, url string, headers map[string]string, cookie *http.Cookie) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	return resp
}

func errorCode(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	var body errorBody
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	return body.Error.Code
}

func TestRateLimitLooseBucket(t *testing.T) {
	srv := httptest.NewServer(New(Deps{Security: SecurityConfig{
		Enabled: true, Strict: 50, Medium: 50, Loose: 2,
	}}))
	defer srv.Close()
	path := srv.URL + "/api/v1/whatever/new"

	for i := 0; i < 2; i++ {
		resp := doGet(t, path, nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotImplemented {
			t.Fatalf("第 %d 次请求 = %d, want 501", i+1, resp.StatusCode)
		}
	}
	resp := doGet(t, path, nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("超限应 429，实际 %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Retry-After"); got != "60" {
		t.Fatalf("Retry-After = %q, want 60", got)
	}
	if code := errorCode(t, resp); code != "E-90-03" {
		t.Fatalf("错误码 = %q, want E-90-03", code)
	}
}

func TestRateLimitStrictClassAndSearchCode(t *testing.T) {
	classes := map[string]string{
		"/api/v1/search":                 "strict",
		"/api/v1/auth/magic-link":        "strict",
		"/api/v1/auth/magic-link/verify": "strict",
		"/api/v1/auth/password/login":    "strict", // F-04 v0.6
		"/api/v1/auth/password":          "strict", // F-04 v0.6
		"/api/v1/submissions":            "strict",
		"/api/v1/admin/stats":            "medium",
		"/api/v1/feed":                   "loose",
	}
	s := &server{deps: Deps{Security: DefaultSecurityConfig()}}
	for path, want := range classes {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		got, _ := s.securityClass(r)
		if got != want {
			t.Fatalf("%s 分档 = %s, want %s", path, got, want)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/blogs/B1", nil)
	if got, _ := s.securityClass(r); got != "medium" {
		t.Fatalf("写端点分档 = %s, want medium", got)
	}
	if code := rateLimitErrorCode("/api/v1/search"); code != "E-02-06" {
		t.Fatalf("搜索限流码 = %q, want E-02-06", code)
	}
	if code := rateLimitErrorCode("/api/v1/feed"); code != "E-90-03" {
		t.Fatalf("通用限流码 = %q, want E-90-03", code)
	}

	// 严格档阈值单独生效（1 次/分）。
	srv := httptest.NewServer(New(Deps{Security: SecurityConfig{
		Enabled: true, Strict: 1, Medium: 50, Loose: 50,
	}}))
	defer srv.Close()
	first := doGet(t, srv.URL+"/api/v1/auth/magic-link/verify", nil)
	first.Body.Close()
	if first.StatusCode != http.StatusNotImplemented {
		t.Fatalf("首次请求 = %d, want 501", first.StatusCode)
	}
	second := doGet(t, srv.URL+"/api/v1/auth/magic-link/verify", nil)
	if second.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("严格档第二次应 429，实际 %d", second.StatusCode)
	}
	second.Body.Close()
}

func TestSameOriginGuard(t *testing.T) {
	srv := httptest.NewServer(New(Deps{Security: SecurityConfig{
		Enabled: true, Strict: 100, Medium: 100, Loose: 100,
	}}))
	defer srv.Close()
	url := srv.URL + "/api/v1/whatever/new"

	// 跨站 Origin → 403。
	resp := doPost(t, url, map[string]string{"Origin": "https://evil.example"}, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("跨站写请求应 403，实际 %d", resp.StatusCode)
	}

	// 同源 Origin → 放行到占位端点。
	resp = doPost(t, url, map[string]string{"Origin": srv.URL}, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("同源写请求应放行，实际 %d", resp.StatusCode)
	}

	// Referer 也可作为来源；可信域名（PUBLIC_BASE_URL）同样放行。
	trusted := httptest.NewServer(New(Deps{Security: SecurityConfig{
		Enabled: true, Strict: 100, Medium: 100, Loose: 100,
		TrustedOrigins: []string{"https://blogroam.example"},
	}}))
	defer trusted.Close()
	resp = doPost(t, trusted.URL+"/api/v1/whatever/new",
		map[string]string{"Origin": "https://blogroam.example"}, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("可信来源应放行，实际 %d", resp.StatusCode)
	}

	// 非浏览器客户端：无来源头且无会话 cookie → 放行；带 cookie → 拒绝。
	resp = doPost(t, url, nil, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("无来源头且无 cookie 应放行，实际 %d", resp.StatusCode)
	}
	resp = doPost(t, url, nil, &http.Cookie{Name: sessionCookieName, Value: "abc"})
	if code := errorCode(t, resp); code != "E-90-04" {
		t.Fatalf("带 cookie 的跨站写请求码 = %q, want E-90-04", code)
	}

	// GET 不做同源校验。
	resp = doGet(t, url, map[string]string{"Origin": "https://evil.example"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotImplemented {
		t.Fatalf("GET 不应被同源校验拦截，实际 %d", resp.StatusCode)
	}
}

func TestSecurityDisabledByDefault(t *testing.T) {
	srv := httptest.NewServer(New(Deps{}))
	defer srv.Close()
	for i := 0; i < 5; i++ {
		resp := doPost(t, srv.URL+"/api/v1/whatever/new",
			map[string]string{"Origin": "https://evil.example"}, nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotImplemented {
			t.Fatalf("骨架未启用安全中间件时不应拦截，实际 %d", resp.StatusCode)
		}
	}
}

func TestHostOnlyNormalization(t *testing.T) {
	cases := map[string]string{
		"https://blogroam.example": "blogroam.example",
		"http://127.0.0.1:8090":    "127.0.0.1",
		"EXAMPLE.com":              "example.com",
		"blogroam.example:443":     "blogroam.example",
		"[::1]:8080":               "::1",
	}
	for in, want := range cases {
		if got := hostOnly(in); got != want {
			t.Fatalf("hostOnly(%q) = %q, want %q", in, got, want)
		}
	}
}
