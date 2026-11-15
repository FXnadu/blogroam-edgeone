package httpapi

import (
	"encoding/json"
	"net/http"

	"blogroam/core/usecase/account"
)

// bind.go · F-04 v0.2 登录态绑定的两个入口端点（X-01 v1.1）
// ---------------------------------------------------------------------------
// 两个回调复用既有 /auth/github/callback 与 /auth/magic-link/verify：凭证里
// 的绑定意图由用例层识别，入口层只负责透传当前会话 user_id，并在
// LoginResult.BindOnly 时跳过 setSessionCookie（不覆盖当前登录态）。

// GET /api/v1/auth/github/bind/start — 需登录，302 → GitHub 授权页。
// 凭据缺失由用例层返回 ErrOAuthNotConfigured → 503 E-04-04（与登录入口一致）。
func (s *server) handleGitHubBindStart(w http.ResponseWriter, r *http.Request) {
	uc, ok := s.authUC(w, r)
	if !ok {
		return
	}
	p, err := s.currentPrincipal(r, uc)
	if err != nil {
		s.writeAuthError(w, r, account.ErrBindForbidden)
		return
	}
	authURL, err := uc.GitHubStartBind(r.Context(), p.ID.String())
	if err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	http.Redirect(w, r, authURL, http.StatusFound)
}

// POST /api/v1/auth/email/bind — 需登录，发一封带绑定意图的一次性链接。
// body {"email":"..."} → {"sent":true}；邮箱格式非法 400 E-04-05。
// 与登录申请不同，此处**不**套用防枚举同响应：调用方已认证，且绑定结果
// 需要明确反馈（目标邮箱被占用会在点链接时以 409 E-04-16 呈现）。
func (s *server) handleEmailBind(w http.ResponseWriter, r *http.Request) {
	uc, ok := s.authUC(w, r)
	if !ok {
		return
	}
	p, err := s.currentPrincipal(r, uc)
	if err != nil {
		s.writeAuthError(w, r, account.ErrBindForbidden)
		return
	}
	var req struct {
		Email string `json:"email"`
	}
	// 非法 / 空 body 统一落到邮箱格式校验（E-04-05），不泄露解析细节。
	_ = json.NewDecoder(r.Body).Decode(&req)
	if err := uc.RequestEmailBind(r.Context(), p.ID.String(), req.Email); err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"sent": true})
}

// POST /api/v1/auth/email/change/code — 换绑前向**当前邮箱**发 6 位验证码。
// 仅无密码账号需要这一步（有密码的账号直接提交当前密码）。
func (s *server) handleEmailChangeCode(w http.ResponseWriter, r *http.Request) {
	uc, ok := s.authUC(w, r)
	if !ok {
		return
	}
	p, err := s.currentPrincipal(r, uc)
	if err != nil {
		s.writeAuthError(w, r, account.ErrBindForbidden)
		return
	}
	if err := uc.RequestEmailChangeCode(r.Context(), p.ID.String(), p.Email); err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"sent": true})
}

// POST /api/v1/auth/email/change — 换绑邮箱第一步。
// body {"email":"新邮箱","password":"当前密码"} 或 {"email":"新邮箱","code":"验证码"}。
// 旧身份校验通过后向新邮箱发确认链接；邮箱实际替换发生在点链接时。
func (s *server) handleEmailChange(w http.ResponseWriter, r *http.Request) {
	uc, ok := s.authUC(w, r)
	if !ok {
		return
	}
	p, err := s.currentPrincipal(r, uc)
	if err != nil {
		s.writeAuthError(w, r, account.ErrBindForbidden)
		return
	}
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	// 非法 / 空 body 统一落到邮箱格式校验（E-04-05），不泄露解析细节。
	_ = json.NewDecoder(r.Body).Decode(&req)
	err = uc.RequestEmailChange(r.Context(), p.ID.String(), p.Email, req.Email, req.Password, req.Code)
	if err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"sent": true})
}
