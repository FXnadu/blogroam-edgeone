package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"blogroam/core/model"
	"blogroam/core/usecase/account"
	"blogroam/platform/idgen"
)

// users 视图统一列（含 F-04 v0.2 的两种身份标记、v0.6 的密码标记、
// v0.9 的头像外链与 v0.13 的注销调度时间）；列顺序必须与 scanUser 的
// Scan 参数一一对应。
const userColumns = `id, display_name, COALESCE(email, ''), role, status,
       github_id IS NOT NULL, email IS NOT NULL, password_hash IS NOT NULL,
       COALESCE(avatar_url, ''), COALESCE(deletion_scheduled_at, 0)`

const (
	userByIDQuery     = `SELECT ` + userColumns + ` FROM users WHERE id = ?`
	userByGitHubQuery = `SELECT ` + userColumns + ` FROM users WHERE github_id = ?`
	userByEmailQuery  = `SELECT ` + userColumns + ` FROM users WHERE email = ?`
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
INSERT INTO oauth_states (id, state_hash, pkce_verifier, redirect_to, created_at, expires_at, scope)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
		idgen.New(), st.StateHash, st.Verifier, st.RedirectTo, st.CreatedAt, st.ExpiresAt,
		string(account.NormalizeScope(st.Scope)))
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
		var scope string
		err := s.db.Read().QueryRowContext(ctx, `
SELECT state_hash, pkce_verifier, redirect_to, created_at, expires_at, scope
FROM oauth_states WHERE state_hash = ?`, stateHash).Scan(
			&st.StateHash, &st.Verifier, &st.RedirectTo, &st.CreatedAt, &st.ExpiresAt, &scope)
		if err != nil {
			return nil, account.ConsumeNotFound, fmt.Errorf("read consumed oauth state: %w", err)
		}
		st.Scope = account.NormalizeScope(model.SessionScope(scope))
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
INSERT INTO magic_links (id, token_hash, email, redirect_to, created_at, expires_at, scope)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
		idgen.New(), m.TokenHash, m.Email, m.RedirectTo, m.CreatedAt, m.ExpiresAt,
		string(account.NormalizeScope(m.Scope)))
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
		var scope string
		err := s.db.Read().QueryRowContext(ctx, `
SELECT token_hash, email, redirect_to, created_at, expires_at, scope
FROM magic_links WHERE token_hash = ?`, tokenHash).Scan(
			&ml.TokenHash, &ml.Email, &ml.RedirectTo, &ml.CreatedAt, &ml.ExpiresAt, &scope)
		if err != nil {
			return nil, account.ConsumeNotFound, fmt.Errorf("read consumed magic link: %w", err)
		}
		ml.Scope = account.NormalizeScope(model.SessionScope(scope))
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

