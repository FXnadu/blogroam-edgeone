package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"blogroam/core/model"
	"blogroam/core/usecase/account"
)

// auth.go 实现 F-04 的 6 个认证端点（X-01 §2）。错误体沿用 writeError，
// 错误码按 E-04-01..E-04-12 映射；两个回调端点成功返回 302 + Set-Cookie。

const sessionCookieName = "blogroam_session"

// ---- request context 中的 Principal（供后续受保护端点复用）----

// principalKey 是已认证身份在 request context 中的键（不导出，避免外部误用）。
type principalKey struct{}

// WithPrincipal 把已认证身份注入 request context（认证成功后调用）。
func WithPrincipal(ctx context.Context, p *model.Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFrom 取出 request context 中的身份；未认证返回 (nil, false)。
// 供后续受保护端点（claims / submissions / admin）读取，避免各自重复解析 cookie。
func PrincipalFrom(ctx context.Context) (*model.Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(*model.Principal)
	return p, ok && p != nil
}

// Authenticate 是可选的认证中间件：从 session cookie 解析身份并注入 request
// context，后续端点用 PrincipalFrom(ctx) 读取。骨架 New() 不自动注册（限流 /
// CSRF 由主代理统一装配），由组合根按路由组决定挂在哪条链上。
func Authenticate(uc *account.UseCase) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if uc != nil {
				if c, err := r.Cookie(sessionCookieName); err == nil {
					if p, err := uc.Me(r.Context(), c.Value); err == nil {
						r = r.WithContext(WithPrincipal(r.Context(), p))
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ---- 骨架占位（保持既有 server_test.go 的 501 + task=T-2.1 契约）----

// authUC 在 Deps 未注入 Account（骨架 / crawl 侧）时返回 501 占位；生产组合根
// 注入用例后走真实逻辑。这样认证能力未装配的进程仍给出明确的「谁在做」提示。
func (s *server) authUC(w http.ResponseWriter, r *http.Request) (*account.UseCase, bool) {
	if s.deps.Account == nil {
		writeError(w, r, http.StatusNotImplemented, "E-90-01",
			"端点尚未实现：契约见 X-01 v1.0，本响应为骨架占位",
			map[string]any{"task": "T-2.1", "contract": "docs/横切/X-01-API契约.md"})
		return nil, false
	}
	return s.deps.Account, true
}

// ---- E-04-xx 错误映射 ----

func authError(err error) (status int, code, message string) {
	switch {
	case errors.Is(err, account.ErrInvalidEmail):
		return http.StatusBadRequest, "E-04-05", "请输入有效的邮箱地址"
	case errors.Is(err, account.ErrOAuthStateInvalid):
		return http.StatusBadRequest, "E-04-01", "登录校验失败，请重新登录"
	case errors.Is(err, account.ErrOAuthStateReplay):
		return http.StatusBadRequest, "E-04-02", "登录校验失败，请重新登录"
	case errors.Is(err, account.ErrOAuthRejected):
		return http.StatusBadRequest, "E-04-03", "授权已失效，请重新登录"
	case errors.Is(err, account.ErrOAuthUnavailable):
		return http.StatusServiceUnavailable, "E-04-04", "GitHub 暂时不可用，请稍后或用邮箱登录"
	case errors.Is(err, account.ErrOAuthNotConfigured):
		return http.StatusServiceUnavailable, "E-04-04", "GitHub 登录尚未配置，请稍后或用邮箱登录"
	case errors.Is(err, account.ErrMagicTokenReplay), errors.Is(err, account.ErrMagicTokenInvalid):
		return http.StatusBadRequest, "E-04-08", "验证码或链接已失效，请重新申请"
	case errors.Is(err, account.ErrMagicTokenExpired):
		return http.StatusBadRequest, "E-04-09", "验证码或链接已过期，请重新申请"
	case errors.Is(err, account.ErrUnauthenticated), errors.Is(err, account.ErrBindForbidden):
		return http.StatusUnauthorized, "E-04-10", "请先登录"
	// F-04 v0.2 登录态绑定 / P0 身份冲突（409，X-03 §1 状态映射）。
	case errors.Is(err, account.ErrIdentityConflict):
		return http.StatusConflict, "E-04-16", "该邮箱已注册为另一个账号，请先用邮箱登录，再到账号页绑定 GitHub"
	case errors.Is(err, account.ErrBindConflict):
		// 目标身份已在另一个 users 行上时，两个账号会双向撞 409、用户没有自助出口。
		// 文案必须给出两条可执行路径：注销旧账号释放身份，或由维护者人工合并（F-04 §6）。
		return http.StatusConflict, "E-04-16", "该 GitHub 或邮箱已经绑定在另一个账号上，无法直接绑定到当前账号。如果旧账号里没有要保留的内容：用它登录后在账号设置里注销，释放后再回来绑定；如果两个账号都有内容需要保留：请联系站长人工合并"
	case errors.Is(err, account.ErrBindAlready):
		return http.StatusConflict, "E-04-17", "当前账号已绑定该登录方式，无需重复绑定"
	// F-04 v0.6 密码登录：统一 401 文案防枚举；弱密码 400；改密旧密码错 403。
	case errors.Is(err, account.ErrPasswordLogin):
		return http.StatusUnauthorized, "E-04-18", "邮箱或密码不正确"
	case errors.Is(err, account.ErrPasswordWeak):
		return http.StatusBadRequest, "E-04-19", "密码长度需在 8 到 72 字节之间"
	case errors.Is(err, account.ErrPasswordWrong):
		return http.StatusForbidden, "E-04-20", "当前密码不正确；忘记密码可先用邮箱验证码登录，再到账号设置重设"
	// F-04 v0.7 账号资料：昵称空 / 超 40 字符 / 含控制字符。
	case errors.Is(err, account.ErrDisplayNameInvalid):
		return http.StatusBadRequest, "E-04-21", "昵称需为 1 到 40 个字符"
	// 2026-11-15 入口隔离：管理员不能在前台登录 / 普通账号不能从后台登录。
	// 前台错误文案刻意不提「后台」，读者端对后台零提及。
	case errors.Is(err, account.ErrReaderScopeForbidden):
		return http.StatusForbidden, "E-04-22", "该账号不支持在此登录"
	case errors.Is(err, account.ErrConsoleScopeForbidden):
		return http.StatusForbidden, "E-04-23", "该账号没有后台权限，请改用管理员账号登录"
	// F-04 v0.12 自助注销：confirm 缺失 400；最后一个管理员 403。
	case errors.Is(err, account.ErrDeleteUnconfirmed):
		return http.StatusBadRequest, "E-04-25", "请先确认注销：重新勾选后再提交"
	case errors.Is(err, account.ErrLastAdmin):
		return http.StatusForbidden, "E-04-26", "当前是最后一个管理员账号，无法自助注销；如确需注销，请先转移后台权限或联系站长"
	default:
		return http.StatusInternalServerError, "E-90-02", "服务内部错误，请稍后重试"
	}
}

func (s *server) writeAuthError(w http.ResponseWriter, r *http.Request, err error) {
	status, code, msg := authError(err)
	if status >= http.StatusInternalServerError {
		// 只记内部错误类别，不记 token / 邮箱 / 请求体（X-03 §5 / X-04 S-07）。
		logger().Error("auth_failed", "request_id", requestIDOf(r),
			"feature", "F-04", "error_code", code)
	}
	writeError(w, r, status, code, msg, nil)
}

// redirectBindError 把登录态下的身份冲突（E-04-16 / E-04-17）带回账号页展示。
// 绑定走浏览器顶层导航（OAuth 回调 / 点邮件链接），直接在响应体写 JSON 会让
// 用户停在裸错误页、看不到下一步；只有「已登录 + 身份冲突」改走 302，
// 匿名登录与其它错误仍保持原有 JSON 契约。
func (s *server) redirectBindError(w http.ResponseWriter, r *http.Request, actorID string, err error) bool {
	if actorID == "" {
		return false
	}
	_, code, _ := authError(err)
	if code != "E-04-16" && code != "E-04-17" {
		return false
	}
	http.Redirect(w, r, "/account?bind_error="+code, http.StatusFound)
	return true
}

// ---- cookie（X-04 S-03）----

func (s *server) setSessionCookie(w http.ResponseWriter, uc *account.UseCase, res *account.LoginResult) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    res.Token,
		Path:     "/",
		HttpOnly: true,
		Secure:   uc.CookieSecure(),
		SameSite: http.SameSiteLaxMode,
		Expires:  time.Unix(res.ExpiresAt, 0),
		MaxAge:   uc.SessionMaxAge(),
	})
}

func (s *server) clearSessionCookie(w http.ResponseWriter, uc *account.UseCase) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   uc.CookieSecure(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
	})
}

