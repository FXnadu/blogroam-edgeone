-- F-04 v0.6 密码登录（2026-11-15 用户裁决）：users 增加密码哈希列。
-- 密码不是账号身份（唯一性仍由 github_id / email 承担，CHECK 不变），
-- 只是已有账号的一种附加登录凭证；NULL = 该账号未设置密码。
-- 哈希为 bcrypt（golang.org/x/crypto/bcrypt，cost 取默认值）。
ALTER TABLE users ADD COLUMN password_hash TEXT;
