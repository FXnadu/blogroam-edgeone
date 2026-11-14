package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"blogroam/core/model"
	"blogroam/core/usecase/account"
	"blogroam/platform/idgen"
)

// AccountStore 落 users / sessions / magic_links / oauth_states 四张表
// （migrations/0001_init.up.sql；F-04 / T-2.1~T-2.3）。
//
// 结构性满足 account.Store 窄接口：一次性凭证只以 SHA-256 哈希入库，
// 消费一律用 `UPDATE ... WHERE used_at IS NULL / consumed_at IS NULL`
// 条件更新防并发重放（X-04 S-02 / E-04-08 / UC-04-03 / UC-04-10）。
type AccountStore struct{ db *DB }

// 编译期断言：实现 account.Store。
var _ account.Store = (*AccountStore)(nil)

// NewAccountStore 构造（组合根装配；与 Repository 共用同一 DB）。
func NewAccountStore(db *DB) *AccountStore { return &AccountStore{db: db} }

// ---- oauth_states ----

func (s *AccountStore) CreateOAuthState(ctx context.Context, st *account.OAuthState) error {
	_, err := s.db.Write().ExecContext(ctx, `
INSERT INTO oauth_states (id, state_hash, pkce_verifier, redirect_to, created_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?)`,
		idgen.New(), st.StateHash, st.Verifier, st.RedirectTo, st.CreatedAt, st.ExpiresAt)
	if err != nil {
		return fmt.Errorf("insert oauth state: %w", err)
	}
	return nil
}