// currentPrincipal 优先用 context 中已注入的身份，否则回落到 cookie 解析。
func (s *server) currentPrincipal(r *http.Request, uc *account.UseCase) (*model.Principal, error) {
	if p, ok := PrincipalFrom(r.Context()); ok {
		return p, nil
	}
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return nil, account.ErrUnauthenticated
	}
	return uc.Me(r.Context(), c.Value)
}

// bindActorID 取当前有效会话的 user_id 传给用例层的 *For 方法；未登录返回空串。
// 顶层导航（OAuth 回调 / 点邮件链接）下 SameSite=Lax cookie 会带上；中间件
// 已注入 Principal 时直接复用，避免重复查库。绑定凭证的目标账号比对在用例层。
func (s *server) bindActorID(r *http.Request, uc *account.UseCase) string {
	p, err := s.currentPrincipal(r, uc)
	if err != nil {
		return ""
	}
	return p.ID.String()
}

// ---- GET /api/v1/auth/github/start ----

func (s *server) handleGitHubStart(w http.ResponseWriter, r *http.Request) {
	uc, ok := s.authUC(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	// scope 只接受 reader / console，非法或缺失由用例层收敛为 reader。
	// 后台登录页显式带 scope=console，并把落点固定在 /admin。
	authURL, err := uc.GitHubStartFor(r.Context(), q.Get("redirect_to"), model.SessionScope(q.Get("scope")))
	if err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	http.Redirect(w, r, authURL, http.StatusFound)
}

// ---- GET /api/v1/auth/github/callback ----

func (s *server) handleGitHubCallback(w http.ResponseWriter, r *http.Request) {
	uc, ok := s.authUC(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	if q.Get("error") != "" {
		// B-04-03：用户在 GitHub 页取消授权，不建会话。
		s.writeAuthError(w, r, account.ErrOAuthRejected)
		return
	}
	// 顶层导航会带 SameSite=Lax cookie；绑定意图的目标账号比对在用例层完成。
	bindActor := s.bindActorID(r, uc)
	res, err := uc.GitHubCallbackFor(r.Context(), q.Get("code"), q.Get("state"), bindActor)
	if err != nil {
		if s.redirectBindError(w, r, bindActor, err) {
			return
		}
		s.writeAuthError(w, r, err)
		return
	}
	// 绑定意图：不建会话、不下发 cookie、不覆盖当前登录态。
	if res.BindOnly {
		http.Redirect(w, r, res.RedirectTo, http.StatusFound)
		return
	}
	s.setSessionCookie(w, uc, res)
	r = r.WithContext(WithPrincipal(r.Context(), res.Principal))
	http.Redirect(w, r, res.RedirectTo, http.StatusFound)
}

// ---- POST /api/v1/auth/magic-link ----

func (s *server) handleMagicLink(w http.ResponseWriter, r *http.Request) {
	uc, ok := s.authUC(w, r)
	if !ok {
		return
	}
	var req struct {
		Email      string `json:"email"`
		RedirectTo string `json:"redirect_to"`
		Scope      string `json:"scope"`
	}
	// 非法 / 空 body 统一落到邮箱格式校验（E-04-05），不泄露解析细节。
	_ = json.NewDecoder(r.Body).Decode(&req)
	if err := uc.RequestMagicLinkFor(r.Context(), req.Email, req.RedirectTo, model.SessionScope(req.Scope)); err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	// 防枚举：无论邮箱是否存在，返回体、状态码完全一致（E-04-06 / UC-04-04）。
	writeJSON(w, r, http.StatusOK, map[string]any{"sent": true})
}

// ---- GET /api/v1/auth/magic-link/verify（v0.5 起仅绑定回调；登录凭证一律 400）----

func (s *server) handleMagicLinkVerify(w http.ResponseWriter, r *http.Request) {
	uc, ok := s.authUC(w, r)
	if !ok {
		return
	}
	bindActor := s.bindActorID(r, uc)
	res, err := uc.VerifyMagicLinkFor(r.Context(), r.URL.Query().Get("token"), bindActor)
	if err != nil {
		if s.redirectBindError(w, r, bindActor, err) {
			return
		}
		s.writeAuthError(w, r, err)
		return
	}
	// 绑定意图：不建会话、不下发 cookie、不覆盖当前登录态。
	if res.BindOnly {
		http.Redirect(w, r, res.RedirectTo, http.StatusFound)
		return
	}
	s.setSessionCookie(w, uc, res)
	r = r.WithContext(WithPrincipal(r.Context(), res.Principal))
	http.Redirect(w, r, res.RedirectTo, http.StatusFound)
}

// ---- POST /api/v1/auth/magic-link/verify-code（F-04 v0.4，X-01 v1.3）----

func (s *server) handleMagicLinkVerifyCode(w http.ResponseWriter, r *http.Request) {
	uc, ok := s.authUC(w, r)
	if !ok {
		return
	}
	var req struct {
		Email string `json:"email"`
		Code  string `json:"code"`
	}
	// 非法 / 空 body 统一落到邮箱格式校验（E-04-05），不泄露解析细节。
	_ = json.NewDecoder(r.Body).Decode(&req)
	res, err := uc.VerifyMagicCodeFor(r.Context(), req.Email, req.Code, s.bindActorID(r, uc))
	if err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	// 绑定意图：不建会话、不下发 cookie；前端按 redirect_to 跳转（/account?bind=email&ok=1）。
	if !res.BindOnly {
		s.setSessionCookie(w, uc, res)
		r = r.WithContext(WithPrincipal(r.Context(), res.Principal))
	}
	// XHR 端点不 302：返回 JSON，跳转由前端执行（redirect_to 已是白名单内路径）。
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":          true,
		"redirect_to": res.RedirectTo,
	})
}

