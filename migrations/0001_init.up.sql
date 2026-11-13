-- 0001_init.up.sql · 初始 schema（T-0.3 冻结基线）
-- 依据：docs/横切/X-02-数据模型与迁移.md v1.0（§1.1 列清单 / §2 约束 / §3 索引）
-- 口径：TEXT 存 UTF-8；时间列一律 INTEGER unix 秒（UTC，X-02 §1.2）；JSON 以 TEXT 落库。
-- PRAGMA（WAL / busy_timeout / foreign_keys）是 per-connection 设置，由运行期连接层负责
-- （选型 v0.2 第 3 节 / X-02 §4），不在迁移脚本里设置。
-- 本脚本不含种子数据（种子数据属 T-1.5）。

CREATE TABLE users (
    id            TEXT PRIMARY KEY,
    github_id     TEXT UNIQUE,
    email         TEXT UNIQUE,              -- 小写归一
    display_name  TEXT NOT NULL,
    role          TEXT NOT NULL DEFAULT 'blogger'
                  CHECK (role IN ('blogger', 'admin')),
    status        TEXT NOT NULL DEFAULT 'active'
                  CHECK (status IN ('active', 'disabled')),
    created_at    INTEGER NOT NULL,
    last_login_at INTEGER,
    -- C-01：至少有一种登录身份；v1 不做两种登录方式的账号合并
    CHECK (github_id IS NOT NULL OR email IS NOT NULL)
);

CREATE TABLE sessions (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users (id),
    token_hash TEXT NOT NULL UNIQUE,       -- C-03
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    revoked_at INTEGER,
    ua_hash    TEXT,
    ip_hash    TEXT
);
CREATE INDEX idx_sessions_expires_at ON sessions (expires_at);

CREATE TABLE magic_links (
    id          TEXT PRIMARY KEY,
    token_hash  TEXT NOT NULL UNIQUE,      -- C-04
    email       TEXT NOT NULL,
    redirect_to TEXT NOT NULL,
    created_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL,
    used_at     INTEGER                    -- 条件更新实现用后即焚
);

CREATE TABLE oauth_states (
    id            TEXT PRIMARY KEY,
    state_hash    TEXT NOT NULL UNIQUE,    -- C-04
    pkce_verifier TEXT NOT NULL,           -- 需回放给 GitHub：短 TTL、一次性、不哈希、不写日志（X-04 S-02）
    redirect_to   TEXT NOT NULL,
    created_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    consumed_at   INTEGER
);

CREATE TABLE blogs (
    id                   TEXT PRIMARY KEY,
    name                 TEXT NOT NULL,
    site_url             TEXT NOT NULL,
    feed_url             TEXT NOT NULL UNIQUE,  -- C-05：规范化值
    pending_feed_url     TEXT,
    status               TEXT NOT NULL DEFAULT 'normal'
                         CHECK (status IN ('normal', 'abnormal', 'offline')),
    description          TEXT,
    consecutive_failures INTEGER NOT NULL DEFAULT 0,
    last_success_at      INTEGER,
    last_checked_at      INTEGER,
    last_failure_reason  TEXT,             -- 枚举：404 / timeout / parse_error / dns_error（F-07）
    discovered_from      TEXT,             -- homepage_link / common_path
    created_at           INTEGER NOT NULL
);
CREATE INDEX idx_blogs_status ON blogs (status);

CREATE TABLE articles (
    id              TEXT PRIMARY KEY,
    blog_id         TEXT NOT NULL REFERENCES blogs (id),  -- C-07
    guid            TEXT,
    url             TEXT NOT NULL,          -- 源原样值，展示用，不追加追踪参数
    normalized_url  TEXT NOT NULL,          -- 去重键（C-06）
    title           TEXT NOT NULL,
    author          TEXT,
    published_at    INTEGER NOT NULL,       -- 兜底后必有值（C-07 / F-10）
    summary         TEXT,                   -- 纯文本截断，字数上限见总纲 F-1.2（配置键 SUMMARY_MAX_CHARS）
    first_seen_at   INTEGER NOT NULL
);
-- C-06：GUID 优先（非空时唯一）
CREATE UNIQUE INDEX idx_articles_guid ON articles (guid) WHERE guid IS NOT NULL;
-- C-06：规范化 URL 回退唯一
CREATE UNIQUE INDEX idx_articles_normalized_url ON articles (normalized_url);
-- 复合 cursor 与信息流（F-01）
CREATE INDEX idx_articles_feed_cursor ON articles (published_at DESC, id);
-- 博客文章列表（F-03）
CREATE INDEX idx_articles_blog_time ON articles (blog_id, published_at DESC);
-- 仅辅助；前导通配符 LIKE '%q%' 用不上 B-tree 索引（选型 2.7），不作为性能依据
CREATE INDEX idx_articles_title ON articles (title);

