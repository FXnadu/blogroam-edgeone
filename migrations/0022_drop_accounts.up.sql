-- 0022_drop_accounts.up.sql · 去掉账号体系，邮箱即身份（v0.3）
--
-- 不可逆：账号数据（users / sessions / oauth_states / notifications /
-- user_blog_states）在本迁移中被物理删除。执行前确认开发库 claims = 0、
-- submissions = 0（2026-12-20 实测），否则纯 GitHub 账号（email 为 NULL）的
-- 归属记录无法回填 owner_email，会被丢弃。
--
-- 顺序要求（foreign_keys=1 已开启）：
--   1) 先重建 claims / submissions 去掉 users 外键；
--   2) 再按子表 → users 的顺序 DROP，避免 FK 约束报错。
-- 迁移器已把本脚本包在单个事务内，任一步失败整体回滚。
--
-- 与 0020 / 0021 一致：kind 的 CHECK 枚举要加值，SQLite 无法 ALTER 约束，
-- 走「建新表 → 拷数据 → 换名」。

-- 1) claims：user_id → owner_email（状态机 / challenge / 唯一索引全部保留）
CREATE TABLE claims_new (
    id                 TEXT PRIMARY KEY,
    blog_id            TEXT NOT NULL REFERENCES blogs (id),
    owner_email        TEXT NOT NULL,          -- 小写归一；归属的唯一身份凭据
    method             TEXT NOT NULL
                       CHECK (method IN ('rss_challenge', 'meta_tag')),
    challenge          TEXT NOT NULL UNIQUE,   -- C-10 口径不变
    status             TEXT NOT NULL
                       CHECK (status IN ('pending', 'claimed', 'manual_review', 'revoked', 'rejected')),
    verified_at        INTEGER,
    revoked_at         INTEGER,
    last_checked_at    INTEGER,
    consecutive_misses INTEGER NOT NULL DEFAULT 0,
    created_at         INTEGER NOT NULL
);

INSERT INTO claims_new (
    id, blog_id, owner_email, method, challenge, status, verified_at,
    revoked_at, last_checked_at, consecutive_misses, created_at
)
SELECT c.id, c.blog_id, lower(u.email), c.method, c.challenge, c.status, c.verified_at,
       c.revoked_at, c.last_checked_at, c.consecutive_misses, c.created_at
FROM claims c JOIN users u ON u.id = c.user_id
WHERE u.email IS NOT NULL;

DROP TABLE claims;
ALTER TABLE claims_new RENAME TO claims;

CREATE UNIQUE INDEX idx_claims_blog_claimed ON claims (blog_id) WHERE status = 'claimed';
CREATE INDEX idx_claims_owner_email ON claims (owner_email, created_at DESC, id DESC);

-- 2) submissions：user_id → owner_email（保留 0018 的归属验证三列与新枚举）
CREATE TABLE submissions_new (
    id                    TEXT PRIMARY KEY,
    owner_email           TEXT NOT NULL,
    blog_name             TEXT NOT NULL,
    site_url              TEXT NOT NULL,
    feed_url              TEXT NOT NULL,
    author_name           TEXT,
    description           TEXT,
    contact               TEXT,                 -- 自由文本联系方式，保留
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

INSERT INTO submissions_new (
    id, owner_email, blog_name, site_url, feed_url, author_name, description, contact,
    status, auto_check_result, reject_reason, reviewed_by, reviewed_at, created_at,
    blog_tags, icon_url, challenge_method, challenge, ownership_verified_at
)
SELECT s.id, lower(u.email), s.blog_name, s.site_url, s.feed_url, s.author_name, s.description, s.contact,
       s.status, s.auto_check_result, s.reject_reason, s.reviewed_by, s.reviewed_at, s.created_at,
       s.blog_tags, s.icon_url, s.challenge_method, s.challenge, s.ownership_verified_at
FROM submissions s JOIN users u ON u.id = s.user_id
WHERE u.email IS NOT NULL;

DROP TABLE submissions;
ALTER TABLE submissions_new RENAME TO submissions;

CREATE UNIQUE INDEX idx_submissions_feed_url
    ON submissions (feed_url)
    WHERE status IN ('draft', 'pending_ownership', 'pending_review');
CREATE UNIQUE INDEX idx_submissions_challenge
    ON submissions (challenge) WHERE challenge IS NOT NULL;
CREATE INDEX idx_submissions_owner_time ON submissions (owner_email, created_at DESC, id DESC);

-- 3) 一次性邮箱令牌（取代 magic_links）
--    purpose = verify_email：入驻 / 认领发起时验证邮箱
--             edit_blog   ：已认领博主改 feed / 资料（blog_id 必填，单链接只能改一个博客）
--             admin       ：管理员进后台（仅 ADMIN_EMAILS 白名单内的邮箱可申请）
CREATE TABLE email_tokens (
    id          TEXT PRIMARY KEY,
    token_hash  TEXT NOT NULL UNIQUE,          -- 只存哈希，不存明文
    email       TEXT NOT NULL,                 -- 小写归一
    purpose     TEXT NOT NULL
                CHECK (purpose IN ('verify_email', 'edit_blog', 'admin')),
    blog_id     TEXT REFERENCES blogs (id),
    redirect_to TEXT NOT NULL DEFAULT '/',
    created_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL,
    used_at     INTEGER                        -- 条件更新实现用后即焚
);
CREATE INDEX idx_email_tokens_email ON email_tokens (email, purpose);
CREATE INDEX idx_email_tokens_expires ON email_tokens (expires_at);

-- 4) notification_outbox：kind 枚举补 email_verify / edit_link
CREATE TABLE notification_outbox_new (
    id            TEXT PRIMARY KEY,
    kind          TEXT NOT NULL
                  CHECK (kind IN ('magic_link', 'claim_result', 'submission_result',
                                  'source_unhealthy', 'source_recovered', 'bug_report',
                                  'email_apply', 'email_verify', 'edit_link')),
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

-- 5) 按 子表 → users 的顺序删除账号体系
DROP TABLE IF EXISTS user_blog_states;
DROP TABLE IF EXISTS notifications;
DROP TABLE IF EXISTS sessions;
DROP TABLE IF EXISTS oauth_states;
DROP TABLE IF EXISTS magic_links;
DROP TABLE IF EXISTS users;
