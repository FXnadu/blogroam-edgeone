package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// T-3.3 剩余 / X-04 S-04：四档限流、429 错误码、写操作同源校验。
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
		"/api/v1/search":                 "search", // v1.15：公开搜索独立成档
		"/api/v1/auth/magic-link":        "strict",
		"/api/v1/auth/magic-link/verify": "strict",
		"/api/v1/auth/password/login":    "strict", // F-04 v0.6
		"/api/v1/auth/password":          "strict", // F-04 v0.6
		"/api/v1/submissions":            "strict",
		"/api/v1/feedback":               "strict", // F-15：匿名可提，严格档是唯一灌水成本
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

func TestRateLimitSearchTier(t *testing.T) {
	// 搜索独立档（X-01 §3 v1.15）：公开搜索 60 次/分，不与认证共用严格档。
	if got := DefaultSecurityConfig().Search; got != 60 {
		t.Fatalf("默认搜索档 = %d, want 60", got)
	}
	// 只挂 rateLimit 中间件 + 501 桩：骨架里 /search 的 handler 需要用例，
	// 直接打真实路由会 nil panic，与本测试想验证的「分档」无关。
	// 这里绕过 New()，故要自己调 normalize()：未设置的档位（含 v1.16 的单 IP
	// 总量闸）才取 X-01 §3 默认值，否则阈值 0 会让第二个请求就被总量闸拒掉。
	sec := SecurityConfig{Enabled: true, Strict: 1, Search: 2, Medium: 50, Loose: 50}
	sec.normalize()
	limiter := (&server{deps: Deps{Security: sec}}).rateLimit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotImplemented)
	}))
	limSrv := httptest.NewServer(limiter)
	defer limSrv.Close()

	for i := 0; i < 2; i++ {
		resp := doGet(t, limSrv.URL+"/api/v1/search?q=go", nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotImplemented {
			t.Fatalf("第 %d 次搜索 = %d, want 501", i+1, resp.StatusCode)
		}
	}
	over := doGet(t, limSrv.URL+"/api/v1/search?q=go", nil)
	if over.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("搜索超限应 429，实际 %d", over.StatusCode)
	}
	if code := errorCode(t, over); code != "E-02-06" {
		t.Fatalf("搜索限流码 = %q, want E-02-06", code)
	}

	// 搜索桶用满不影响认证端点：严格档独立计数。
	login := doGet(t, limSrv.URL+"/api/v1/auth/magic-link/verify", nil)
	defer login.Body.Close()
	if login.StatusCode != http.StatusNotImplemented {
		t.Fatalf("认证端点首次 = %d, want 501（搜索档不应影响严格档）", login.StatusCode)
	}
}

// TestRateLimitIPAggregateGate 覆盖 X-01 §3 v1.16 的单 IP 总量闸。
// 触发场景是实测出来的：分端点桶按「IP + 具体路径」计数，换一个路径就多领一份配额——
// 同一 IP 打 1500 个不同 /api/v1/blogs/{id} 一条 429 都没有。总量闸不看路径，
// 只按 IP 计数，专门压这类路径枚举。
func TestRateLimitIPAggregateGate(t *testing.T) {
	const agg = 5
	srv := httptest.NewServer(New(Deps{Security: SecurityConfig{
		Enabled: true, Strict: 100, Search: 100, Medium: 100, Loose: 100, IPAggregate: agg,
	}}))
	defer srv.Close()

	// 每个路径各打一次（走 501 占位路由，只验限流不验业务）：分端点桶全部在阈值内，
	// 只有总量闸能拦住第 agg+1 个。
	for i := 0; i < agg; i++ {
		path := fmt.Sprintf("%s/api/v1/whatever/%d", srv.URL, i)
		resp := doGet(t, path, nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotImplemented {
			t.Fatalf("第 %d 个不同路径 = %d, want 501", i+1, resp.StatusCode)
		}
	}
	resp := doGet(t, srv.URL+"/api/v1/whatever/last", nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("超出单 IP 总量应 429，实际 %d", resp.StatusCode)
	}
	defer resp.Body.Close()
	var body errorBody
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Error.Code != "E-90-03" {
		t.Fatalf("总量闸错误码 = %q, want E-90-03", body.Error.Code)
	}
	// class 区分两道桶：运维看日志才能判断是被总量闸还是被分端点档拦的（X-04 S-09）。
	if got := body.Error.Details["class"]; got != "ip_total" {
		t.Fatalf("details.class = %v, want ip_total", got)
	}
	if got := resp.Header.Get("Retry-After"); got != "60" {
		t.Fatalf("Retry-After = %q, want 60", got)
	}

	// 总量桶按 IP 分桶，且 key 命名空间不与分端点桶相撞。
	lim := newRateLimiter()
	for i := 0; i < agg; i++ {
		if !lim.allow(ipTotalKey("203.0.113.9"), agg, time.Minute) {
			t.Fatalf("同 IP 第 %d 次应放行", i+1)
		}
	}
	if lim.allow(ipTotalKey("203.0.113.9"), agg, time.Minute) {
		t.Fatal("单 IP 总量用满后应拒绝")
	}
	if !lim.allow(ipTotalKey("198.51.100.7"), agg, time.Minute) {
		t.Fatal("总量闸应按 IP 分桶：另一个 IP 不受影响")
	}
	if !lim.allow("198.51.100.7|/api/v1/feed", agg, time.Minute) {
		t.Fatal("总量桶 key 不应与分端点桶 key 相撞")
	}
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
