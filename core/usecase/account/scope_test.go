package account

// 2026-11-16 单一登录入口的用例层验证：
//   - 只有一个 /login，会话 scope 与落点由账号角色决定；
//   - 管理员登录 → console 会话 + /admin；其他账号 → reader 会话 + /；
//   - 公开登录入口只持久化固定落点，不接受客户端 redirect_to / scope；
//   - 管理端 requireAdmin 的双校验不在本文件，保持原样。

import (
	"context"
	"testing"

	"blogroam/core/model"
)

func TestIssueSessionRoleMatrix(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name         string
		role         model.Role
		wantScope    model.SessionScope
		wantRedirect string
	}{
		{"博主登录留在前台", model.RoleBlogger, model.ScopeReader, "/"},
		{"管理员登录直达后台", model.RoleAdmin, model.ScopeConsole, "/admin"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			store := newFakeStore()
			uc := newTestUC(store, nil, nil)
			user := &User{
				ID: model.UserID("u-" + c.name), DisplayName: "Tester",
				Role: c.role, Status: model.AccountActive,
			}
			res, err := uc.issueSession(ctx, user)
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

// 验证码登录：同一个公开入口，按账号角色分流，不靠凭证里的 scope。
func TestMagicLinkLoginRoutesByRole(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name         string
		role         model.Role
		wantScope    model.SessionScope
		wantRedirect string
	}{
		{"管理员", model.RoleAdmin, model.ScopeConsole, "/admin"},
		{"博主", model.RoleBlogger, model.ScopeReader, "/"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			const email = "user@example.com"
			store := newFakeStore()
			store.byEmail[email] = &User{
				ID: "u-1", DisplayName: "User", Email: email,
				Role: c.role, Status: model.AccountActive, HasEmail: true,
			}
			uc := newTestUC(store, nil, nil)

			if err := uc.RequestMagicLink(ctx, email); err != nil {
				t.Fatalf("RequestMagicLink: %v", err)
			}
			// 公开申请阶段只写固定落点，scope 固定 reader（签发时再按角色覆盖）。
			if firstMagicScope(store) != model.ScopeReader {
				t.Fatal("公开申请应只持久化 scope=reader")
			}
			code := firstMagicCode(t, store)
			res, err := uc.VerifyMagicCodeFor(ctx, email, code, "")
			if err != nil {
				t.Fatalf("VerifyMagicCodeFor: %v", err)
			}
			if res.Principal.Scope != c.wantScope || res.RedirectTo != c.wantRedirect {
				t.Fatalf("登录结果 = (scope=%q, redirect=%q), want (%q, %q)",
					res.Principal.Scope, res.RedirectTo, c.wantScope, c.wantRedirect)
			}
		})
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

// GitHub state 只保存固定落点与 reader；最终 scope/落点仍由回调时的角色决定。
func TestGitHubStartUsesFixedState(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	uc := newTestUC(store, &fakeGitHub{configured: true}, nil)

	if _, err := uc.GitHubStart(ctx); err != nil {
		t.Fatalf("GitHubStart: %v", err)
	}
	if len(store.states) != 1 {
		t.Fatalf("oauth_states = %d, want 1", len(store.states))
	}
	for _, row := range store.states {
		if NormalizeScope(row.st.Scope) != model.ScopeReader {
			t.Errorf("state.Scope = %q, want reader", row.st.Scope)
		}
		if row.st.RedirectTo != "/" {
			t.Errorf("state.RedirectTo = %q, want /", row.st.RedirectTo)
		}
	}
}
