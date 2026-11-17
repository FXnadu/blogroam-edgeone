-- 0020_outbox_bug_report.down.sql · 回滚 bug_report 类型
--
-- 回滚后 'bug_report' 不在旧 CHECK 枚举内，先删除其 outbox 行，否则重建表时
-- 约束校验直接失败。反馈正文只活在这些行与已投递的邮件里：pending / retry
-- 状态的行尚未送达站方邮箱，回滚即丢失（v1 未上线，不做二次导出）。
DELETE FROM notification_outbox WHERE kind = 'bug_report';

CREATE TABLE notification_outbox_old (
    id            TEXT PRIMARY KEY,
    kind          TEXT NOT NULL
                  CHECK (kind IN ('magic_link', 'claim_result', 'submission_result',
                                  'source_unhealthy', 'source_recovered')),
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

INSERT INTO notification_outbox_old (
    id, kind, ref_id, recipient, payload, channel, status, attempts,
    next_retry_at, last_error, sent_at, created_at
)
SELECT
    id, kind, ref_id, recipient, payload, channel, status, attempts,
    next_retry_at, last_error, sent_at, created_at
FROM notification_outbox;

DROP TABLE notification_outbox;
ALTER TABLE notification_outbox_old RENAME TO notification_outbox;

CREATE UNIQUE INDEX idx_outbox_idempotency
    ON notification_outbox (kind, COALESCE (ref_id, ''), recipient);

CREATE INDEX idx_outbox_status_retry ON notification_outbox (status, next_retry_at);
