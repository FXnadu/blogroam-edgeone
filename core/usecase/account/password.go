package account

import (
	"context"
	"fmt"
	"log/slog"

	"blogroam/core/model"

	"golang.org/x/crypto/bcrypt"
)

// password.go · F-04 v0.6 密码登录（2026-11-15 用户裁决：账号登录不能只
// 靠邮箱收信，增加邮箱 + 密码这一不依赖邮件通道的登录方式）
// ---------------------------------------------------------------------------
// 设计口径（与既有「无注册 / 登录态手动绑定」原则对齐）：
//   - 密码**不是账号身份**：users 唯一性仍由 github_id / email 承担（CHECK
//     不变），首次登录建号的路径不变，登录页没有「注册」表单；
//   - 密码是**已有账号的附加凭证**：必须在已登录会话下设置（与绑定第二种
//     身份同级）；密码登录只认「已绑定邮箱且已设密码」的账号；
//   - 「找回密码」不单设流程：邮箱验证码登录本身就是邮箱所有权证明，登录
//     后到账号页重设即可（邮箱收不进信 → 验证码登录 → 重设，闭环）；
//   - 哈希用 bcrypt（x/crypto，cost 默认值）；弱校验只卡长度 8–72 字节
//     （72 是 bcrypt 输入上限，超过部分会被静默截断，必须显式拒绝）。
//
// 防枚举：ErrPasswordLogin 不区分「账号不存在 / 未设密码 / 密码错误」，
// 响应统一 401 + 同一文案；账号不存在时仍跑一次哑哈希比较抹平时序差。

const (
	minPasswordBytes = 8
	maxPasswordBytes = 72
)

// dummyPasswordHash 是固定输入的 bcrypt 哈希，仅在「账号不存在 / 未设密码」
// 的失败路径上做一次同代价比较，让两种失败在耗时上不可区分。
var dummyPasswordHash = func() string {
	b, err := bcrypt.GenerateFromPassword([]byte("blogroam-password-dummy"), bcrypt.DefaultCost)
	if err != nil {
		// DefaultCost + 固定输入不可能失败；保留兜底避免包初始化 panic。
		return "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy"
	}
	return string(b)
}()

// LoginPassword 是读者入口的便捷包装（scope=reader）；后台入口用 LoginPasswordFor。
// 校验「邮箱 + 密码」并签发会话；失败一律 ErrPasswordLogin
// （E-04-18，401 统一文案）。redirectTo 走 issueSession 的白名单净化。
func (uc *UseCase) LoginPassword(ctx context.Context, rawEmail, password, redirectTo string) (*LoginResult, error) {
	return uc.LoginPasswordFor(ctx, rawEmail, password, redirectTo, model.ScopeReader)
}

// LoginPasswordFor 允许调用方声明入口；scope 只影响会话签发与落点白名单，
// 不改变密码校验（防枚举口径完全一致）。
func (uc *UseCase) LoginPasswordFor(ctx context.Context, rawEmail, password, redirectTo string, scope model.SessionScope) (*LoginResult, error) {
	email := normalizeEmail(rawEmail)
	if !validEmail(email) {
		return nil, ErrInvalidEmail
	}
	if password == "" {
		return nil, ErrPasswordLogin
	}
	user, hash, err := uc.store.LookupCredentialByEmail(ctx, email)
	if err != nil {
		return nil, fmt.Errorf("account: lookup credential: %w", err)
	}
	if user == nil || hash == "" {
		// 账号不存在或未设密码：与「密码错误」同一错误、同一耗时档位。
		_ = bcrypt.CompareHashAndPassword([]byte(dummyPasswordHash), []byte(password))
		warn(ctx, "auth_password_login_failed", "password_login_failed")
		return nil, ErrPasswordLogin
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)); err != nil {
		warn(ctx, "auth_password_login_failed", "password_login_failed")
		return nil, ErrPasswordLogin
	}
	if err := uc.store.TouchLastLogin(ctx, user.ID, uc.clock.Now().Unix()); err != nil {
		// last_login_at 只是审计字段，更新失败不拦登录主链路（与 GitHub /
		// 邮箱登录在 Ensure 内更新失败的容错口径一致）。
		slog.WarnContext(ctx, "auth_touch_last_login_failed", "feature", "F-04",
			"auth", "touch_last_login_failed", "user_id", user.ID.String())
	}
	return uc.issueSession(ctx, user, redirectTo, scope)
}

// SetPassword 在已登录会话下设置或修改密码（F-04 v0.6）：
//   - 首次设置（当前无密码）：登录会话即证明，不需要旧密码；
//   - 修改（已有密码）：必须提供旧密码并校验通过（ErrPasswordWrong，
//     E-04-20），防会话被盗后静默换成攻击者的密码；
//   - 新密码强度不达标返回 ErrPasswordWeak（E-04-19）。
//
// actorID 为空（未登录）返回 ErrBindForbidden（E-04-10 口径；入口层已先行
// 校验，这里兜底）。
func (uc *UseCase) SetPassword(ctx context.Context, actorID, currentPassword, newPassword string) error {
	if actorID == "" {
		return ErrBindForbidden
	}
	if err := validPassword(newPassword); err != nil {
		return err
	}
	hash, err := uc.store.PasswordHashOf(ctx, model.UserID(actorID))
	if err != nil {
		return err
	}
	if hash != "" {
		if bcrypt.CompareHashAndPassword([]byte(hash), []byte(currentPassword)) != nil {
			warn(ctx, "auth_password_change_rejected", "password_change_rejected")
			return ErrPasswordWrong
		}
	}
	// 首次设置（hash 为空）时带旧密码字段：静默忽略——账号从未设过密码，
	// 没有可比对的凭证，登录会话本身就是设置权限的证明。
	newHash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("account: hash password: %w", err)
	}
	if err := uc.store.SetPasswordHash(ctx, model.UserID(actorID), string(newHash)); err != nil {
		return err
	}
	slog.InfoContext(ctx, "auth_password_set_succeeded", "feature", "F-04",
		"auth", "password_set", "user_id", actorID)
	return nil
}

// validPassword 只卡 8–72 字节：72 是 bcrypt 的输入上限（超过会被静默截断，
// 必须显式拒绝而非截断）；过短则爆破面不足。形态规则（大小写 / 数字等）
// 不设，避免把强度误导成合规字符组合游戏。
func validPassword(password string) error {
	if n := len(password); n < minPasswordBytes || n > maxPasswordBytes {
		return ErrPasswordWeak
	}
	return nil
}