// ---- POST /api/v1/auth/password/login（F-04 v0.6）----

// handlePasswordLogin 是「邮箱 + 密码」登录入口（XHR，成功 200 JSON + Set-Cookie，
// 跳转由前端执行；与 verify-code 同形态）。失败一律 401 E-04-18 统一文案。
func (s *server) handlePasswordLogin(w http.ResponseWriter, r *http.Request) {
	uc, ok := s.authUC(w, r)
	if !ok {
		return
	}
	var req struct {
		Email      string `json:"email"`
		Password   string `json:"password"`
		RedirectTo string `json:"redirect_to"`
		Scope      string `json:"scope"`
	}
	// 非法 / 空 body 统一落到邮箱格式校验（E-04-05），不泄露解析细节。
	_ = json.NewDecoder(r.Body).Decode(&req)
	res, err := uc.LoginPasswordFor(r.Context(), req.Email, req.Password, req.RedirectTo, model.SessionScope(req.Scope))
	if err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	s.setSessionCookie(w, uc, res)
	r = r.WithContext(WithPrincipal(r.Context(), res.Principal))
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":          true,
		"redirect_to": res.RedirectTo,
	})
}

// ---- POST /api/v1/auth/password（F-04 v0.6，需登录）----

// handlePasswordSet 是设置 / 修改密码入口：首次设置不需要旧密码（登录会话
// 即证明）；修改必须校验旧密码（防会话被盗后静默换密）。成功 200 {"ok":true}。
func (s *server) handlePasswordSet(w http.ResponseWriter, r *http.Request) {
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
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	// 非法 / 空 body 统一落到新密码强度校验（E-04-19），不泄露解析细节。
	_ = json.NewDecoder(r.Body).Decode(&req)
	if err := uc.SetPassword(r.Context(), p.ID.String(), req.CurrentPassword, req.NewPassword); err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true})
}

