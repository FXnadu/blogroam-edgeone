package account

// deletion.go · F-04 v0.13 自助注销冷静期
// ---------------------------------------------------------------------------
// 与 v0.12 的「即时注销」不同，v0.13 起注销分两步：
//   1. RequestAccountDeletion：校验旧身份（有密码走密码，有邮箱无密码走邮箱
//      验证码，纯 GitHub 账号则会话本身即所有权证明），通过后把
//      deletion_scheduled_at 设为 now + 7d，账号仍 active、可正常使用；
//   2. 冷静期到期后由后台循环调用 ExecuteScheduledDeletions，逐个执行
//      DeleteAccountData 真正匿名化（与 v0.12 同一事务边界）。
// 冷静期内用户可随时 CancelAccountDeletion 撤销。
//
// 安全口径：
//   - 身份校验复用 email_change.go 的 verifyCurrentIdentity（密码 / 邮箱验证码），
//     纯 GitHub 账号无密码无邮箱时放行（会话已证明所有权）；
//   - 最后一个 active 管理员不允许调度注销（E-04-26，在 Store 层拦截）；
//   - 调度时间由服务端时钟决定，客户端不能指定。

import (
	"context"
	"fmt"
	"log/slog"

	"blogroam/core/model"
)

// DeletionCoolingPeriod 是注销冷静期时长（7 天）。调度时间 = now + 该值。
const DeletionCoolingPeriod = 7 * 24 * 3600 // unix 秒

// RequestAccountDeletion 校验旧身份后，把当前账号的注销调度到 7 天后。
//   - password：已设密码时必填，错误返回 ErrPasswordWrong（E-04-20）；
//   - code：未设密码但已绑定邮箱时必填，向当前邮箱申请后回填；
//   - 纯 GitHub 账号（无密码、无邮箱）：会话本身即所有权证明，无需额外校验。
//
// 返回 scheduledAt（unix 秒 UTC），供前端展示冷静期到期时间。
// 最后一个 active 管理员返回 ErrLastAdmin（E-04-26）。
func (uc *UseCase) RequestAccountDeletion(ctx context.Context, actorID, currentEmail, password, code string) (int64, error) {
	if actorID == "" {
		return 0, ErrBindForbidden
	}
	if err := uc.verifyIdentityForDeletion(ctx, actorID, currentEmail, password, code); err != nil {
		return 0, err
	}

	scheduledAt := uc.clock.Now().Unix() + DeletionCoolingPeriod
	if err := uc.store.ScheduleAccountDeletion(ctx, model.UserID(actorID), scheduledAt); err != nil {
		return 0, err
	}
	slog.InfoContext(ctx, "account_deletion_scheduled", "feature", "F-04",
		"auth", "account_deletion_scheduled", "scheduled_at", scheduledAt)
	return scheduledAt, nil
}

// CancelAccountDeletion 取消待执行的注销（把 deletion_scheduled_at 置 NULL）。
// 账号不存在或非 active 返回 ErrBindForbidden。
func (uc *UseCase) CancelAccountDeletion(ctx context.Context, actorID string) error {
	if actorID == "" {
		return ErrBindForbidden
	}
	if err := uc.store.CancelAccountDeletion(ctx, model.UserID(actorID)); err != nil {
		return err
	}
	slog.InfoContext(ctx, "account_deletion_cancelled", "feature", "F-04",
		"auth", "account_deletion_cancelled")
	return nil
}

// ExecuteScheduledDeletions 供后台循环调用：找出所有 deletion_scheduled_at <= now
// 的 active 账号，逐个执行真正注销（DeleteAccountData）。返回已注销数量。
// 单个账号失败只记日志、不中断整轮（下一轮重试），避免一个异常账号卡住其它到期账号。
func (uc *UseCase) ExecuteScheduledDeletions(ctx context.Context, now int64) (int, error) {
	users, err := uc.store.ListScheduledDeletionsDue(ctx, now)
	if err != nil {
		return 0, fmt.Errorf("account: list scheduled deletions: %w", err)
	}
	done := 0
	for _, u := range users {
		if err := uc.store.DeleteAccountData(ctx, u.ID, u.Email, now); err != nil {
			// ErrLastAdmin 不该出现（调度时已拦截）；其余错误记日志后跳过，
			// 下一轮该账号仍在到期列表里会重试。
			slog.WarnContext(ctx, "account_deletion_exec_failed", "feature", "F-04",
				"auth", "account_deletion_exec_failed", "user_id", u.ID.String(), "error", err.Error())
			continue
		}
		done++
		slog.InfoContext(ctx, "account_deleted", "feature", "F-04", "auth", "account_deleted")
	}
	return done, nil
}

// verifyIdentityForDeletion 校验当前账号所有权，作为注销前的二次确认：
//   - 已设密码 → 必须输入当前密码（E-04-20）；
//   - 未设密码但已绑定邮箱 → 必须回填发到当前邮箱的 6 位验证码；
//   - 未设密码且未绑定邮箱（纯 GitHub 账号）→ 会话本身即证明，直接放行。
func (uc *UseCase) verifyIdentityForDeletion(ctx context.Context, actorID, currentEmail, password, code string) error {
	hash, err := uc.store.PasswordHashOf(ctx, model.UserID(actorID))
	if err != nil {
		return err
	}
	if hash != "" {
		return uc.verifyPassword(ctx, hash, password)
	}
	// 无密码：有邮箱走验证码，无邮箱（纯 GitHub）放行。
	if currentEmail == "" {
		return nil
	}
	return uc.verifyEmailCode(ctx, currentEmail, code)
}
