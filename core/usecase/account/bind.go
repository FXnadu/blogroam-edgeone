package account

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"blogroam/core/model"
)

// bind.go · F-04 v0.2「登录态手动绑定」用例
// ---------------------------------------------------------------------------
// 设计取舍（用户 2026-11-14 裁决的方案 A）：
//   - 只在**已登录**会话下由用户主动发起，验证第二种身份后 UPDATE 当前 users 行；
//   - **不做**自动按邮箱关联 / 静默合并 / 历史双账号合并（避免账号接管与知情权问题）；
//   - 零迁移：users 表本来就有 github_id / email 两列，CHECK 只要求至少一个非空；
//     绑定意图借用 oauth_states.redirect_to / magic_links.redirect_to 的服务端前缀编码。
//
// 安全前提：公开登录入口（RequestMagicLink / GitHubStart）的 sanitizeRedirect
// 明确拒绝绑定前缀，因此外部无法伪造绑定凭证。即便拿到凭证，completeXxxBind
// 仍要求当前请求的有效会话 user_id 与凭证里记录的目标 user_id 完全一致。

// GitHubStartBind 在已登录会话下发起「绑定 GitHub」，返回 GitHub 授权页地址。
// actorID 是当前会话的 user_id；空值明确拒绝，避免为匿名请求写绑定凭证。
func (uc *UseCase) GitHubStartBind(ctx context.Context, actorID string) (string, error) {
	if actorID == "" {
		return "", ErrBindForbidden
	}
	return uc.startOAuth(ctx, bindRedirect("github", actorID))
}

// completeGitHubBind 处理带绑定意图的 OAuth state。
// 注意：state 在 GitHubCallbackFor 里已被条件消费（一次性），因此本函数失败后
// 用户需从账号页重新发起；这是防重放与防滥用的既定代价。
func (uc *UseCase) completeGitHubBind(
	ctx context.Context, code string, st *OAuthState,
	actorID, kind, targetUser string,
) (*LoginResult, error) {
	if kind != "github" || !bindActorAllowed(ctx, actorID, targetUser) {
		return nil, ErrBindForbidden
	}
	if uc.github == nil || !uc.github.Configured() {
		return nil, ErrOAuthNotConfigured
	}
	id, err := uc.github.Exchange(ctx, code, st.Verifier)
	if err != nil {
		// 与普通登录回调一致：区分 E-04-03（明确拒绝）与 E-04-04（不可用）。
		if errors.Is(err, ErrOAuthRejected) {
			warn(ctx, "auth_oauth_rejected", "oauth_rejected")
			return nil, ErrOAuthRejected
		}
		slog.ErrorContext(ctx, "auth_oauth_unavailable", "feature", "F-04",
			"auth", "oauth_unavailable", "bind", "github")
		return nil, ErrOAuthUnavailable
	}
	ghID := strings.TrimSpace(id.ID)
	if ghID == "" {
		return nil, ErrOAuthRejected
	}
	user, err := uc.store.BindGitHub(ctx, model.UserID(actorID), ghID, uc.clock.Now().Unix())
	if err != nil {
		return nil, err
	}
	// 只写 github_id，不写 GitHub 主邮箱：公开资料不视作本站账号身份。
	slog.InfoContext(ctx, "auth_bind_succeeded", "feature", "F-04",
		"auth", "bind", "kind", "github", "user_id", user.ID.String())
	return bindResult(user, "github"), nil
}

// completeEmailBind 处理带绑定意图的魔法链接。
// token 已由 VerifyMagicLinkFor 条件消费（用后即焚），同样不做会话签发。
func (uc *UseCase) completeEmailBind(
	ctx context.Context, ml *MagicLink,
	actorID, kind, targetUser string, now int64,
) (*LoginResult, error) {
	if kind != "email" || !bindActorAllowed(ctx, actorID, targetUser) {
		return nil, ErrBindForbidden
	}
	user, err := uc.store.BindEmail(ctx, model.UserID(actorID), normalizeEmail(ml.Email), now)
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, "auth_bind_succeeded", "feature", "F-04",
		"auth", "bind", "kind", "email", "user_id", user.ID.String())
	return bindResult(user, "email"), nil
}

// bindActorAllowed 要求凭证目标账号与当前有效会话严格一致。
// 任意一个不匹配都按 E-04-10 返回，不泄露「凭证属于谁」这类信息。
func bindActorAllowed(ctx context.Context, actorID, targetUser string) bool {
	if actorID == "" || actorID != targetUser || !validUserID(targetUser) {
		warn(ctx, "auth_bind_forbidden", "bind_session_mismatch")
		return false
	}
	return true
}

// bindResult 组装绑定结果：不建会话、不下发 cookie，只重定向到账号页。
func bindResult(user *User, kind string) *LoginResult {
	var p *Principal
	if user != nil {
		p = &Principal{
			ID: user.ID, DisplayName: user.DisplayName, Email: user.Email,
			Role: user.Role, Status: user.Status,
			HasGitHub: user.HasGitHub, HasEmail: user.HasEmail,
		}
	}
	return &LoginResult{
		RedirectTo: bindSuccessPath(kind),
		Principal:  p,
		BindOnly:   true,
		BoundKind:  kind,
	}
}
