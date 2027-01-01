package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"blogroam/core/model"
	"blogroam/core/port"
)

// TokenStore 落 email_tokens 表（迁移 0022），结构性满足 port.EmailTokenStore。
//
// 安全口径（X-04 S-02 / S-11）：
//   - 只写 token_hash（SHA-256），明文只在邮件链接里出现一次；
//   - Consume 用条件更新 WHERE used_at IS NULL 实现原子用后即焚，防并发重放；
//   - 用途不匹配按「不存在」同等对待，不泄露令牌是否存在。
type TokenStore struct {
	db *DB
}

var _ port.EmailTokenStore = (*TokenStore)(nil)

// NewTokenStore 构造（组合根装配；与 Repository 共用同一 DB）。
func NewTokenStore(db *DB) *TokenStore { return &TokenStore{db: db} }

// Issue 写入一枚新令牌（哈希、TTL、用途、可选 blog_id）。
func (s *TokenStore) Issue(ctx context.Context, t *model.EmailToken) error {
	if t == nil || t.TokenHash == "" || t.Email == "" {
		return fmt.Errorf("tokens: issue 参数不完整")
	}
	var blogID any
	if t.BlogID != "" {
		blogID = t.BlogID
	}
	_, err := s.db.Write().ExecContext(ctx, `
INSERT INTO email_tokens (id, token_hash, email, purpose, blog_id, redirect_to, created_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.TokenHash, t.Email, string(t.Purpose), blogID, t.RedirectTo, t.CreatedAt, t.ExpiresAt)
	if err != nil {
		return fmt.Errorf("tokens: insert: %w", err)
	}
	return nil
}

// Consume 原子校验并烧掉令牌。purpose 不匹配返回 ErrTokenPurposeMismatch，
// 不存在 / 已用 / 已过期一律返回 ErrTokenNotFound（统一对外口径）。
func (s *TokenStore) Consume(ctx context.Context, tokenHash string, purpose model.TokenPurpose, now int64) (*model.EmailToken, error) {
	var t model.EmailToken
	var blogID sql.NullString
	err := s.db.Read().QueryRowContext(ctx, `
SELECT id, token_hash, email, purpose, blog_id, redirect_to, created_at, expires_at
FROM email_tokens WHERE token_hash = ?`, tokenHash).Scan(
		&t.ID, &t.TokenHash, &t.Email, &t.Purpose, &blogID, &t.RedirectTo, &t.CreatedAt, &t.ExpiresAt)
	if err == sql.ErrNoRows {
		return nil, port.ErrTokenNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("tokens: select: %w", err)
	}
	t.BlogID = blogID.String
	if purpose != "" && t.Purpose != purpose {
		return nil, port.ErrTokenPurposeMismatch
	}
	if purpose == "" {
		purpose = t.Purpose
	}
	if t.ExpiresAt <= now {
		return nil, port.ErrTokenNotFound
	}
	// 唯一真正消耗令牌的地方：条件更新保证并发下只有一个请求拿到身份。
	res, err := s.db.Write().ExecContext(ctx, `
UPDATE email_tokens SET used_at = ?
WHERE token_hash = ? AND purpose = ? AND used_at IS NULL AND expires_at > ?`,
		now, tokenHash, string(purpose), now)
	if err != nil {
		return nil, fmt.Errorf("tokens: burn: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("tokens: burn rows: %w", err)
	}
	if n != 1 {
		return nil, port.ErrTokenNotFound
	}
	return &t, nil
}

// PurgeExpired 删除过期或已使用的令牌，供后台清理循环调用。
func (s *TokenStore) PurgeExpired(ctx context.Context, now int64) (int64, error) {
	res, err := s.db.Write().ExecContext(ctx,
		`DELETE FROM email_tokens WHERE expires_at <= ? OR used_at IS NOT NULL`, now)
	if err != nil {
		return 0, fmt.Errorf("tokens: purge: %w", err)
	}
	return res.RowsAffected()
}
