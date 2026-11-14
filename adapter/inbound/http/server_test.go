package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthz(t *testing.T) {
	srv := httptest.NewServer(New(Deps{}))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatalf("get /healthz: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["status"] != "ok" {
		t.Fatalf("body = %v", body)
	}
	if resp.Header.Get("X-Request-Id") == "" {
		t.Fatal("missing X-Request-Id header")
	}
}

func TestAPIPlaceholderReturns501WithTaskHint(t *testing.T) {
	// T-3.1 / T-3.3 / T-3.4 已实现：读端点不再 501（见 handlers_test.go）；
	// 这里只验证剩余冻结端点的占位。
	srv := httptest.NewServer(New(Deps{}))
	defer srv.Close()

	for path, wantTask := range map[string]string{
		"/api/v1/claims/x":      "T-4.3",
		"/api/v1/submissions":   "T-4.1",
		"/api/v1/notifications": "T-2.4",
		"/api/v1/auth/me":       "T-2.1",
		"/api/v1/admin/stats":   "T-5.1",
		"/api/v1/whatever/new":  "T-3.x",
	} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("get %s: %v", path, err)
		}
		var body errorBody
		_ = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotImplemented {
			t.Fatalf("%s: status = %d, want 501", path, resp.StatusCode)
		}
		if body.Error.Code != "E-90-01" {
			t.Fatalf("%s: code = %q, want E-90-01", path, body.Error.Code)
		}
		if body.Error.Details["task"] != wantTask {
			t.Fatalf("%s: task hint = %v, want %s", path, body.Error.Details["task"], wantTask)
		}
		if body.Error.RequestID == "" {
			t.Fatalf("%s: missing request_id", path)
		}
	}
}
