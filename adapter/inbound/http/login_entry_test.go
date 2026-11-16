package httpapi

// 2026-11-16 单一登录入口的 HTTP 层验证。
//
// 全站只有 /login 一个登录页，三种登录方式共用同一批公开端点，落点与会话
// 作用域由服务端按 users.role 决定：admin → /admin + console，其他 → / +
// reader。客户端传入的 redirect_to 不再参与判定（这里用绝对 URL 证明被忽略）。
//
// 后台接口的 role=admin && scope=console 双校验不在本文件——那是权限边界，
// 未因单一入口放宽，见 t4_test.go TestAdminRequiresConsoleScope。

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"blogroam/core/model"
	"blogroam/core/usecase/account"
)

func TestLoginEntryRoutesByRole(t *testing.T) {
	cases := []struct {
		name         string
		email        string
		role         model.Role
		wantRedirect string
		wantScope    string
	}{
		{"管理员登录直达后台", "root@example.com", model.RoleAdmin, "/admin", "console"},
		{"博主登录留在前台", "pen@example.com", model.RoleBlogger, "/", "reader"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, store, ob := newAuthPasswordServer(t)
			store.byEmail[c.email] = &account.User{
				ID: model.UserID("u-" + c.name), DisplayName: "Tester",
				Email: c.email, Role: c.role, Status: model.AccountActive, HasEmail: true,
			}

			// 公开申请入口带上非法落点：单一入口下应整体忽略。管理员这条同时
			// 证明前台入口不再按 scope × role 拒签（旧 E-04-22 已随入口下线）。
			postMagicLink(t, srv, c.email, "https://evil.example").Body.Close()
			code := magicCode(t, ob.msgs[len(ob.msgs)-1])

			req, _ := json.Marshal(map[string]string{"email": c.email, "code": code})
			resp, err := http.Post(srv.URL+"/api/v1/auth/magic-link/verify-code",
				"application/json", bytes.NewReader(req))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var login struct {
				OK         bool   `json:"ok"`
				RedirectTo string `json:"redirect_to"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&login); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusOK || !login.OK {
				t.Fatalf("login: status=%d body=%+v", resp.StatusCode, login)
			}
			if login.RedirectTo != c.wantRedirect {
				t.Fatalf("redirect_to = %q, want %q", login.RedirectTo, c.wantRedirect)
			}

			// 会话作用域随登录态下发，是 requireAdmin 双校验的输入之一。
			cookie := sessionCookieOf(t, resp)
			meReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/auth/me", nil)
			meReq.AddCookie(cookie)
			meResp, err := http.DefaultClient.Do(meReq)
			if err != nil {
				t.Fatal(err)
			}
			defer meResp.Body.Close()
			var me struct {
				Scope string `json:"scope"`
			}
			if err := json.NewDecoder(meResp.Body).Decode(&me); err != nil {
				t.Fatal(err)
			}
			if me.Scope != c.wantScope {
				t.Fatalf("/auth/me scope = %q, want %q", me.Scope, c.wantScope)
			}
		})
	}
}