// ConsumeMagicLinkByCode 按「邮箱 + 6 位验证码」消费凭证（F-04 v0.4）。
// 验证码由 token_hash 派生（account.CodeOfTokenHash），不落库；实现取该邮箱
// 的凭证行（含已消费 / 已过期的，用于区分 E-04-08/09），按 created_at 倒序
// 找第一条派生码匹配的行：未消费未过期 → 条件更新消费（与 ConsumeMagicLink
// 同口径）；已消费 → Replay；过期 → Expired；无匹配 → NotFound。
// 同邮箱行数受 X-01 §3 严格限流（10 次/分）与 15 分钟 TTL 约束，扫描量级
// 安全；LIMIT 200 作防御上限（覆盖限流口径下 20 分钟以上的累积窗口绰绰有余）。
func (s *AccountStore) ConsumeMagicLinkByCode(ctx context.Context, email, code string, now int64) (*account.MagicLink, account.ConsumeResult, error) {
	rows, err := s.db.Read().QueryContext(ctx, `
SELECT token_hash, email, redirect_to, created_at, expires_at, used_at, scope
FROM magic_links WHERE email = ? ORDER BY created_at DESC LIMIT 200`, email)
	if err != nil {
		return nil, account.ConsumeNotFound, fmt.Errorf("lookup magic links by email: %w", err)
	}
	defer rows.Close()

	type candidate struct {
		ml   account.MagicLink
		used sql.NullInt64
	}
	var match *candidate
	for rows.Next() {
		var c candidate
		var scope string
		if err := rows.Scan(&c.ml.TokenHash, &c.ml.Email, &c.ml.RedirectTo,
			&c.ml.CreatedAt, &c.ml.ExpiresAt, &c.used, &scope); err != nil {
			return nil, account.ConsumeNotFound, fmt.Errorf("scan magic link: %w", err)
		}
		c.ml.Scope = account.NormalizeScope(model.SessionScope(scope))
		if account.CodeOfTokenHash(c.ml.TokenHash) == code {
			// created_at 倒序：第一条匹配即最新凭证，命中后不再看更旧的。
			match = &c
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, account.ConsumeNotFound, fmt.Errorf("iterate magic links: %w", err)
	}
	if match == nil {
		return nil, account.ConsumeNotFound, nil
	}
	if match.used.Valid {
		return nil, account.ConsumeReplayed, nil
	}
	if match.ml.ExpiresAt <= now {
		return nil, account.ConsumeExpired, nil
	}
	res, err := s.db.Write().ExecContext(ctx, `
UPDATE magic_links SET used_at = ?
WHERE token_hash = ? AND used_at IS NULL AND expires_at > ?`,
		now, match.ml.TokenHash, now)
	if err != nil {
		return nil, account.ConsumeNotFound, fmt.Errorf("consume magic link by code: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, account.ConsumeNotFound, err
	}
	if n != 1 {
		// 并发窗口：另一个请求刚把这条凭证消费掉（用码或点链接）。
		return nil, account.ConsumeReplayed, nil
	}
	return &match.ml, account.ConsumeOK, nil
}

// ---- users ----

// EnsureUserByGitHub 首次登录隐式建号（role=blogger / status=active），
// 之后只更新 last_login_at；并发首次登录靠 github_id 唯一约束 + ON CONFLICT
// 收敛到同一账号（E-04-14）。
//
// P0 修复（F-04 v0.2）：原实现只写 `ON CONFLICT (github_id)`，捕不到
// `users.email` 的唯一约束——GitHub 主邮箱若已属于一个邮箱账号，登录会
// 直接 500（`UNIQUE constraint failed: users.email`）。现在按方案 A 明确
// 返回 account.ErrIdentityConflict（409 E-04-16），提示先邮箱登录再到
// 账号页绑定；**不自动关联 / 不静默合并**，避免账号接管。
func (s *AccountStore) EnsureUserByGitHub(ctx context.Context, githubID, displayName, email string, now int64) (*account.User, error) {
	tx, err := s.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("ensure github user: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// 1) 已绑定该 github_id：只更新 last_login_at（原行为不变）。
	var existingID string
	err = tx.QueryRowContext(ctx, `SELECT id FROM users WHERE github_id = ?`, githubID).Scan(&existingID)
	if err == nil {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET last_login_at = ? WHERE id = ?`, now, existingID); err != nil {
			return nil, fmt.Errorf("ensure github user: touch: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("ensure github user: commit: %w", err)
		}
		return s.scanUser(ctx, userByIDQuery, existingID)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("ensure github user: lookup github: %w", err)
	}

	// 2) 邮箱已被另一账号占用 → 明确冲突，不建第二个账号、不自动合并。
	if email != "" {
		var ownerID string
		err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE email = ?`, email).Scan(&ownerID)
		if err == nil {
			return nil, account.ErrIdentityConflict
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("ensure github user: lookup email: %w", err)
		}
	}

	// 3) 首次登录建号。
	_, err = tx.ExecContext(ctx, `
INSERT INTO users (id, github_id, email, display_name, role, status, created_at, last_login_at)
VALUES (?, ?, ?, ?, 'blogger', 'active', ?, ?)
ON CONFLICT (github_id) DO UPDATE SET last_login_at = excluded.last_login_at`,
		idgen.New(), githubID, nullIfEmpty(email), displayName, now, now)
	if err != nil {
		// 并发窗口：另一个邮箱登录刚占用该 email。回查确认后给出同一明确冲突，
		// 不依赖具体驱动的错误文本（modernc sqlite / cgo 都可）。
		if email != "" && s.emailTakenElsewhere(ctx, email, githubID) {
			return nil, account.ErrIdentityConflict
		}
		return nil, fmt.Errorf("ensure github user: insert: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("ensure github user: commit: %w", err)
	}
	return s.scanUser(ctx, userByGitHubQuery, githubID)
}

// emailTakenElsewhere 判断 email 是否被「非本 github_id」的账号占用（并发兜底）。
func (s *AccountStore) emailTakenElsewhere(ctx context.Context, email, githubID string) bool {
	var owner string
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT COALESCE(github_id, '') FROM users WHERE email = ?`, email).Scan(&owner)
	return err == nil && owner != githubID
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
	return s.scanUser(ctx, userByEmailQuery, email)
}

func (s *AccountStore) scanUser(ctx context.Context, query, arg string) (*account.User, error) {
	var u account.User
	var id, role, status string
	if err := s.db.Read().QueryRowContext(ctx, query, arg).
		Scan(&id, &u.DisplayName, &u.Email, &role, &status,
			&u.HasGitHub, &u.HasEmail, &u.HasPassword, &u.AvatarURL, &u.DeletionScheduledAt); err != nil {
		return nil, fmt.Errorf("scan user: %w", err)
	}
	u.ID = model.UserID(id)
	u.Role = model.Role(role)
	u.Status = model.AccountStatus(status)
	return &u, nil
}

// ---- 登录态绑定（F-04 v0.2；零迁移，只 UPDATE users 行）------------------

// BindGitHub 把 githubID 补到当前账号。目标身份被占用 / 当前账号已绑定 /
// 账号不存在分别返回 ErrBindConflict / ErrBindAlready / ErrBindForbidden。
func (s *AccountStore) BindGitHub(ctx context.Context, userID model.UserID, githubID string, now int64) (*account.User, error) {
	tx, err := s.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("bind github: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	exists, already, taken, err := s.bindPrecheck(ctx, tx, userID,
		`SELECT github_id FROM users WHERE id = ?`,
		`SELECT id FROM users WHERE github_id = ?`,
		githubID)
	if err != nil {
		return nil, err
	}
	switch {
	case !exists:
		return nil, account.ErrBindForbidden
	case already:
		return nil, account.ErrBindAlready
	case taken:
		return nil, account.ErrBindConflict
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE users SET github_id = ?, last_login_at = ? WHERE id = ? AND github_id IS NULL`,
		githubID, now, userID.String())
	if err != nil {
		return nil, fmt.Errorf("bind github: update: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, account.ErrBindConflict
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("bind github: commit: %w", err)
	}
	return s.scanUser(ctx, userByIDQuery, userID.String())
}

// BindEmail 把 email 补到当前账号（与 BindGitHub 对称）。
func (s *AccountStore) BindEmail(ctx context.Context, userID model.UserID, email string, now int64) (*account.User, error) {
	tx, err := s.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("bind email: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	exists, already, taken, err := s.bindPrecheck(ctx, tx, userID,
		`SELECT email FROM users WHERE id = ?`,
		`SELECT id FROM users WHERE email = ?`,
		email)
	if err != nil {
		return nil, err
	}
	switch {
	case !exists:
		return nil, account.ErrBindForbidden
	case already:
		return nil, account.ErrBindAlready
	case taken:
		return nil, account.ErrBindConflict
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE users SET email = ?, last_login_at = ? WHERE id = ? AND email IS NULL`,
		email, now, userID.String())
	if err != nil {
		return nil, fmt.Errorf("bind email: update: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, account.ErrBindConflict
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("bind email: commit: %w", err)
	}
	return s.scanUser(ctx, userByIDQuery, userID.String())
}

// ChangeEmail 覆盖当前账号的邮箱（F-04 v0.11 换绑）。与 BindEmail 的差别：
// 允许 email 已有值被替换；目标邮箱被其它账号占用返回 ErrBindConflict。
func (s *AccountStore) ChangeEmail(ctx context.Context, userID model.UserID, email string, now int64) (*account.User, error) {
	tx, err := s.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("change email: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var cur sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT email FROM users WHERE id = ?`, userID.String()).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, account.ErrBindForbidden
	}
	if err != nil {
		return nil, fmt.Errorf("change email: lookup current: %w", err)
	}
	var owner string
	err = tx.QueryRowContext(ctx,
		`SELECT id FROM users WHERE email = ? AND id <> ?`, email, userID.String()).Scan(&owner)
	if err == nil {
		return nil, account.ErrBindConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("change email: lookup target: %w", err)
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE users SET email = ?, last_login_at = ? WHERE id = ?`,
		email, now, userID.String())
	if err != nil {
		return nil, fmt.Errorf("change email: update: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, account.ErrBindForbidden
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("change email: commit: %w", err)
	}
	return s.scanUser(ctx, userByIDQuery, userID.String())
}

// bindPrecheck 返回（账号是否存在, 当前账号是否已绑定该方式, 目标身份是否已被占用, 错误）。
// 显式三态，避免用 sql.NullString 的 Valid 混淆「账号不存在」与「存在但未绑定」。
func (s *AccountStore) bindPrecheck(
	ctx context.Context, tx *sql.Tx, userID model.UserID,
	currentSQL, takenSQL, target string,
) (exists, already, taken bool, err error) {
	var cur sql.NullString
	err = tx.QueryRowContext(ctx, currentSQL, userID.String()).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, false, nil
	}
	if err != nil {
		return false, false, false, fmt.Errorf("bind precheck: lookup current: %w", err)
	}
	if cur.Valid {
		return true, true, false, nil
	}
	var owner string
	err = tx.QueryRowContext(ctx, takenSQL, target).Scan(&owner)
	if err == nil {
		return true, false, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return true, false, false, fmt.Errorf("bind precheck: lookup target: %w", err)
	}
	return true, false, false, nil
}

// ---- 密码凭证（F-04 v0.6；迁移 0007 加 users.password_hash）--------------

// LookupCredentialByEmail 返回邮箱账号与其密码哈希；账号不存在 (nil, "", nil)，
// 未设密码哈希为空串。哈希只在 Store 与用例之间流转，不进日志（X-04 S-07）。
func (s *AccountStore) LookupCredentialByEmail(ctx context.Context, email string) (*account.User, string, error) {
	var u account.User
	var id, role, status string
	var hash sql.NullString
	err := s.db.Read().QueryRowContext(ctx, `
SELECT id, display_name, COALESCE(email, ''), role, status,
       github_id IS NOT NULL, email IS NOT NULL, password_hash,
       COALESCE(avatar_url, '')
FROM users WHERE email = ?`, email).Scan(
		&id, &u.DisplayName, &u.Email, &role, &status,
		&u.HasGitHub, &u.HasEmail, &hash, &u.AvatarURL)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("lookup credential: %w", err)
	}
	u.ID = model.UserID(id)
	u.Role = model.Role(role)
	u.Status = model.AccountStatus(status)
	u.HasPassword = hash.Valid
	return &u, hash.String, nil
}

// PasswordHashOf 取当前账号的密码哈希；账号不存在返回 ErrBindForbidden
// （与绑定入口同口径，用例映射 401 E-04-10）。
func (s *AccountStore) PasswordHashOf(ctx context.Context, userID model.UserID) (string, error) {
	var hash sql.NullString
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT password_hash FROM users WHERE id = ?`, userID.String()).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", account.ErrBindForbidden
	}
	if err != nil {
		return "", fmt.Errorf("password hash of: %w", err)
	}
	return hash.String, nil
}

// SetPasswordHash 覆盖写入新密码哈希；账号不存在（0 行命中）返回
// ErrBindForbidden。不动 last_login_at（设置密码不是登录）。
func (s *AccountStore) SetPasswordHash(ctx context.Context, userID model.UserID, passwordHash string) error {
	res, err := s.db.Write().ExecContext(ctx,
		`UPDATE users SET password_hash = ? WHERE id = ?`, passwordHash, userID.String())
	if err != nil {
		return fmt.Errorf("set password hash: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return account.ErrBindForbidden
	}
	return nil
}

// TouchLastLogin 只更新 last_login_at（密码登录路径；GitHub / 邮箱登录在
// Ensure 内更新）。账号不存在返回 ErrBindForbidden，由用例按审计容错处理。
func (s *AccountStore) TouchLastLogin(ctx context.Context, userID model.UserID, now int64) error {
	res, err := s.db.Write().ExecContext(ctx,
		`UPDATE users SET last_login_at = ? WHERE id = ?`, now, userID.String())
	if err != nil {
		return fmt.Errorf("touch last login: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return account.ErrBindForbidden
	}
	return nil
}

// UpdateDisplayName 覆盖昵称（F-04 v0.7）；账号不存在（0 行命中）返回
// ErrBindForbidden。不动 last_login_at（改昵称不是登录）。
func (s *AccountStore) UpdateDisplayName(ctx context.Context, userID model.UserID, displayName string) error {
	res, err := s.db.Write().ExecContext(ctx,
		`UPDATE users SET display_name = ? WHERE id = ?`, displayName, userID.String())
	if err != nil {
		return fmt.Errorf("update display name: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return account.ErrBindForbidden
	}
	return nil
}

// SetAvatarIfEmpty 只在当前头像为空时写入（F-04 v0.9 GitHub 头像补位）。
// 已有头像不覆盖；账号不存在（0 行命中）返回 ErrBindForbidden。
func (s *AccountStore) SetAvatarIfEmpty(ctx context.Context, userID model.UserID, avatarURL string) error {
	res, err := s.db.Write().ExecContext(ctx, `
UPDATE users SET avatar_url = ?
WHERE id = ? AND (avatar_url IS NULL OR avatar_url = '')`, avatarURL, userID.String())
	if err != nil {
		return fmt.Errorf("set avatar if empty: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return account.ErrBindForbidden
	}
	return nil
}

// ---- sessions ----

// CreateSession 只写 token_hash；ID 由本层生成（用例不依赖 idgen）。
// scope 是签发入口，管理端要求它为 console（requireAdmin 双校验）。
func (s *AccountStore) CreateSession(ctx context.Context, sess *account.Session) error {
	id := sess.ID
	if id == "" {
		id = idgen.New()
		sess.ID = id
	}
	_, err := s.db.Write().ExecContext(ctx, `
INSERT INTO sessions (id, user_id, token_hash, created_at, expires_at, scope)
VALUES (?, ?, ?, ?, ?, ?)`,
		id, sess.UserID.String(), sess.TokenHash, sess.CreatedAt, sess.ExpiresAt,
		string(account.NormalizeScope(sess.Scope)))
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return nil
}

// PrincipalByToken 只认「未注销且未过期」的会话；无匹配返回 (nil, nil)。
func (s *AccountStore) PrincipalByToken(ctx context.Context, tokenHash string, now int64) (*account.Principal, error) {
	var p account.Principal
	var id, role, status, scope string
	var email sql.NullString
	err := s.db.Read().QueryRowContext(ctx, `
SELECT u.id, u.display_name, u.email, u.role, u.status,
       u.github_id IS NOT NULL, u.email IS NOT NULL, u.password_hash IS NOT NULL,
       COALESCE(u.avatar_url, ''), s.scope, COALESCE(u.deletion_scheduled_at, 0)
FROM sessions s JOIN users u ON u.id = s.user_id
WHERE s.token_hash = ? AND s.revoked_at IS NULL AND s.expires_at > ?`,
		tokenHash, now).Scan(&id, &p.DisplayName, &email, &role, &status,
		&p.HasGitHub, &p.HasEmail, &p.HasPassword, &p.AvatarURL, &scope, &p.DeletionScheduledAt)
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
	p.Scope = account.NormalizeScope(model.SessionScope(scope))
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

// ---- 到期凭证 / 会话清理（X-02 §7）-----------------------------------------

// ExpiredAuthRows 是一轮清理在各张表上删除的行数（serve 侧留痕用）。
type ExpiredAuthRows struct {
	Sessions    int64
	MagicLinks  int64
	OAuthStates int64
}

// PurgeExpired 删除「已不可能再被使用」的会话与一次性凭证行。判定只看终态
// 时间、不看内容，cutoff 由调用方按 AUTH_RETENTION_DAYS 算好传入：
//   - sessions：expires_at 早于 cutoff，或 revoked_at 早于 cutoff（退出 / 注销撤销）；
//   - magic_links / oauth_states：expires_at 早于 cutoff（已消费的行同样带
//     expires_at，因此一并覆盖，不需要另看 used_at / consumed_at）。
//
// 此前 TTL 只是逻辑判定（PrincipalByToken 与 Consume* 各自比较 now），行本身并
// 不随之消失，三张表因此只增不删——这一步把「短 TTL」补成真实的保留期。
// cutoff 刻意留一段 grace 而非取 now：ConsumeMagicLinkByCode 要回看已消费的旧行，
// 才能把「链接用过」与「链接不存在」分成 E-04-08 / E-04-09。验证码 TTL 只有
// 15 分钟，7 天窗口内这层区分完全保留；超期后点开的旧链接落到「无效」，用户侧
// 同样是重新申请，语义不再分叉。
func (s *AccountStore) PurgeExpired(ctx context.Context, cutoff int64) (ExpiredAuthRows, error) {
	del := func(query string, args ...any) (int64, error) {
		res, err := s.db.Write().ExecContext(ctx, query, args...)
		if err != nil {
			return 0, err
		}
		return res.RowsAffected()
	}

	var out ExpiredAuthRows
	var err error
	if out.Sessions, err = del(`
DELETE FROM sessions WHERE expires_at < ? OR (revoked_at IS NOT NULL AND revoked_at < ?)`,
		cutoff, cutoff); err != nil {
		return out, fmt.Errorf("purge expired sessions: %w", err)
	}
	if out.MagicLinks, err = del(
		`DELETE FROM magic_links WHERE expires_at < ?`, cutoff); err != nil {
		return out, fmt.Errorf("purge expired magic links: %w", err)
	}
	if out.OAuthStates, err = del(
		`DELETE FROM oauth_states WHERE expires_at < ?`, cutoff); err != nil {
		return out, fmt.Errorf("purge expired oauth states: %w", err)
	}
	return out, nil
}

// ---- 账号注销（F-04 v0.12 / UC-04-18）----

// closedEmailPlaceholder 生成占位邮箱：RFC 2606 保留域不可投递，既满足
// users 的 CHECK (github_id IS NOT NULL OR email IS NOT NULL)，又把真实邮箱
// 从唯一约束里释放出来（用户日后可用原邮箱重新建号）。user id 已唯一，
// 小写化后与登录邮箱的「小写归一」口径一致。
func closedEmailPlaceholder(userID string) string {
	return "closed-" + strings.ToLower(userID) + "@example.invalid"
}

// closedDisplayName 是注销后的统一昵称；不再承载任何身份信息。
const closedDisplayName = "已注销用户"

// deleteAccountData 是 DeleteAccountData 的 SQL 序列（同事务执行）。
// 顺序刻意把 users 匿名化放在最后：任何一步失败整体回滚，账号不会停在
// 「身份已清、会话还在」的中间态。
//
// 与 deploy/production/close-account.py 是同一份口径的两个入口（用户自助 /
// 运维代删），改任何一边都要同步另一边与 F-04 v0.12 §6.2。
func (s *AccountStore) DeleteAccountData(ctx context.Context, userID model.UserID, email string, now int64) error {
	tx, err := s.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("delete account: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	uid := userID.String()

	// 前置校验：账号必须存在且 active（重复注销 / 已被运维处理 → ErrBindForbidden，
	// 由入口层映射 401；此时调用方连有效会话都没有）。
	var role, status string
	err = tx.QueryRowContext(ctx,
		`SELECT role, status FROM users WHERE id = ?`, uid).Scan(&role, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return account.ErrBindForbidden
	}
	if err != nil {
		return fmt.Errorf("delete account: load user: %w", err)
	}
	if status != string(model.AccountActive) {
		return account.ErrBindForbidden
	}

	// 最后一个 active 管理员保护（E-04-26）：防止把后台自我锁死。
	if role == string(model.RoleAdmin) {
		var admins int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM users WHERE role = 'admin' AND status = 'active'`).Scan(&admins); err != nil {
			return fmt.Errorf("delete account: count admins: %w", err)
		}
		if admins <= 1 {
			return account.ErrLastAdmin
		}
	}

	// 1) 全部会话（含当前与 console），删除后 Me / issueSession 双双失效。
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM sessions WHERE user_id = ?`, uid); err != nil {
		return fmt.Errorf("delete account: sessions: %w", err)
	}

	// 2) 该邮箱未消费的一次性凭证（magic_links 无外键但存邮箱明文）。
	if email != "" {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM magic_links WHERE lower(email) = lower(?)`, email); err != nil {
			return fmt.Errorf("delete account: magic links: %w", err)
		}
	}

	// 3) 站内通知。
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM notifications WHERE user_id = ?`, uid); err != nil {
		return fmt.Errorf("delete account: notifications: %w", err)
	}

	// 4) 发信队列：recipient 是 "user:<id>" 或 "email:<小写邮箱>"（X-02）。
	recipients := []string{"user:" + uid}
	if email != "" {
		recipients = append(recipients, "email:"+strings.ToLower(strings.TrimSpace(email)))
	}
	placeholders := strings.Repeat("?, ", len(recipients))
	placeholders = strings.TrimSuffix(placeholders, ", ")
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM notification_outbox WHERE recipient IN (`+placeholders+`)`,
		anySlice(recipients)...); err != nil {
		return fmt.Errorf("delete account: outbox: %w", err)
	}

	// 5) 名下博客归档（archived_at = now）：旧文章保留可访问，但不再抓取更新，
	//    也不进入信息流与搜索。同时撤销认领，断开归属关系。
	//    博客与文章本身保留——本站只提供文章入口，内容不属于用户私产。
	if _, err := tx.ExecContext(ctx, `
UPDATE blogs SET archived_at = ?
WHERE id IN (SELECT blog_id FROM claims WHERE user_id = ? AND status = 'claimed')
  AND archived_at IS NULL`, now, uid); err != nil {
		return fmt.Errorf("delete account: archive blogs: %w", err)
	}

	// 6) 未终态认领置 revoked 并覆盖 challenge 明文（NOT NULL UNIQUE，用
	//    'closed-'||id 占位）；部分唯一索引随之释放，名下博客回到「未认领」。
	if _, err := tx.ExecContext(ctx, `
UPDATE claims SET status = 'revoked', revoked_at = ?, challenge = 'closed-' || id,
       consecutive_misses = 0
WHERE user_id = ? AND status IN ('pending', 'claimed', 'manual_review')`,
		now, uid); err != nil {
		return fmt.Errorf("delete account: claims: %w", err)
	}

	// 7) 只清提交表单里的联系方式（隐私口径），审核记录本身保留。
	if _, err := tx.ExecContext(ctx,
		`UPDATE submissions SET contact = NULL WHERE user_id = ? AND contact IS NOT NULL`,
		uid); err != nil {
		return fmt.Errorf("delete account: submissions: %w", err)
	}

	// 8) 匿名化 users 行：身份字段全清、role 降级、占位邮箱。
	res, err := tx.ExecContext(ctx, `
UPDATE users SET github_id = NULL, email = ?, display_name = ?,
       password_hash = NULL, avatar_url = NULL, role = 'blogger',
       status = 'disabled', last_login_at = NULL
WHERE id = ? AND status = 'active'`,
		closedEmailPlaceholder(uid), closedDisplayName, uid)
	if err != nil {
		return fmt.Errorf("delete account: anonymize user: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return account.ErrBindForbidden
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("delete account: commit: %w", err)
	}
	return nil
}

// ---- F-04 v0.13 注销冷静期 ----

// ScheduleAccountDeletion 把 deletion_scheduled_at 设为指定时间戳。
// 账号仍保持 active，冷静期内可正常使用；到期由后台循环执行真正注销。
// 最后一个 active 管理员不允许调度注销（E-04-26），防止后台自我锁死。
func (s *AccountStore) ScheduleAccountDeletion(ctx context.Context, userID model.UserID, scheduledAt int64) error {
	tx, err := s.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("schedule account deletion: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	uid := userID.String()
	var role, status string
	if err := tx.QueryRowContext(ctx,
		`SELECT role, status FROM users WHERE id = ?`, uid).Scan(&role, &status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return account.ErrBindForbidden
		}
		return fmt.Errorf("schedule account deletion: load user: %w", err)
	}
	if status != string(model.AccountActive) {
		return account.ErrBindForbidden
	}
	if role == string(model.RoleAdmin) {
		var admins int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM users WHERE role = 'admin' AND status = 'active'`).Scan(&admins); err != nil {
			return fmt.Errorf("schedule account deletion: count admins: %w", err)
		}
		if admins <= 1 {
			return account.ErrLastAdmin
		}
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE users SET deletion_scheduled_at = ? WHERE id = ?`, scheduledAt, uid); err != nil {
		return fmt.Errorf("schedule account deletion: update: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("schedule account deletion: commit: %w", err)
	}
	return nil
}

// CancelAccountDeletion 把 deletion_scheduled_at 置 NULL，取消待执行注销。
func (s *AccountStore) CancelAccountDeletion(ctx context.Context, userID model.UserID) error {
	res, err := s.db.Write().ExecContext(ctx,
		`UPDATE users SET deletion_scheduled_at = NULL WHERE id = ? AND status = 'active'`,
		userID.String())
	if err != nil {
		return fmt.Errorf("cancel account deletion: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return account.ErrBindForbidden
	}
	return nil
}

// ListScheduledDeletionsDue 返回所有 deletion_scheduled_at <= now 且
// status='active' 的账号（含 id 与 email），供后台循环逐个执行真正注销。
func (s *AccountStore) ListScheduledDeletionsDue(ctx context.Context, now int64) ([]*account.User, error) {
	rows, err := s.db.Read().QueryContext(ctx,
		`SELECT id, COALESCE(email, '') FROM users WHERE deletion_scheduled_at IS NOT NULL AND deletion_scheduled_at <= ? AND status = 'active'`,
		now)
	if err != nil {
		return nil, fmt.Errorf("list scheduled deletions: %w", err)
	}
	defer rows.Close()

	var users []*account.User
	for rows.Next() {
		var id, email string
		if err := rows.Scan(&id, &email); err != nil {
			return nil, fmt.Errorf("list scheduled deletions: scan: %w", err)
		}
		users = append(users, &account.User{ID: model.UserID(id), Email: email})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list scheduled deletions: rows: %w", err)
	}
	return users, nil
}

// anySlice 把 []string 摊平成 []any（ExecContext 变参用）。
func anySlice(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

// ---- 邮件通道收件人解析（F-11 / Q-09）----

// EmailOf 按 user id 返回绑定邮箱；用户不存在或未绑定邮箱（纯 GitHub
// 账号，users.CHECK 只要求两种身份至少其一）时 found=false，由邮件通道
// 决定降级（站内提示仍可见，F-11 E-11-01）。结构性满足
// mail.EmailResolver，供 serve 组合根注入 SmtpNotifier。
func (s *AccountStore) EmailOf(ctx context.Context, userID string) (string, bool, error) {
	var email sql.NullString
	err := s.db.Read().QueryRowContext(ctx,
		`SELECT email FROM users WHERE id = ?`, userID).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("email of user: %w", err)
	}
	if !email.Valid || email.String == "" {
		return "", false, nil
	}
	return email.String, true, nil
}