// ConsumeOAuthState 条件更新命中即消费（只 1 个请求能成功）；未命中时回查
// 区分「不存在 / 已消费 / 已过期」，供用例映射 E-04-01 / E-04-02。
func (s *AccountStore) ConsumeOAuthState(ctx context.Context, stateHash string, now int64) (*account.OAuthState, account.ConsumeResult, error) {
	res, err := s.db.Write().ExecContext(ctx, `
UPDATE oauth_states SET consumed_at = ?
WHERE state_hash = ? AND consumed_at IS NULL AND expires_at > ?`, now, stateHash, now)
	if err != nil {
		return nil, account.ConsumeNotFound, fmt.Errorf("consume oauth state: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, account.ConsumeNotFound, err
	}
	if n == 1 {
		var st account.OAuthState
		err := s.db.Read().QueryRowContext(ctx, `
SELECT state_hash, pkce_verifier, redirect_to, created_at, expires_at
FROM oauth_states WHERE state_hash = ?`, stateHash).Scan(
			&st.StateHash, &st.Verifier, &st.RedirectTo, &st.CreatedAt, &st.ExpiresAt)
		if err != nil {
			return nil, account.ConsumeNotFound, fmt.Errorf("read consumed oauth state: %w", err)
		}
		return &st, account.ConsumeOK, nil
	}
	var consumed sql.NullInt64
	var expires int64
	err = s.db.Read().QueryRowContext(ctx,
		`SELECT consumed_at, expires_at FROM oauth_states WHERE state_hash = ?`, stateHash).
		Scan(&consumed, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, account.ConsumeNotFound, nil
	}
	if err != nil {
		return nil, account.ConsumeNotFound, fmt.Errorf("lookup oauth state: %w", err)
	}
	if consumed.Valid {
		return nil, account.ConsumeReplayed, nil
	}
	if expires <= now {
		return nil, account.ConsumeExpired, nil
	}
	return nil, account.ConsumeNotFound, nil
}

// ---- magic_links ----

func (s *AccountStore) CreateMagicLink(ctx context.Context, m *account.MagicLink) error {
	_, err := s.db.Write().ExecContext(ctx, `
INSERT INTO magic_links (id, token_hash, email, redirect_to, created_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?)`,
		idgen.New(), m.TokenHash, m.Email, m.RedirectTo, m.CreatedAt, m.ExpiresAt)
	if err != nil {
		return fmt.Errorf("insert magic link: %w", err)
	}
	return nil
}

// ConsumeMagicLink 条件更新命中即消费（用后即焚）；未命中回查区分重放 / 过期 / 不存在。
func (s *AccountStore) ConsumeMagicLink(ctx context.Context, tokenHash string, now int64) (*account.MagicLink, account.ConsumeResult, error) {
	res, err := s.db.Write().ExecContext(ctx, `
UPDATE magic_links SET used_at = ?
WHERE token_hash = ? AND used_at IS NULL AND expires_at > ?`, now, tokenHash, now)
	if err != nil {
		return nil, account.ConsumeNotFound, fmt.Errorf("consume magic link: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, account.ConsumeNotFound, err
	}
	if n == 1 {
		var ml account.MagicLink
		err := s.db.Read().QueryRowContext(ctx, `
SELECT token_hash, email, redirect_to, created_at, expires_at
FROM magic_links WHERE token_hash = ?`, tokenHash).Scan(
			&ml.TokenHash, &ml.Email, &ml.RedirectTo, &ml.CreatedAt, &ml.ExpiresAt)
		if err != nil {
			return nil, account.ConsumeNotFound, fmt.Errorf("read consumed magic link: %w", err)
		}
		return &ml, account.ConsumeOK, nil
	}
	var used sql.NullInt64
	var expires int64
	err = s.db.Read().QueryRowContext(ctx,
		`SELECT used_at, expires_at FROM magic_links WHERE token_hash = ?`, tokenHash).
		Scan(&used, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, account.ConsumeNotFound, nil
	}
	if err != nil {
		return nil, account.ConsumeNotFound, fmt.Errorf("lookup magic link: %w", err)
	}
	if used.Valid {
		return nil, account.ConsumeReplayed, nil
	}
	if expires <= now {
		return nil, account.ConsumeExpired, nil
	}
	return nil, account.ConsumeNotFound, nil
}

// ---- users ----

// EnsureUserByGitHub 首次登录隐式建号（role=blogger / status=active），
// 之后只更新 last_login_at；并发首次登录靠 github_id 唯一约束 + ON CONFLICT
// 收敛到同一账号（E-04-14）。
func (s *AccountStore) EnsureUserByGitHub(ctx context.Context, githubID, displayName, email string, now int64) (*account.User, error) {
	_, err := s.db.Write().ExecContext(ctx, `
INSERT INTO users (id, github_id, email, display_name, role, status, created_at, last_login_at)
VALUES (?, ?, ?, ?, 'blogger', 'active', ?, ?)
ON CONFLICT (github_id) DO UPDATE SET last_login_at = excluded.last_login_at`,
		idgen.New(), githubID, nullIfEmpty(email), displayName, now, now)
	if err != nil {
		return nil, fmt.Errorf("ensure github user: %w", err)
	}
	return s.scanUser(ctx,
		`SELECT id, display_name, COALESCE(email, ''), role, status FROM users WHERE github_id = ?`, githubID)
}

// EnsureUserByEmail 同上，按 email 唯一约束收敛；display_name 取自邮箱本地部分。
func (s *AccountStore) EnsureUserByEmail(ctx context.Context, email, displayName string, now int64) (*account.User, error) {
	_, err := s.db.Write().ExecContext(ctx, `
INSERT INTO users (id, github_id, email, display_name, role, status, created_at, last_login_at)
VALUES (?, NULL, ?, ?, 'blogger', 'active', ?, ?)
ON CONFLICT (email) DO UPDATE SET last_login_at = excluded.last_login_at`,
		idgen.New(), email, displayName, now, now)
	if err != nil {
		return nil, fmt.Errorf("ensure email user: %w", err)
	}
	return s.scanUser(ctx,
		`SELECT id, display_name, COALESCE(email, ''), role, status FROM users WHERE email = ?`, email)
}

func (s *AccountStore) scanUser(ctx context.Context, query, arg string) (*account.User, error) {
	var u account.User
	var id, role, status string
	if err := s.db.Read().QueryRowContext(ctx, query, arg).
		Scan(&id, &u.DisplayName, &u.Email, &role, &status); err != nil {
		return nil, fmt.Errorf("scan user: %w", err)
	}
	u.ID = model.UserID(id)
	u.Role = model.Role(role)
	u.Status = model.AccountStatus(status)
	return &u, nil
}

// ---- sessions ----

// CreateSession 只写 token_hash；ID 由本层生成（用例不依赖 idgen）。
func (s *AccountStore) CreateSession(ctx context.Context, sess *account.Session) error {
	id := sess.ID
	if id == "" {
		id = idgen.New()
		sess.ID = id
	}
	_, err := s.db.Write().ExecContext(ctx, `
INSERT INTO sessions (id, user_id, token_hash, created_at, expires_at)
VALUES (?, ?, ?, ?, ?)`,
		id, sess.UserID.String(), sess.TokenHash, sess.CreatedAt, sess.ExpiresAt)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return nil
}

// PrincipalByToken 只认「未注销且未过期」的会话；无匹配返回 (nil, nil)。
func (s *AccountStore) PrincipalByToken(ctx context.Context, tokenHash string, now int64) (*account.Principal, error) {
	var p account.Principal
	var id, role, status string
	var email sql.NullString
	err := s.db.Read().QueryRowContext(ctx, `
SELECT u.id, u.display_name, u.email, u.role, u.status
FROM sessions s JOIN users u ON u.id = s.user_id
WHERE s.token_hash = ? AND s.revoked_at IS NULL AND s.expires_at > ?`,
		tokenHash, now).Scan(&id, &p.DisplayName, &email, &role, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("principal by token: %w", err)
	}
	p.ID = model.UserID(id)
	p.Email = email.String
	p.Role = model.Role(role)
	p.Status = model.AccountStatus(status)
	return &p, nil
}

// RevokeSession 只标记当前 token_hash 对应的会话（UC-04-07），不物理删除。
func (s *AccountStore) RevokeSession(ctx context.Context, tokenHash string, now int64) (bool, error) {
	res, err := s.db.Write().ExecContext(ctx, `
UPDATE sessions SET revoked_at = ? WHERE token_hash = ? AND revoked_at IS NULL`, now, tokenHash)
	if err != nil {
		return false, fmt.Errorf("revoke session: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}
