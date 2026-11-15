package account

// 2026-11-15 前后台入口隔离的用例层验证：账号共用一份数据库，但
//   - 管理员账号不能从 reader 入口签发会话；
//   - 普通账号不能从 console 入口签发会话；
//   - scope 锁在一次性凭证里（验证码 / OAuth state），验证阶段客户端改不了；
//   - 两个入口的 redirect_to 白名单互不相通。

import (
	"context"
	"errors"
	"testing"

	"blogroam/core/model"
)

func TestSanitizeRedirectForConsoleScope(t *testing.T) {
	cases := []struct {
		in       string
		want     string
		rejected bool
	}{
		{"", "/admin", false},
		{"/admin", "/admin", false},
		{"/admin/login", "/admin/login", false},
		{"/", "/admin", true},
		{"/admin/queues", "/admin", true},
		{"/ops", "/admin", true},
		{"/blogs", "/admin", true},
		{"https://evil.example", "/admin", true},
		{"/account/bind/email/u1", "/admin", true}, // 服务端内部前缀，公开入口一律拒绝
	}
	for _, c := range cases {
		got, rejected := sanitizeRedirectFor(c.in, model.ScopeConsole)
		if got != c.want || rejected != c.rejected {
			t.Errorf("sanitizeRedirectFor(%q, console) = (%q, %v), want (%q, %v)",
				c.in, got, rejected, c.want, c.rejected)
		}
	}
}

func TestIssueSessionScopeMatrix(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name         string
		role         model.Role
		scope        model.SessionScope
		redirectTo   string
		wantErr      error
		wantScope    model.SessionScope
		wantRedirect string
	}{
		{"博主从前台登录", model.RoleBlogger, model.ScopeReader, "/", nil, model.ScopeReader, "/"},
		{"管理员从前台登录被拒", model.RoleAdmin, model.ScopeReader, "/", ErrReaderScopeForbidden, "", ""},
		{"管理员从后台登录", model.RoleAdmin, model.ScopeConsole, "/admin", nil, model.ScopeConsole, "/admin"},
		{"博主从后台登录被拒", model.RoleBlogger, model.ScopeConsole, "/admin", ErrConsoleScopeForbidden, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			store := newFakeStore()
			uc := newTestUC(store, nil, nil)
			user := &User{
				ID: model.UserID("u-" + c.name), DisplayName: "Tester",
				Role: c.role, Status: model.AccountActive,
			}
			res, err := uc.issueSession(ctx, user, c.redirectTo, c.scope)
			if c.wantErr != nil {
				if !errors.Is(err, c.wantErr) {
					t.Fatalf("issueSession err = %v, want %v", err, c.wantErr)
				}
				if len(store.sessions) != 0 {
					t.Fatal("被拒绝的登录不应签发任何会话")
				}
				return
			}
			if err != nil {
				t.Fatalf("issueSession: %v", err)
			}
			if res.Principal.Scope != c.wantScope {
				t.Errorf("Principal.Scope = %q, want %q", res.Principal.Scope, c.wantScope)
			}
			if res.RedirectTo != c.wantRedirect {
				t.Errorf("RedirectTo = %q, want %q", res.RedirectTo, c.wantRedirect)
			}
			if len(store.sessions) != 1 {
				t.Fatalf("sessions = %d, want 1", len(store.sessions))
			}
			for _, row := range store.sessions {
				if row.s.Scope != c.wantScope {
					t.Errorf("persisted Session.Scope = %q, want %q", row.s.Scope, c.wantScope)
				}
			}
		})
	}
}

// 验证码凭证：scope 随凭证落库，VerifyMagicCodeFor 不接受请求体覆盖。
func TestMagicLinkScopeLockedByCredential(t *testing.T) {
	ctx := context.Background()
	const email = "admin@example.com"

	newUC := func() (*UseCase, *fakeStore) {
		store := newFakeStore()
		store.byEmail[email] = &User{
			ID: "u-admin", DisplayName: "Admin", Email: email,
			Role: model.RoleAdmin, Status: model.AccountActive, HasEmail: true,
		}
		return newTestUC(store, nil, nil), store
	}

	// console 凭证：管理员账号可以登录，且拿到 console 会话。
	{
		uc, store := newUC()
		if err := uc.RequestMagicLinkFor(ctx, email, "/admin", model.ScopeConsole); err != nil {
			t.Fatalf("RequestMagicLinkFor(console): %v", err)
		}
		code := firstMagicCode(t, store)
		if firstMagicScope(store) != model.ScopeConsole {
			t.Fatal("console 申请没有把 scope 写进凭证")
		}
		res, err := uc.VerifyMagicCodeFor(ctx, email, code, "")
		if err != nil {
			t.Fatalf("VerifyMagicCodeFor(console): %v", err)
		}
		if res.Principal.Scope != model.ScopeConsole || res.RedirectTo != "/admin" {
			t.Fatalf("console 登录结果 = (scope=%q, redirect=%q)", res.Principal.Scope, res.RedirectTo)
		}
	}

	// reader 凭证：同一个管理员账号必须被拒，不能靠验证请求改变入口。
	{
		uc, store := newUC()
		if err := uc.RequestMagicLink(ctx, email, "/"); err != nil {
			t.Fatalf("RequestMagicLink(reader): %v", err)
		}
		code := firstMagicCode(t, store)
		if _, err := uc.VerifyMagicCodeFor(ctx, email, code, ""); !errors.Is(err, ErrReaderScopeForbidden) {
			t.Fatalf("reader 凭证登录管理员 err = %v, want ErrReaderScopeForbidden", err)
		}
	}
}

func firstMagicCode(t *testing.T, store *fakeStore) string {
	t.Helper()
	for hash, row := range store.magic {
		_ = row
		return CodeOfTokenHash(hash)
	}
	t.Fatal("magic_links 为空")
	return ""
}

func firstMagicScope(store *fakeStore) model.SessionScope {
	for _, row := range store.magic {
		return NormalizeScope(row.ml.Scope)
	}
	return ""
}

// GitHub state：scope 与净化后的落点一起持久化，回调阶段从 state 读回。
func TestGitHubStartForLocksScope(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name       string
		scope      model.SessionScope
		redirectTo string
		wantScope  model.SessionScope
		wantPath   string
	}{
		{"后台入口", model.ScopeConsole, "/admin", model.ScopeConsole, "/admin"},
		{"读者入口拒绝后台落点", model.ScopeReader, "/admin", model.ScopeReader, "/"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			store := newFakeStore()
			uc := newTestUC(store, &fakeGitHub{configured: true}, nil)
			if _, err := uc.GitHubStartFor(ctx, c.redirectTo, c.scope); err != nil {
				t.Fatalf("GitHubStartFor: %v", err)
			}
			if len(store.states) != 1 {
				t.Fatalf("oauth_states = %d, want 1", len(store.states))
			}
			for _, row := range store.states {
				if NormalizeScope(row.st.Scope) != c.wantScope {
					t.Errorf("state.Scope = %q, want %q", row.st.Scope, c.wantScope)
				}
				if row.st.RedirectTo != c.wantPath {
					t.Errorf("state.RedirectTo = %q, want %q", row.st.RedirectTo, c.wantPath)
				}
			}
		})
	}
}
