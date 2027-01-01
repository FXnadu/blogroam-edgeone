-- 0021_outbox_email_apply.up.sql · 通知类型加 email_apply（邮件提交博客入驻）
--
-- 沿用 0020 的标准流程：kind 的 CHECK 枚举要新增值，SQLite 无法 ALTER 约束，
-- 因此「建新表 → 拷数据 → 换名」。notification_outbox 不被任何表外键引用，
-- 事务内 DROP 不触发 FK 连锁。
--
-- 存量口径：前七种通知原样搬迁，不猜、不改写。email_apply 是本迁移之后才会
-- 出现的新行，开发库里的历史行不存在，无需回填。
--
-- 方向差异：与 bug_report 同为「访客 → 站方邮箱」，recipient 恒为
-- email:<FEEDBACK_TO_EMAIL>，payload 携用户自填的博客资料（同属 F-11 §4
-- payload 含用户原文的例外类型）。

CREATE TABLE notification_outbox_new (
    id            TEXT PRIMARY KEY,
    kind          TEXT NOT NULL
                  CHECK (kind IN ('magic_link', 'claim_result', 'submission_result',
                                  'source_unhealthy', 'source_recovered', 'bug_report',
                                  'email_apply')),
    ref_id        TEXT,
    recipient     TEXT NOT NULL,            -- user:<id> 或 email:<小写地址>，幂等键组成
    payload       TEXT NOT NULL,            -- JSON；其余类型不含正文与 token 明文（F-11 §4）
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
SELECT
    id, kind, ref_id, recipient, payload, channel, status, attempts,
    next_retry_at, last_error, sent_at, created_at
FROM notification_outbox;

DROP TABLE notification_outbox;
ALTER TABLE notification_outbox_new RENAME TO notification_outbox;

CREATE UNIQUE INDEX idx_outbox_idempotency
    ON notification_outbox (kind, COALESCE (ref_id, ''), recipient);

CREATE INDEX idx_outbox_status_retry ON notification_outbox (status, next_retry_at);
