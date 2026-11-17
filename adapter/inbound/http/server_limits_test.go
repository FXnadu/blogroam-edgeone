package httpapi

// server_limits_test.go 覆盖批次 C 的三条入口层回归：
// 请求体上限、安全响应头、缓存命中不再绕过限流。

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLimitRequestBody(t *testing.T) {
	var readErr error
	h := limitRequestBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, readErr = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/submissions",
		strings.NewReader(strings.Repeat("x", authBodyLimit+1)))
	h.ServeHTTP(httptest.NewRecorder(), req)
	if readErr == nil {
		t.Fatal("超限请求体应被 MaxBytesReader 截断")
	}
	var maxErr *http.MaxBytesError
	if !errors.As(readErr, &maxErr) {
		t.Errorf("应返回 *http.MaxBytesError，得到 %T: %v", readErr, readErr)
	}

	// 非 API 路径不受该中间件影响（静态资源由 Caddy 直发，这里只验证透传）。
	plain := 0
	plainHandler := limitRequestBody(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err == nil {
			plain = len(b)
		}
	}))
	body := strings.Repeat("y", 128)
	plainHandler.ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodPost, "/healthz", strings.NewReader(body)))
	if plain != len(body) {
		t.Errorf("非 API 路径 body 应完整透传，得到 %d 字节", plain)
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	rec := httptest.NewRecorder()
	New(Deps{}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	for k, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "strict-origin-when-cross-origin",
		"Permissions-Policy":     "camera=(), microphone=(), geolocation=()",
	} {
		if got := rec.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

type alwaysHitCache struct{ body []byte }

func (c *alwaysHitCache) Get(string) ([]byte, bool)    { return c.body, true }
func (c *alwaysHitCache) Put(string, []byte, []string) {}

func TestCacheHitDeclaresVaryCookie(t *testing.T) {
	h := New(Deps{Cache: &alwaysHitCache{body: []byte(`{"items":[]}`)}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/feed", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Cache") != "hit" {
		t.Fatalf("应命中缓存，status=%d X-Cache=%q", rec.Code, rec.Header().Get("X-Cache"))
	}
	if got := rec.Header().Get("Vary"); got != "Cookie" {
		t.Errorf("Vary = %q, want Cookie", got)
	}
}

func TestCacheHitDoesNotBypassRateLimit(t *testing.T) {
	sec := DefaultSecurityConfig()
	sec.Loose = 1 // 公开读每 IP 每分钟仅 1 次
	h := New(Deps{
		Cache:    &alwaysHitCache{body: []byte(`{"items":[]}`)},
		Security: sec,
	})
	get := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/feed", nil))
		return rec
	}
	if first := get(); first.Code != http.StatusOK {
		t.Fatalf("第一次应命中缓存 200，得到 %d", first.Code)
	}
	// 修复前缓存中间件排在限流之前，命中直接 return，第二次仍会是 200。
	if second := get(); second.Code != http.StatusTooManyRequests {
		t.Errorf("缓存命中不应绕过限流，第二次得到 %d（期望 429）", second.Code)
	}
}
