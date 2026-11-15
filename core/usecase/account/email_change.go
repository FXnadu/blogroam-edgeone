package account

// email_change.go · F-04 v0.11 换绑邮箱
// ---------------------------------------------------------------------------
// 与「补绑第二种身份」（bind.go）的区别：邮箱已经存在，需要覆盖。
// 安全性分两步，缺一不可：
//   1. 旧身份校验（本文件的 RequestEmailChange）：已设密码必须输入当前密码；
//      未设密码则向**当前邮箱**发验证码，用户回填验证码。校验通过后才允许
//      向新邮箱发确认链接——防会话被盗后直接把邮箱换成攻击者的；
//   2. 新邮箱所有权校验（点链接）：带 email_change 意图的 magic_links 只能
//      由第 1 步签发，消费者必须与签发时的会话同账号（completeEmailBind），
//      防止改错邮箱把账号锁死，也防止凭证被挪用到别的账号。
//
// 邮箱被其它账号占用：申请时就前置拒绝（E-04-16），点击时 ChangeEmail 仍会
// 在事务内原子复核一次，避免并发抢注。

import (
	"context"
	"fmt"
	"log/slog"

	"blogroam/core/model"

	"golang.org/x/crypto/bcrypt"
)

// RequestEmailChangeCode 向当前邮箱发送 6 位验证码，作为无密码账号的旧身份证明。
// actorID / currentEmail 均来自当前有效会话（入口层由 Principal 读取）。
func (uc *UseCase) RequestEmailChangeCode(ctx context.Context, actorID, currentEmail string) error {
	if actorID == "" {
		return ErrBindForbidden
	}
	email := normalizeEmail(currentEmail)
	if !validEmail(email) {
		return ErrInvalidEmail
	}
	// 复用登录验证码的同一套一次性凭证：同 TTL、同用后即焚、同严格限流。
	// redirect 带上 change=email 标记，仅用于邮件文案区分用途；登录时会被
	// sanitizeRedirect 丢弃 query，落点仍是 /account。
	return uc.issueMagicLink(ctx, email, accountPath+"?change=email", model.ScopeReader)
}

// RequestEmailChange 校验旧身份后，向新邮箱发一封带换绑意图的确认链接。
//   - password：已设密码时必填，错误返回 ErrPasswordWrong（E-04-20）；
//   - code：未设密码时必填，向当前邮箱申请后回填，错误按 E-04-08 / E-04-09。
func (uc *UseCase) RequestEmailChange(ctx context.Context, actorID, currentEmail, newEmail, password, code string) error {
	if actorID == "" {
		return ErrBindForbidden
	}
	cur := normalizeEmail(currentEmail)
	if !validEmail(cur) {
		return ErrInvalidEmail
	}
	next := normalizeEmail(newEmail)
	if !validEmail(next) {
		return ErrInvalidEmail
	}
	if next == cur {
		return ErrBindAlready
	}

	if err := uc.verifyCurrentIdentity(ctx, actorID, cur, password, code); err != nil {
		return err
	}

	// 目标邮箱占用前置判断：让用户在申请阶段就拿到明确反馈。
	// 真正的写入仍由 ChangeEmail 在事务内复核。
	owner, _, err := uc.store.LookupCredentialByEmail(ctx, next)
	if err != nil {
		return fmt.Errorf("account: lookup new email: %w", err)
	}
	if owner != nil {
		if owner.ID.String() == actorID {
			return ErrBindAlready
		}
		return ErrBindConflict
	}

	return uc.issueMagicLink(ctx, next, bindRedirect("email_change", actorID), model.ScopeReader)
}

// verifyCurrentIdentity 校验当前账号的旧身份：有密码走密码，无密码走邮箱验证码。
func (uc *UseCase) verifyCurrentIdentity(ctx context.Context, actorID, currentEmail, password, code string) error {
	hash, err := uc.store.PasswordHashOf(ctx, model.UserID(actorID))
	if err != nil {
		return err
	}
	if hash != "" {
		return uc.verifyPassword(ctx, hash, password)
	}
	return uc.verifyEmailCode(ctx, currentEmail, code)
}

// verifyPassword 校验当前密码哈希与明文是否匹配；不匹配返回 ErrPasswordWrong。
func (uc *UseCase) verifyPassword(ctx context.Context, hash, password string) error {
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		warn(ctx, "auth_email_change_rejected", "email_change_password_wrong")
		return ErrPasswordWrong
	}
	return nil
}

// verifyEmailCode 消费发到当前邮箱的 6 位验证码（用后即焚）。
// 验证码无效 / 过期分别返回 ErrMagicTokenInvalid / ErrMagicTokenExpired。
func (uc *UseCase) verifyEmailCode(ctx context.Context, currentEmail, code string) error {
	if !validCode(code) {
		return ErrMagicTokenInvalid
	}
	now := uc.clock.Now().Unix()
	ml, res, err := uc.store.ConsumeMagicLinkByCode(ctx, currentEmail, code, now)
	if err != nil {
		return fmt.Errorf("account: consume email change code: %w", err)
	}
	switch res {
	case ConsumeExpired:
		slog.InfoContext(ctx, "auth_token_expired", "feature", "F-04", "auth", "token_expired")
		return ErrMagicTokenExpired
	case ConsumeNotFound, ConsumeReplayed:
		warn(ctx, "auth_email_change_rejected", "email_change_code_invalid")
		return ErrMagicTokenInvalid
	}
	if ml == nil {
		return ErrMagicTokenInvalid
	}
	return nil
}