CREATE TABLE tags (
    tag TEXT PRIMARY KEY                    -- 原样、不归一（F-2.5）
);

CREATE TABLE article_tags (
    article_id TEXT NOT NULL REFERENCES articles (id),
    tag        TEXT NOT NULL REFERENCES tags (tag),
    UNIQUE (article_id, tag)                -- C-08
);
CREATE INDEX idx_article_tags_tag ON article_tags (tag, article_id);

CREATE TABLE claims (
    id                 TEXT PRIMARY KEY,
    blog_id            TEXT NOT NULL REFERENCES blogs (id),
    user_id            TEXT NOT NULL REFERENCES users (id),
    method             TEXT NOT NULL
                       CHECK (method IN ('rss_challenge', 'meta_tag')),
    challenge          TEXT NOT NULL UNIQUE,  -- C-10：明文、一次性、仅本人可见（X-04 S-02 例外）
    status             TEXT NOT NULL
                       CHECK (status IN ('pending', 'claimed', 'manual_review', 'revoked', 'rejected')),
    verified_at        INTEGER,
    revoked_at         INTEGER,
    last_checked_at    INTEGER,
    consecutive_misses INTEGER NOT NULL DEFAULT 0,
    created_at         INTEGER NOT NULL
);
-- C-09：同一博客仅一个认领人（F-4.4，部分唯一索引，迁移里显式创建）
CREATE UNIQUE INDEX idx_claims_blog_claimed ON claims (blog_id) WHERE status = 'claimed';

CREATE TABLE submissions (
    id                TEXT PRIMARY KEY,
    user_id           TEXT NOT NULL REFERENCES users (id),
    blog_name         TEXT NOT NULL,
    site_url          TEXT NOT NULL,
    feed_url          TEXT NOT NULL,        -- 规范化值
    author_name       TEXT,
    description       TEXT,
    contact           TEXT,
    status            TEXT NOT NULL
                      CHECK (status IN ('draft', 'pending_review', 'approved', 'rejected')),
    auto_check_result TEXT,                 -- JSON
    reject_reason     TEXT,
    reviewed_by       TEXT,
    reviewed_at       INTEGER,
    created_at        INTEGER NOT NULL
);
-- C-11：防重复提交（部分索引）
CREATE UNIQUE INDEX idx_submissions_feed_url
    ON submissions (feed_url)
    WHERE status IN ('draft', 'pending_review');

CREATE TABLE crawl_runs (
    id             TEXT PRIMARY KEY,
    started_at     INTEGER NOT NULL,
    finished_at    INTEGER,
    status         TEXT NOT NULL
                   CHECK (status IN ('running', 'completed', 'deadline_exceeded', 'failed')),
    sources_due    INTEGER NOT NULL DEFAULT 0,
    sources_ok     INTEGER NOT NULL DEFAULT 0,
    sources_failed INTEGER NOT NULL DEFAULT 0,
    skipped_304    INTEGER NOT NULL DEFAULT 0,
    backlog        TEXT,                    -- JSON
    peak_mem_mb    INTEGER,
    error_summary  TEXT
);
CREATE INDEX idx_crawl_runs_status_started ON crawl_runs (status, started_at);

CREATE TABLE notification_outbox (
    id            TEXT PRIMARY KEY,
    kind          TEXT NOT NULL
                  CHECK (kind IN ('magic_link', 'claim_result', 'submission_result',
                                  'source_unhealthy', 'source_recovered')),
    ref_id        TEXT,
    recipient     TEXT NOT NULL,            -- user:<id> 或 email:<小写地址>，幂等键组成
    payload       TEXT NOT NULL,            -- JSON，不含正文与 token 明文
    channel       TEXT NOT NULL CHECK (channel IN ('inbox', 'email', 'both')),
    status        TEXT NOT NULL CHECK (status IN ('pending', 'retry', 'sent', 'failed')),
    attempts      INTEGER NOT NULL DEFAULT 0,
    next_retry_at INTEGER,
    last_error    TEXT,
    sent_at       INTEGER,
    created_at    INTEGER NOT NULL
);
-- C-13：通知幂等；ref_id 为 NULL 时视同空串（SQLite UNIQUE 视 NULL 互不相等，故用 COALESCE）
CREATE UNIQUE INDEX idx_outbox_idempotency
    ON notification_outbox (kind, COALESCE (ref_id, ''), recipient);
-- F-11 worker 扫描
CREATE INDEX idx_outbox_status_retry ON notification_outbox (status, next_retry_at);

CREATE TABLE notifications (
    id         TEXT PRIMARY KEY,
    user_id    TEXT NOT NULL REFERENCES users (id),
    kind       TEXT NOT NULL,
    ref_id     TEXT,
    payload    TEXT NOT NULL,               -- JSON
    read_at    INTEGER,
    created_at INTEGER NOT NULL
);
