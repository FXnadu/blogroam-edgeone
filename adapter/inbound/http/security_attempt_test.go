package httpapi

// security_attempt_test.go 覆盖 X-04 的两条认证防线：
//   1. clientIP 不再无条件信任客户端可控的 X-Forwarded-For；
//   2. 按邮箱的申请 / 失败次数上限，补上 IP 速率限制的盲区。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientIPIgnoresSpoofedXFFOnDirectConnection(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/magic-link", nil)
	r.RemoteAddr = "203.0.113.7:51234"
	r.Header.Set("X-Forwarded-For", "6.6.6.6, 7.7.7.7")
	if got := clientIP(r); got != "203.0.113.7" {
		t.Errorf("直连时伪造 XFF 不应生效，clientIP = %q", got)
	}
}

func TestClientIPTrustsLoopbackProxyOnly(t *testing.T) {
	for _, remote := range []string{"127.0.0.1:44122", "[::1]:44122"} {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/magic-link", nil)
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
		strings.NewReader(`{"email":"`+email+`","code":"000000"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://127.0.0.1:4321")
	r.RemoteAddr = "203.0.113.9:50000"
	return r
}

func TestAuthAttemptGuardLocksAfterRepeatedFailures(t *testing.T) {
	s := &server{}
	h := s.authAttemptGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 模拟用例层「验证码错误」；body 已被中间件读回，handler 要能再读。
		w.WriteHeader(http.StatusUnauthorized)
	}))
	const path = "/api/v1/auth/magic-link/verify-code"
	for i := 1; i <= authMaxFailures; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, authRequest(path, "alice@example.com"))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("第 %d 次失败应透传 401，得到 %d", i, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, authRequest(path, "alice@example.com"))
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("超过失败上限后应锁定 429，得到 %d", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("429 应带 Retry-After")
	}

	// 锁定按邮箱隔离：另一个邮箱不受影响。
	other := httptest.NewRecorder()
	h.ServeHTTP(other, authRequest(path, "bob@example.com"))
	if other.Code != http.StatusUnauthorized {
		t.Errorf("锁定不应波及其他邮箱，得到 %d", other.Code)
	}
}

func TestAuthAttemptGuardSuccessResetsFailures(t *testing.T) {
	s := &server{}
	status := http.StatusUnauthorized
	h := s.authAttemptGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
	}))
	const path = "/api/v1/auth/magic-link/verify-code"
	for i := 0; i < authMaxFailures-1; i++ {
		h.ServeHTTP(httptest.NewRecorder(), authRequest(path, "carol@example.com"))
	}
	status = http.StatusOK
	ok := httptest.NewRecorder()
	h.ServeHTTP(ok, authRequest(path, "carol@example.com"))
	if ok.Code != http.StatusOK {
		t.Fatalf("登录成功应透传 200，得到 %d", ok.Code)
	}
	status = http.StatusUnauthorized
	for i := 0; i < authMaxFailures-1; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, authRequest(path, "carol@example.com"))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("成功后应重新计数，第 %d 次得到 %d", i+1, rec.Code)
		}
	}
}

func TestAuthAttemptGuardCapsApplications(t *testing.T) {
	s := &server{}
	h := s.authAttemptGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	const path = "/api/v1/auth/magic-link"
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
}

func TestAuthAttemptGuardRejectsOversizedBody(t *testing.T) {
	s := &server{}
	h := s.authAttemptGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/magic-link/verify-code",
		strings.NewReader(strings.Repeat("x", authBodyLimit+1)))
	r.RemoteAddr = "203.0.113.9:50000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("超大请求体应 413，得到 %d", rec.Code)
	}
}

// 验证码输错是 400（E-04-08 / E-04-09），同样要计入失败次数，
// 否则 6 位码的按邮箱锁定永远不会触发。
func TestAuthAttemptGuardCountsVerifyCode400(t *testing.T) {
	s := &server{}
	h := s.authAttemptGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	const path = "/api/v1/auth/magic-link/verify-code"
	for i := 1; i <= authMaxFailures; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, authRequest(path, "erin@example.com"))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("第 %d 次错码应透传 400，得到 %d", i, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, authRequest(path, "erin@example.com"))
	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("错码累计到上限后应锁定 429，得到 %d", rec.Code)
	}
}

// 密码猜错不能连带锁死同一邮箱的验证码登录。
func TestAuthAttemptGuardPasswordFailureDoesNotLockCodeVerify(t *testing.T) {
	s := &server{}
	h := s.authAttemptGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/password/login" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	for i := 1; i <= authMaxFailures; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, authRequest("/api/v1/auth/password/login", "frank@example.com"))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("第 %d 次密码错误应透传 401，得到 %d", i, rec.Code)
		}
	}
	// 密码登录进入锁定。
	locked := httptest.NewRecorder()
	h.ServeHTTP(locked, authRequest("/api/v1/auth/password/login", "frank@example.com"))
	if locked.Code != http.StatusTooManyRequests {
		t.Errorf("密码连续失败后应锁定 429，得到 %d", locked.Code)
	}
	// 验证码登录不受影响。
	code := httptest.NewRecorder()
	h.ServeHTTP(code, authRequest("/api/v1/auth/magic-link/verify-code", "frank@example.com"))
	if code.Code != http.StatusBadRequest {
		t.Errorf("密码锁定不应影响验证码登录，得到 %d", code.Code)
	}
}

// 验证码登录被锁后仍要允许重新申请验证码：锁定只挡「猜」，不挡「发」。
func TestAuthAttemptGuardLockedVerifyStillAllowsReapply(t *testing.T) {
	s := &server{}
	h := s.authAttemptGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/magic-link" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	const verifyPath = "/api/v1/auth/magic-link/verify-code"
	for i := 1; i <= authMaxFailures; i++ {
		h.ServeHTTP(httptest.NewRecorder(), authRequest(verifyPath, "grace@example.com"))
	}
	locked := httptest.NewRecorder()
	h.ServeHTTP(locked, authRequest(verifyPath, "grace@example.com"))
	if locked.Code != http.StatusTooManyRequests {
		t.Fatalf("验证码连续错码后应锁定 429，得到 %d", locked.Code)
	}
	reapply := httptest.NewRecorder()
	h.ServeHTTP(reapply, authRequest("/api/v1/auth/magic-link", "grace@example.com"))
	if reapply.Code != http.StatusOK {
		t.Errorf("锁定期内仍应允许重新申请验证码，得到 %d", reapply.Code)
	}
}
