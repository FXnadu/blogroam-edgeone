package sqlite

import (
	"context"
	"fmt"

	"blogroam/core/model"
)

// cli_admin.go 给 T-5.5 admin 运维命令补的短 UPDATE（Q-10）。
// 只动 users.role，不改 display_name / status，也不碰 sessions，
// 避免影响在线会话；role 枚举由 cli 层校验 + schema CHECK（X-02 C-02）双重保证。

// SetRole 只更新 users.role（Q-10：v1 role 提升由 admin set-role 运维命令执行）。
// found=false 表示用户不存在（E-07-07），cli 层据此给出清晰提示。
func (r *Repository) SetRole(ctx context.Context, id model.UserID, role model.Role) (bool, error) {
	res, err := r.db.Write().ExecContext(ctx,
		`UPDATE users SET role = ? WHERE id = ?`, role, id)
	if err != nil {
		return false, fmt.Errorf("set role %s for user %s: %w", role, id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}
