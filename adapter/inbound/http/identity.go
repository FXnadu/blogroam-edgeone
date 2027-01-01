package httpapi

// identity.go 实现 v0.3 去账号后的身份边界：邮箱一次性令牌的校验、用后即焚、
// 链式续期，以及四个新端点。
//
// 设计要点：
//   - 全站无 session / cookie / role；写操作每次随请求在 X-Email-Token
//     出示令牌，服务端校验 hash + TTL + 未使用 + purpose；
//   - 令牌烧掉后立刻签一枚同用途的新令牌放进响应头 X-Email-Token（链式续期），
//     前端下次带上。既守住「用后即焚」，又不必每改一个字段重收邮件；
//   - purpose=admin 与 verify_email / edit_blog 严格隔离，且管理员邮箱必须在
//     ADMIN_EMAILS 白名单内；前端门控不是权限边界，这里才是。

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"blogroam/core/model"
	"blogroam/core/usecase/identity"
)

const emailTokenHeader = "X-Email-Token"

// tokenOf 取请求中的令牌：Header 优先，其次 query（邮件链接落前端时用）。
func tokenOf(r *http.Request) string {
	if v := r.Header.Get(emailTokenHeader); v != "" {
		return v
	}
	return r.URL.Query().Get("token")
}

// consumeToken 校验并烧掉令牌，随后立即链式续期（新令牌写入响应头）。
// allowed 为空表示不限制用途；返回身份与令牌绑定的 blog_id。
func (s *server) consumeToken(w http.ResponseWriter, r *http.Request,
	allowed map[model.TokenPurpose]bool) (model.Identity, string, bool) {
	if s.deps.Identity == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("identity useCase 未装配"))
		return model.Identity{}, "", false
	}
	ident, purpose, blogID, err := s.deps.Identity.Consume(r.Context(), tokenOf(r), "")
	if err != nil {
		writeError(w, r, http.StatusUnauthorized, "E-04-08", msgMagicTokenInvalid, nil)
		return model.Identity{}, "", false
	}
	if len(allowed) > 0 && !allowed[purpose] {
		writeError(w, r, http.StatusForbidden, "E-08-01", msgForbidden, nil)
		return model.Identity{}, "", false
	}
	if purpose == model.PurposeAdmin && !ident.IsAdmin {
		writeError(w, r, http.StatusForbidden, "E-08-01", msgForbidden, nil)
		return model.Identity{}, "", false
	}
	// 链式续期：必须在 handler 写响应头之前设置，故放在这里立即执行；
	// 只在用途与权限都通过后才签发，避免被拒请求也续期。
	next, _, err := s.deps.Identity.Issue(r.Context(), ident.Email, purpose, blogID, "/")
	if err != nil {
		slog.WarnContext(r.Context(), "identity_renew_failed", "error", err.Error())
	} else {
		w.Header().Set(emailTokenHeader, next)
	}
	return ident, blogID, true
}

// requireLogin：普通写操作从 X-Email-Token 取身份；无有效令牌 401 E-04-08。
// 只接受 verify_email / edit_blog 两类，admin 令牌不可用于前台写操作。
func (s *server) requireLogin(w http.ResponseWriter, r *http.Request) (model.Identity, bool) {
	ident, _, ok := s.consumeToken(w, r, map[model.TokenPurpose]bool{
		model.PurposeVerifyEmail: true,
		model.PurposeEditBlog:    true,
	})
	return ident, ok
}

// requireAdmin：管理端一律校验 purpose=admin 令牌 + 邮箱白名单，否则 403。
func (s *server) requireAdmin(w http.ResponseWriter, r *http.Request) (model.Identity, bool) {
	ident, _, ok := s.consumeToken(w, r, map[model.TokenPurpose]bool{model.PurposeAdmin: true})
	return ident, ok
}

// ---- POST /api/v1/email/verify（申请邮箱验证令牌）----

