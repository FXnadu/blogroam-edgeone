-- 0018_submission_ownership.up.sql · 入驻补上域名归属验证（F-06 v0.5 / X-02 C-19）
--
-- 为什么要重建表而不是 ADD COLUMN：status 的 CHECK 枚举要新增 'pending_ownership'，
-- SQLite 无法 ALTER 约束，只能按「建新表 → 拷数据 → 换名」的标准流程。
-- submissions 不被任何表外键引用（只有它引用 users），事务内 DROP 不会触发 FK 连锁。
--
-- 存量口径：v1 未上线，本迁移只服务开发库。仍把已入队但未验归属的
-- 'pending_review' 一律退回 'pending_ownership'，避免旧数据绕过新守卫直接进人工队列；
-- 'approved' 不回退（博客与 claims 已落库，无法追溯补验），其归属由 F-05 认领复查兜底。

CREATE TABLE submissions_new (
    id                    TEXT PRIMARY KEY,
    user_id               TEXT NOT NULL REFERENCES users (id),
    blog_name             TEXT NOT NULL,
    site_url              TEXT NOT NULL,
    feed_url              TEXT NOT NULL,        -- 规范化值
    author_name           TEXT,
    description           TEXT,
    contact               TEXT,
    status                TEXT NOT NULL
                          CHECK (status IN ('draft', 'pending_ownership', 'pending_review', 'approved', 'rejected')),
    auto_check_result     TEXT,                 -- JSON
    reject_reason         TEXT,
    reviewed_by           TEXT,
    reviewed_at           INTEGER,
    created_at            INTEGER NOT NULL,
    blog_tags             TEXT NOT NULL DEFAULT '',
    icon_url              TEXT,
    -- C-19：归属验证三列（F-06 §5 / §7）。challenge 明文、一次性、仅本人可见，
    -- 沿用 X-04 S-02 对 claims.challenge 的同一例外口径。
    challenge_method      TEXT CHECK (challenge_method IN ('rss_challenge', 'meta_tag')),
    challenge             TEXT,
    ownership_verified_at INTEGER
);

INSERT INTO submissions_new (
    id, user_id, blog_name, site_url, feed_url, author_name, description, contact,
    status, auto_check_result, reject_reason, reviewed_by, reviewed_at, created_at,
    blog_tags, icon_url, challenge_method, challenge, ownership_verified_at
)
SELECT
    id, user_id, blog_name, site_url, feed_url, author_name, description, contact,
    CASE WHEN status = 'pending_review' THEN 'pending_ownership' ELSE status END,
    auto_check_result, reject_reason, reviewed_by, reviewed_at, created_at,
    blog_tags, icon_url, NULL, NULL, NULL
FROM submissions;

-- 索引随旧表一起删除，换名后按新枚举重建。
DROP TABLE submissions;
ALTER TABLE submissions_new RENAME TO submissions;

-- C-11：待验证归属同样占用 feed_url，防止同一 feed 挂着多个待处理申请。
CREATE UNIQUE INDEX idx_submissions_feed_url
    ON submissions (feed_url)
    WHERE status IN ('draft', 'pending_ownership', 'pending_review');

CREATE INDEX idx_submissions_user_time ON submissions (user_id, created_at DESC, id DESC);

-- C-10 同口径：challenge 全局唯一，未签发时为 NULL 不参与唯一性。
CREATE UNIQUE INDEX idx_submissions_challenge
    ON submissions (challenge)
    WHERE challenge IS NOT NULL;
