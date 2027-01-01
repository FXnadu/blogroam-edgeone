-- 0022_drop_accounts.down.sql · 撤销 0022（结构可回滚，数据不可回滚）
--
-- ⚠️ 不可逆：users / sessions / oauth_states / notifications / user_blog_states
-- 的账号数据已随 up 物理删除，down 只能重建空表结构，无法恢复数据。
-- 生产环境如需真正回滚，请停服 → 从 0022 之前的备份恢复（VACUUM INTO 快照）。
--
-- 本 down 存在的意义：迁移器要求 down 可执行（见 migrate.go runMigration），
-- 保证本地开发可通过 migrate down/up 重来。执行后 claims / submissions 的
-- owner_email 会被丢弃（重建为 user_id 空表），PoC 数据需重新 seed。

-- 1) claims：owner_email → user_id（重建为空表，无法回填）
DROP TABLE claims;
CREATE TABLE claims (
    id                 TEXT PRIMARY KEY,
    blog_id            TEXT NOT NULL REFERENCES blogs (id),
    user_id            TEXT NOT NULL REFERENCES users (id),
    method             TEXT NOT NULL
                       CHECK (method IN ('rss_challenge', 'meta_tag')),
    challenge          TEXT NOT NULL UNIQUE,
    status             TEXT NOT NULL
                       CHECK (status IN ('pending', 'claimed', 'manual_review', 'revoked', 'rejected')),
    verified_at        INTEGER,
    revoked_at         INTEGER,
    last_checked_at    INTEGER,
    consecutive_misses INTEGER NOT NULL DEFAULT 0,
    created_at         INTEGER NOT NULL
);
CREATE UNIQUE INDEX idx_claims_blog_claimed ON claims (blog_id) WHERE status = 'claimed';

-- 2) submissions：owner_email → user_id（重建为空表）
DROP TABLE submissions;
CREATE TABLE submissions (
    id                    TEXT PRIMARY KEY,
    user_id               TEXT NOT NULL REFERENCES users (id),
    blog_name             TEXT NOT NULL,
    site_url              TEXT NOT NULL,
    feed_url              TEXT NOT NULL,
    author_name           TEXT,
    description           TEXT,
    contact               TEXT,
    status                TEXT NOT NULL
                          CHECK (status IN ('draft', 'pending_ownership', 'pending_review', 'approved', 'rejected')),
    auto_check_result     TEXT,
    reject_reason         TEXT,
    reviewed_by           TEXT,
    reviewed_at           INTEGER,
    created_at            INTEGER NOT NULL,
    blog_tags             TEXT NOT NULL DEFAULT '',
    icon_url              TEXT,
    challenge_method      TEXT CHECK (challenge_method IN ('rss_challenge', 'meta_tag')),
    challenge             TEXT,
    ownership_verified_at INTEGER
);
CREATE UNIQUE INDEX idx_submissions_feed_url
    ON submissions (feed_url)
    WHERE status IN ('draft', 'pending_ownership', 'pending_review');
CREATE UNIQUE INDEX idx_submissions_challenge
    ON submissions (challenge) WHERE challenge IS NOT NULL;

-- 3) 删除 email_tokens
DROP TABLE email_tokens;

-- 4) notification_outbox：kind 枚举回退到 email_apply（删掉新增 kind 的行）
DELETE FROM notification_outbox WHERE kind IN ('email_verify', 'edit_link');

CREATE TABLE notification_outbox_new (
    id            TEXT PRIMARY KEY,
    kind          TEXT NOT NULL
                  CHECK (kind IN ('magic_link', 'claim_result', 'submission_result',
                                  'source_unhealthy', 'source_recovered', 'bug_report',
                                  'email_apply')),
    ref_id        TEXT,
    recipient     TEXT NOT NULL,
    payload       TEXT NOT NULL,
    channel       TEXT NOT NULL CHECK (channel IN ('inbox', 'email', 'both')),
    status        TEXT NOT NULL CHECK (status IN ('pending', 'retry', 'sent', 'failed')),
    attempts      INTEGER NOT NULL DEFAULT 0,
    next_retry_at INTEGER,
    last_error    TEXT,
    sent_at       INTEGER,
    created_at    INTEGER NOT NULL
);
INSERT INTO notification_outbox_new (
    id, kind, ref_id, recipient, payload, channel, status, attempts,
    next_retry_at, last_error, sent_at, created_at
)
SELECT id, kind, ref_id, recipient, payload, channel, status, attempts,
       next_retry_at, last_error, sent_at, created_at
