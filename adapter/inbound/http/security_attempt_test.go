package httpapi

// security_attempt_test.go 覆盖 X-04 的两条防线：
//  1. clientIP 不再无条件信任客户端可控的 X-Forwarded-For；
//  2. 按邮箱的申请次数上限（v0.3 邮箱一次性令牌），补上 IP 速率限制的盲区。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientIPIgnoresSpoofedXFFOnDirectConnection(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/email/verify", nil)
	r.RemoteAddr = "203.0.113.7:51234"
	r.Header.Set("X-Forwarded-For", "6.6.6.6, 7.7.7.7")
	if got := clientIP(r); got != "203.0.113.7" {
		t.Errorf("直连时伪造 XFF 不应生效，clientIP = %q", got)
	}
}

func TestClientIPTrustsLoopbackProxyOnly(t *testing.T) {
	for _, remote := range []string{"127.0.0.1:44122", "[::1]:44122"} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/email/verify", nil)
		r.RemoteAddr = remote
		// Caddy 用 header_up 覆盖成单一值；这里故意带上伪造前缀，
		// 验证只采信最后一值。
		r.Header.Set("X-Forwarded-For", "6.6.6.6, 198.51.100.20")
		if got := clientIP(r); got != "198.51.100.20" {
			t.Errorf("RemoteAddr=%s 时应取 XFF 最后一值，得到 %q", remote, got)
		}
	}
}

func authRequest(path, email string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path,
		strings.NewReader(`{"email":"`+email+`","purpose":"verify_email"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://127.0.0.1:4321")
	r.RemoteAddr = "203.0.113.9:50000"
	return r
}

func TestAuthAttemptGuardCapsApplications(t *testing.T) {
	s := &server{}
	h := s.authAttemptGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	const path = "/api/v1/email/verify"
	for i := 1; i <= authMaxApplies; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, authRequest(path, "dave@example.com"))
		if rec.Code != http.StatusOK {
			t.Fatalf("第 %d 次申请应放行，得到 %d", i, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, authRequest(path, "dave@example.com"))
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("申请次数超限应 429，得到 %d", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 应带 Retry-After")
	}

	// 锁定按邮箱隔离：另一个邮箱不受影响。
	other := httptest.NewRecorder()
	h.ServeHTTP(other, authRequest(path, "erin@example.com"))
	if other.Code != http.StatusOK {
		t.Errorf("锁定不应波及其他邮箱，得到 %d", other.Code)
	}
}

func TestAuthAttemptGuardRejectsOversizedBody(t *testing.T) {
	s := &server{}
	h := s.authAttemptGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	r := httptest.NewRequest(http.MethodPost, "/api/v1/email/verify",
		strings.NewReader(strings.Repeat("x", authBodyLimit+1)))
	r.RemoteAddr = "203.0.113.9:50000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("超大请求体应 413，得到 %d", rec.Code)
	}
}
