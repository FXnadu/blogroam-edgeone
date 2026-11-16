-- 0018_submission_ownership.down.sql · 回滚入驻归属验证列与 pending_ownership 态
--
-- 回滚后 'pending_ownership' 不在旧 CHECK 枚举内，先退回 'draft'（申请人重新提交即可），
-- 否则重建表时约束校验会直接失败。归属验证进度（challenge / verified_at）随之丢弃。

UPDATE submissions SET status = 'draft' WHERE status = 'pending_ownership';

CREATE TABLE submissions_old (
    id                TEXT PRIMARY KEY,
    user_id           TEXT NOT NULL REFERENCES users (id),
    blog_name         TEXT NOT NULL,
    site_url          TEXT NOT NULL,
    feed_url          TEXT NOT NULL,
    author_name       TEXT,
    description       TEXT,
    contact           TEXT,
    status            TEXT NOT NULL
                      CHECK (status IN ('draft', 'pending_review', 'approved', 'rejected')),
    auto_check_result TEXT,
    reject_reason     TEXT,
    reviewed_by       TEXT,
    reviewed_at       INTEGER,
    created_at        INTEGER NOT NULL,
    blog_tags         TEXT NOT NULL DEFAULT '',
    icon_url          TEXT
);

INSERT INTO submissions_old (
    id, user_id, blog_name, site_url, feed_url, author_name, description, contact,
    status, auto_check_result, reject_reason, reviewed_by, reviewed_at, created_at,
    blog_tags, icon_url
)
SELECT
    id, user_id, blog_name, site_url, feed_url, author_name, description, contact,
    status, auto_check_result, reject_reason, reviewed_by, reviewed_at, created_at,
    blog_tags, icon_url
FROM submissions;

DROP TABLE submissions;
ALTER TABLE submissions_old RENAME TO submissions;

CREATE UNIQUE INDEX idx_submissions_feed_url
    ON submissions (feed_url)
    WHERE status IN ('draft', 'pending_review');

CREATE INDEX idx_submissions_user_time ON submissions (user_id, created_at DESC, id DESC);