// ---- GET /api/v1/auth/me ----

func (s *server) handleMe(w http.ResponseWriter, r *http.Request) {
	uc, ok := s.authUC(w, r)
	if !ok {
		return
	}
	p, err := s.currentPrincipal(r, uc)
	if err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	r = r.WithContext(WithPrincipal(r.Context(), p))
	writeJSON(w, r, http.StatusOK, map[string]any{
		"id":           p.ID.String(),
		"display_name": p.DisplayName,
		// F-04 v0.9：头像外链；空串由前端回落昵称首字。本站不存图片文件。
		"avatar_url": p.AvatarURL,
		"role":       string(p.Role),
		// 会话签发入口（reader / console）：后台门控据此判定，role 不再是唯一依据。
		"scope": string(account.NormalizeScope(p.Scope)),
		// F-04 v0.2：账号页据此决定展示哪种绑定入口；仅返回本人信息。
		"email":      p.Email,
		"has_github": p.HasGitHub,
		"has_email":  p.HasEmail,
		// F-04 v0.6：账号页据此决定展示「设置 / 修改密码」入口。
		"has_password": p.HasPassword,
		// F-04 v0.13：待执行注销的时间（unix 秒），0 = 无；账号页据此展示冷静期状态。
		"deletion_scheduled_at": p.DeletionScheduledAt,
	})
}