FROM notification_outbox;
DROP TABLE notification_outbox;
ALTER TABLE notification_outbox_new RENAME TO notification_outbox;
CREATE UNIQUE INDEX idx_outbox_idempotency
    ON notification_outbox (kind, COALESCE (ref_id, ''), recipient);
CREATE INDEX idx_outbox_status_retry ON notification_outbox (status, next_retry_at);

-- 5) 重建账号体系空表（按 users → 子表 顺序，满足 FK）
--    列定义精确还原 0001 基线 + 0007/0008/0011/0013 加列后的 0021 状态。
CREATE TABLE users (
    id                    TEXT PRIMARY KEY,
    github_id             TEXT UNIQUE,
    email                 TEXT UNIQUE,
    display_name          TEXT NOT NULL,
    role                  TEXT NOT NULL DEFAULT 'blogger'
                          CHECK (role IN ('blogger', 'admin')),
    status                TEXT NOT NULL DEFAULT 'active'
                          CHECK (status IN ('active', 'disabled')),
    created_at            INTEGER NOT NULL,
    last_login_at         INTEGER,
    password_hash         TEXT,
    avatar_url            TEXT,
    deletion_scheduled_at INTEGER,
    CHECK (github_id IS NOT NULL OR email IS NOT NULL)
);
CREATE TABLE sessions (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users (id),
    token_hash TEXT NOT NULL UNIQUE,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    revoked_at INTEGER,
    ua_hash    TEXT,
    ip_hash    TEXT,
    scope      TEXT NOT NULL DEFAULT 'reader' CHECK (scope IN ('reader', 'console'))
);
CREATE TABLE oauth_states (
    id            TEXT PRIMARY KEY,
    state_hash    TEXT NOT NULL UNIQUE,
    pkce_verifier TEXT NOT NULL,
    redirect_to   TEXT NOT NULL,
    created_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    consumed_at   INTEGER,
    scope         TEXT NOT NULL DEFAULT 'reader'
);
CREATE TABLE magic_links (
    id          TEXT PRIMARY KEY,
    token_hash  TEXT NOT NULL UNIQUE,
    email       TEXT NOT NULL,
    redirect_to TEXT NOT NULL,
    created_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL,
    used_at     INTEGER,
    scope       TEXT NOT NULL DEFAULT 'reader'
);
CREATE TABLE notifications (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users (id),
    kind       TEXT NOT NULL,
    ref_id     TEXT,
    payload    TEXT NOT NULL,
    read_at    INTEGER,
    created_at INTEGER NOT NULL
);
CREATE TABLE user_blog_states (
    user_id          TEXT NOT NULL REFERENCES users (id),
    blog_id          TEXT NOT NULL REFERENCES blogs (id),
    state            TEXT NOT NULL CHECK (state IN ('following', 'blocked')),
    created_at       INTEGER NOT NULL,
    state_changed_at INTEGER NOT NULL,
    PRIMARY KEY (user_id, blog_id)
);

-- 账号表索引（还原 0001 / 0006 / 0017）
CREATE INDEX idx_sessions_expires_at ON sessions (expires_at);
CREATE INDEX idx_magic_links_email_time ON magic_links (email, created_at DESC);
CREATE INDEX idx_notifications_user_time ON notifications (user_id, created_at DESC, id DESC);
CREATE INDEX idx_user_blog_states_user_state_time
    ON user_blog_states (user_id, state, state_changed_at DESC, blog_id DESC);
CREATE INDEX idx_user_blog_states_blog_state
    ON user_blog_states (blog_id, state);
