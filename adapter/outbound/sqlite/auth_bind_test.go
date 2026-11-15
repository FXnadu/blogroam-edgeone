package sqlite

import (
	"context"
	"errors"
	"testing"

	"blogroam/core/usecase/account"
)

// F-04 v0.2 / P0：真实 SQLite 上的身份冲突修复与登录态绑定。
// 用临时库 + 仓库 migrations（含 0004），验证「零迁移、一行双身份」。

func bindCtx() context.Context { return context.Background() }

func newBindStore(t *testing.T) *AccountStore {
	t.Helper()
	db, _ := openTestDB(t)
	return NewAccountStore(db)
}

func countUsers(t *testing.T, s *AccountStore) int {
	t.Helper()
	var n int
	if err := s.db.Read().QueryRowContext(bindCtx(), `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		t.Fatalf("count users: %v", err)
	}
	return n
}

// P0 回归：GitHub 主邮箱撞已有邮箱账号时，原实现报
// `UNIQUE constraint failed: users.email`（HTTP 500），现在必须返回明确哨兵。
func TestEnsureUserByGitHubEmailConflict(t *testing.T) {
	s := newBindStore(t)
	ctx := bindCtx()
	if _, err := s.EnsureUserByEmail(ctx, "me@example.com", "me", 100); err != nil {
		t.Fatalf("seed email user: %v", err)
	}
	_, err := s.EnsureUserByGitHub(ctx, "GH-1", "gh-user", "me@example.com", 200)
	if !errors.Is(err, account.ErrIdentityConflict) {
		t.Fatalf("want ErrIdentityConflict, got %v", err)
	}
	if n := countUsers(t, s); n != 1 {
		t.Fatalf("冲突时不应新增 users 行，got %d", n)
	}
	// 明确拒绝后，用户按提示先邮箱登录，再到账号页绑定 GitHub 应该能成功。
	owner, err := s.EnsureUserByEmail(ctx, "me@example.com", "me", 300)
	if err != nil {
		t.Fatalf("lookup owner: %v", err)
	}
	bound, err := s.BindGitHub(ctx, owner.ID, "GH-1", 300)
	if err != nil {
		t.Fatalf("BindGitHub after conflict: %v", err)
	}
	if !bound.HasGitHub || !bound.HasEmail {
		t.Fatalf("绑定后应同时持有两种身份：%+v", bound)
	}
	if n := countUsers(t, s); n != 1 {
		t.Fatalf("绑定不应新增 users 行，got %d", n)
	}
}

// F-04 v0.11 换绑邮箱：覆盖已有 email，且不新增 users 行；目标被占用时哨兵返回。
func TestChangeEmail(t *testing.T) {
	s := newBindStore(t)
	ctx := bindCtx()
	me, err := s.EnsureUserByEmail(ctx, "old@example.com", "me", 100)
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}
	changed, err := s.ChangeEmail(ctx, me.ID, "new@example.com", 200)
	if err != nil {
		t.Fatalf("ChangeEmail: %v", err)
	}
	if changed.Email != "new@example.com" || !changed.HasEmail {
		t.Fatalf("邮箱未替换：%+v", changed)
	}
	if n := countUsers(t, s); n != 1 {
		t.Fatalf("换绑不应新增 users 行，got %d", n)
	}

	owner, err := s.EnsureUserByEmail(ctx, "taken@example.com", "owner", 300)
	if err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	if _, err := s.ChangeEmail(ctx, me.ID, "taken@example.com", 400); !errors.Is(err, account.ErrBindConflict) {
		t.Fatalf("占用邮箱 want ErrBindConflict, got %v", err)
	}
	if _, err := s.ChangeEmail(ctx, "01UNKNOWN000000000000000000", "x@example.com", 500); !errors.Is(err, account.ErrBindForbidden) {
		t.Fatalf("未知账号 want ErrBindForbidden, got %v", err)
	}
	if cur, err := s.EnsureUserByEmail(ctx, "taken@example.com", "owner", 600); err != nil || cur.ID != owner.ID {
		t.Fatalf("冲突账号不应被改动：%+v / %v", cur, err)
	}
}

// 同一 GitHub 账号重复登录仍是同一行（E-04-14），且仍带主邮箱不冲突。
func TestEnsureUserByGitHubIdempotent(t *testing.T) {
	s := newBindStore(t)
	ctx := bindCtx()
	a, err := s.EnsureUserByGitHub(ctx, "GH-1", "gh", "gh@example.com", 100)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	b, err := s.EnsureUserByGitHub(ctx, "GH-1", "gh-renamed", "gh@example.com", 200)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if a.ID != b.ID || countUsers(t, s) != 1 {
		t.Fatalf("同 github_id 应收敛到同一行：%s / %s, n=%d", a.ID, b.ID, countUsers(t, s))
	}
}

// GitHub 未返回邮箱：仍是第二个账号（E-04-13 已知限制，不做自动关联）。
func TestEnsureUserByGitHubWithoutEmailStillCreatesSeparateUser(t *testing.T) {
	s := newBindStore(t)
	ctx := bindCtx()
	if _, err := s.EnsureUserByEmail(ctx, "me@example.com", "me", 100); err != nil {
		t.Fatalf("seed email user: %v", err)
	}
	if _, err := s.EnsureUserByGitHub(ctx, "GH-NO-EMAIL", "gh", "", 200); err != nil {
		t.Fatalf("github without email: %v", err)
	}
	if n := countUsers(t, s); n != 2 {
		t.Fatalf("GitHub 无邮箱时 v0.2 仍建第二行（已知限制），got %d", n)
	}
}

func TestBindEmailAndGitHubOnRealDB(t *testing.T) {
	s := newBindStore(t)
	ctx := bindCtx()

	// 纯 GitHub 账号 → 绑定邮箱。
	ghUser, err := s.EnsureUserByGitHub(ctx, "GH-A", "gh-a", "", 100)
	if err != nil {
		t.Fatalf("seed github user: %v", err)
	}
	bound, err := s.BindEmail(ctx, ghUser.ID, "new@example.com", 200)
	if err != nil {
		t.Fatalf("BindEmail: %v", err)
	}
	if bound.ID != ghUser.ID || !bound.HasGitHub || !bound.HasEmail || bound.Email != "new@example.com" {
		t.Fatalf("绑定结果不正确：%+v", bound)
	}
	if n := countUsers(t, s); n != 1 {
		t.Fatalf("绑定不应新增 users 行，got %d", n)
	}

	// 重复绑定 → ErrBindAlready。
	if _, err := s.BindEmail(ctx, ghUser.ID, "another@example.com", 300); !errors.Is(err, account.ErrBindAlready) {
		t.Fatalf("重复绑定 want ErrBindAlready, got %v", err)
	}

	// 目标邮箱已被占用 → ErrBindConflict，不产生任何写入。
	other, err := s.EnsureUserByGitHub(ctx, "GH-B", "gh-b", "", 400)
	if err != nil {
		t.Fatalf("seed second github user: %v", err)
	}
	if _, err := s.BindEmail(ctx, other.ID, "new@example.com", 500); !errors.Is(err, account.ErrBindConflict) {
		t.Fatalf("目标被占用 want ErrBindConflict, got %v", err)
	}

	// 纯邮箱账号 → 绑定 GitHub，且 GitHub 主邮箱不覆盖账号邮箱。
	emailUser, err := s.EnsureUserByEmail(ctx, "only@example.com", "only", 600)
	if err != nil {
		t.Fatalf("seed email-only user: %v", err)
	}
	boundGH, err := s.BindGitHub(ctx, emailUser.ID, "GH-C", 700)
	if err != nil {
		t.Fatalf("BindGitHub: %v", err)
	}
	if !boundGH.HasGitHub || !boundGH.HasEmail || boundGH.Email != "only@example.com" {
		t.Fatalf("绑定 GitHub 结果不正确：%+v", boundGH)
	}
	if _, err := s.BindGitHub(ctx, emailUser.ID, "GH-D", 800); !errors.Is(err, account.ErrBindAlready) {
		t.Fatalf("重复绑定 GitHub want ErrBindAlready, got %v", err)
	}
	// 用一个**尚未绑定 GitHub** 的纯邮箱账号，尝试绑已被占用的 GH-C。
	third, err := s.EnsureUserByEmail(ctx, "third@example.com", "third", 850)
	if err != nil {
		t.Fatalf("seed third user: %v", err)
	}
	if _, err := s.BindGitHub(ctx, third.ID, "GH-C", 900); !errors.Is(err, account.ErrBindConflict) {
		t.Fatalf("目标 GitHub 被占用 want ErrBindConflict, got %v", err)
	}

	// 账号不存在 → ErrBindForbidden（不泄漏「谁存在」）。
	if _, err := s.BindEmail(ctx, "NO-SUCH-USER", "x@example.com", 1000); !errors.Is(err, account.ErrBindForbidden) {
		t.Fatalf("账号不存在 want ErrBindForbidden, got %v", err)
	}
}

// /auth/me 的身份标记必须来自 users 行，而不是用例层猜测。
func TestPrincipalByTokenCarriesIdentityFlags(t *testing.T) {
	s := newBindStore(t)
	ctx := bindCtx()
	u, err := s.EnsureUserByEmail(ctx, "me@example.com", "me", 100)
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if err := s.CreateSession(ctx, &account.Session{
		UserID: u.ID, TokenHash: "hash-1", CreatedAt: 100, ExpiresAt: 999999,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	p, err := s.PrincipalByToken(ctx, "hash-1", 200)
	if err != nil || p == nil {
		t.Fatalf("PrincipalByToken: %v / %v", p, err)
	}
	if p.HasEmail != true || p.HasGitHub != false {
		t.Fatalf("纯邮箱账号标记不正确：%+v", p)
	}
	if _, err := s.BindGitHub(ctx, u.ID, "GH-FLAGS", 300); err != nil {
		t.Fatalf("BindGitHub: %v", err)
	}
	p2, err := s.PrincipalByToken(ctx, "hash-1", 400)
	if err != nil || p2 == nil {
		t.Fatalf("PrincipalByToken after bind: %v / %v", p2, err)
	}
	if !p2.HasGitHub || !p2.HasEmail {
		t.Fatalf("绑定后标记未更新：%+v", p2)
	}
}