// ---- PATCH /api/v1/auth/me（F-04 v0.7，需登录）----

// handleUpdateMe 修改当前账号昵称。昵称首字是头像的兜底显示（有 GitHub 头像时
// 仍显示 GitHub 头像，v0.10 起不再接受用户手动填写头像），改完直接回传新值。
func (s *server) handleUpdateMe(w http.ResponseWriter, r *http.Request) {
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
		DisplayName string `json:"display_name"`
	}
	// 非法 / 空 body 统一落到昵称校验（E-04-21），不泄露解析细节。
	_ = json.NewDecoder(r.Body).Decode(&req)
	name, err := uc.UpdateDisplayName(r.Context(), p.ID.String(), req.DisplayName)
	if err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{
		"ok":           true,
		"display_name": name,
	})
}

// ---- POST /api/v1/account/delete/request（F-04 v0.13，需登录）----

// handleRequestAccountDeletion 申请注销：校验旧身份后把注销调度到 7 天后。
// 请求体：{ "password": "..." }（已设密码）或 { "code": "123456" }（未设密码，
// 验证码由 /auth/email/change/code 发到当前邮箱）；纯 GitHub 账号无需额外字段。
// 成功返回 { "ok": true, "scheduled_at": <unix 秒> }；失败按错误码返回。
func (s *server) handleRequestAccountDeletion(w http.ResponseWriter, r *http.Request) {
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
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	// 非法 / 空 body 不报错：纯 GitHub 账号本来就不需要密码或验证码。
	_ = json.NewDecoder(r.Body).Decode(&req)
	scheduledAt, err := uc.RequestAccountDeletion(r.Context(), p.ID.String(), p.Email, req.Password, req.Code)
	if err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true, "scheduled_at": scheduledAt})
}

// ---- POST /api/v1/account/delete/cancel（F-04 v0.13，需登录）----

// handleCancelAccountDeletion 取消待执行的注销（冷静期内可随时撤销）。
// 成功返回 { "ok": true }；账号不存在 / 非 active 返回 401 E-04-10。
func (s *server) handleCancelAccountDeletion(w http.ResponseWriter, r *http.Request) {
	uc, ok := s.authUC(w, r)
	if !ok {
		return
	}
	p, err := s.currentPrincipal(r, uc)
	if err != nil {
		s.writeAuthError(w, r, account.ErrBindForbidden)
		return
	}
	if err := uc.CancelAccountDeletion(r.Context(), p.ID.String()); err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true})
}

// ---- POST /api/v1/auth/logout ----

func (s *server) handleLogout(w http.ResponseWriter, r *http.Request) {
	uc, ok := s.authUC(w, r)
	if !ok {
		return
	}
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		s.writeAuthError(w, r, account.ErrUnauthenticated)
		return
	}
	if err := uc.Logout(r.Context(), c.Value); err != nil {
		s.writeAuthError(w, r, err)
		return
	}
	s.clearSessionCookie(w, uc)
	writeJSON(w, r, http.StatusOK, map[string]any{"ok": true})
}
