package oauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"blogroam/core/usecase/account"
)

func TestConfigured(t *testing.T) {
	if New("id", "secret", "https://app.example/cb").Configured() != true {
		t.Fatal("fully configured client should report true")
	}
	for _, c := range []*Client{
		New("", "secret", "https://app.example/cb"),
		New("id", "", "https://app.example/cb"),
		New("id", "secret", ""),
	} {
		if c.Configured() {
			t.Fatal("missing credential should report false (no panic)")
		}
	}
}

func TestAuthURLUsesFixedRedirectAndS256PKCE(t *testing.T) {
	c := New("cid", "secret", "https://app.example/api/v1/auth/github/callback")
	u, err := url.Parse(c.AuthURL("state-abc", "challenge-xyz"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("client_id") != "cid" {
		t.Fatalf("client_id = %q", q.Get("client_id"))
	}
	// redirect_uri 必须来自配置，不能由请求参数覆盖（X-04 S-04）。
	if q.Get("redirect_uri") != "https://app.example/api/v1/auth/github/callback" {
		t.Fatalf("redirect_uri = %q", q.Get("redirect_uri"))
	}
	if q.Get("state") != "state-abc" || q.Get("code_challenge") != "challenge-xyz" ||
		q.Get("code_challenge_method") != "S256" {
		t.Fatalf("PKCE parameters missing: %v", q)
	}
}

func TestExchangeSuccessAndIdentity(t *testing.T) {
	var gotVerifier string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			gotVerifier = r.Form.Get("code_verifier")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"gho_SECRET","token_type":"bearer"}`))
		case "/user":
			if r.Header.Get("Authorization") != "Bearer gho_SECRET" {
				t.Errorf("missing bearer token on /user")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":583231,"login":"octocat","email":""}`))
		case "/emails":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"email":"octo@example.com","primary":true,"verified":true}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := New("cid", "secret", "https://app.example/cb",
		WithEndpoints(srv.URL+"/authorize", srv.URL+"/token", srv.URL+"/user", srv.URL+"/emails"))
	id, err := c.Exchange(context.Background(), "code-1", "verifier-1")
	if err != nil {
		t.Fatalf("Exchange: %v", err)
	}
	if gotVerifier != "verifier-1" {
		t.Fatal("PKCE verifier was not sent to token endpoint")
	}
	if id.ID != "583231" || id.Login != "octocat" || id.Email != "octo@example.com" {
		t.Fatalf("identity = %+v", id)
	}
}

func TestExchangeRejectedOnTokenError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":"bad_verification_code"}`))
	}))
	defer srv.Close()

	c := New("cid", "secret", "https://app.example/cb",
		WithEndpoints(srv.URL+"/a", srv.URL+"/token", srv.URL+"/user", srv.URL+"/emails"))
	if _, err := c.Exchange(context.Background(), "expired", "v"); !errors.Is(err, account.ErrOAuthRejected) {
		t.Fatalf("want ErrOAuthRejected, got %v", err)
	}
}

func TestExchangeUnavailableOn5xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	c := New("cid", "secret", "https://app.example/cb",
		WithEndpoints(srv.URL+"/a", srv.URL+"/token", srv.URL+"/user", srv.URL+"/emails"))
	if _, err := c.Exchange(context.Background(), "code", "v"); !errors.Is(err, account.ErrOAuthUnavailable) {
		t.Fatalf("want ErrOAuthUnavailable, got %v", err)
	}
}
