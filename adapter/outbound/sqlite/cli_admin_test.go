package sqlite

import (
	"context"
	"testing"

	"blogroam/core/model"
)

// TestSetRoleOnlyChangesRole 覆盖 T-5.5 set-role 落库侧（Q-10）：
// 只改 users.role，枚举回退生效，用户不存在返回 found=false，
// schema CHECK 兜底拒绝非法 role。
func TestSetRoleOnlyChangesRole(t *testing.T) {
	ctx := context.Background()
	db, repo := openTestDB(t)
	if _, err := db.Write().ExecContext(ctx,
		`INSERT INTO users (id, github_id, display_name, role, status, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		"u-role", "gh-role", "待提升", "blogger", "active", clk.t.Unix()); err != nil {
		t.Fatalf("insert user: %v", err)
	}

	// blogger → admin：命中，role 改变、其他字段不动。
	found, err := repo.SetRole(ctx, model.UserID("u-role"), model.RoleAdmin)
	if err != nil || !found {
		t.Fatalf("SetRole(admin): found=%v err=%v", found, err)
	}
	var role, name string
	if err := db.Read().QueryRowContext(ctx,
		`SELECT role, display_name FROM users WHERE id='u-role'`).Scan(&role, &name); err != nil {
		t.Fatalf("read user: %v", err)
	}
	if role != "admin" || name != "待提升" {
		t.Fatalf("role=%q name=%q，want admin / 待提升（只改 role）", role, name)
	}

	// admin → blogger：枚举回退同样生效。
	if found, err := repo.SetRole(ctx, model.UserID("u-role"), model.RoleBlogger); err != nil || !found {
		t.Fatalf("SetRole(blogger): found=%v err=%v", found, err)
	}
	if err := db.Read().QueryRowContext(ctx,
		`SELECT role FROM users WHERE id='u-role'`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	if role != "blogger" {
		t.Fatalf("role=%q, want blogger", role)
	}

	// 用户不存在：found=false，不报错（cli 层据此给出 E-07-07 提示）。
	if found, err := repo.SetRole(ctx, model.UserID("nobody"), model.RoleAdmin); err != nil || found {
		t.Fatalf("不存在的用户应 found=false: found=%v err=%v", found, err)
	}

	// schema CHECK（X-02 C-02）兜底：非法 role 直接写库会被拒。
	if _, err := db.Write().ExecContext(ctx,
		`UPDATE users SET role='superadmin' WHERE id='u-role'`); err == nil {
		t.Fatal("非法 role 应被 schema CHECK 拒绝")
	}
}