type emailVerifyRequest struct {
	Email      string `json:"email"`
	Purpose    string `json:"purpose"`
	BlogID     string `json:"blog_id"`
	RedirectTo string `json:"redirect_to"`
}

func (s *server) handleEmailVerify(w http.ResponseWriter, r *http.Request) {
	if s.deps.Identity == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("identity useCase 未装配"))
		return
	}
	var body emailVerifyRequest
	decodeBody(r, &body)
	err := s.deps.Identity.Request(r.Context(), body.Email,
		model.TokenPurpose(body.Purpose), body.BlogID, body.RedirectTo)
	// 防枚举：邮箱非法、不在管理员白名单、发信失败一律返回同一 202 响应，
	// 差异只进服务端日志（X-04 S-11）。
	if err != nil && !errors.Is(err, identity.ErrNotConfigured) {
		slog.WarnContext(r.Context(), "email_verify_request_rejected", "error", err.Error())
	}
	if errors.Is(err, identity.ErrNotConfigured) {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	writeJSON(w, r, http.StatusAccepted, map[string]any{"ok": true})
}

// ---- POST /api/v1/blogs/{id}/edit-link（给已认领博主发编辑链接）----

func (s *server) handleEditLink(w http.ResponseWriter, r *http.Request) {
	if s.deps.Identity == nil || s.deps.Admin == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("identity/admin 未装配"))
		return
	}
	id := chi.URLParam(r, "id")
	owner, claimed, err := s.deps.Admin.OwnerOf(r.Context(), model.SourceID(id))
	// 防枚举：未认领、查库失败同样返回 202，不发信。
	if err != nil || !claimed {
		writeJSON(w, r, http.StatusAccepted, map[string]any{"ok": true})
		return
	}
	if err := s.deps.Identity.Request(r.Context(), owner, model.PurposeEditBlog, id, "/"); err != nil {
		slog.WarnContext(r.Context(), "edit_link_request_failed", "error", err.Error())
	}
	writeJSON(w, r, http.StatusAccepted, map[string]any{"ok": true})
}

// ---- GET /api/v1/edit/{token}（校验令牌并换取编辑凭证）----

func (s *server) handleEditToken(w http.ResponseWriter, r *http.Request) {
	if s.deps.Identity == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("identity useCase 未装配"))
		return
	}
	// verify_email 与 edit_blog 两类令牌都从邮件里的 /api/v1/edit/{token} 进入；
	// admin 令牌不在本端点消费（它走 /admin/session），三类用途严格隔离。
	ident, purpose, blogID, err := s.deps.Identity.Consume(r.Context(), chi.URLParam(r, "token"), "")
	if err != nil || purpose == model.PurposeAdmin {
		writeError(w, r, http.StatusUnauthorized, "E-04-08", msgMagicTokenInvalid, nil)
		return
	}
	next, _, err := s.deps.Identity.Issue(r.Context(), ident.Email, purpose, blogID, "/")
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok": true, "email": ident.Email, "blog_id": blogID, "edit_token": next,
	})
}

// ---- POST /api/v1/admin/session（用 admin 令牌换取后台访问凭证）----

func (s *server) handleAdminSession(w http.ResponseWriter, r *http.Request) {
	if s.deps.Identity == nil {
		s.queryFailed(w, r, "E-90-02", errors.New("identity useCase 未装配"))
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	decodeBody(r, &body)
	token := body.Token
	if token == "" {
		token = tokenOf(r)
	}
	ident, _, _, err := s.deps.Identity.Consume(r.Context(), token, model.PurposeAdmin)
	if err != nil || !ident.IsAdmin {
		writeError(w, r, http.StatusForbidden, "E-08-01", msgForbidden, nil)
		return
	}
	next, _, err := s.deps.Identity.Issue(r.Context(), ident.Email, model.PurposeAdmin, "", "/admin")
	if err != nil {
		s.queryFailed(w, r, "E-90-02", err)
		return
	}
	w.Header().Set(emailTokenHeader, next)
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true, "email": ident.Email, "admin_token": next})
}
