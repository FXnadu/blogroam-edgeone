-- 0020_outbox_bug_report.up.sql · 通知类型加 bug_report（F-15 问题反馈 / X-02 §1.1）
--
-- 为什么要重建表而不是 ADD COLUMN：kind 的 CHECK 枚举要新增 'bug_report'，
-- SQLite 无法 ALTER 约束，沿用 0018 的「建新表 → 拷数据 → 换名」标准流程。
-- notification_outbox 不被任何表外键引用（它自己也不引用别的表），
-- 事务内 DROP 不触发 FK 连锁。
--
-- 存量口径：五种既有通知原样搬迁，不猜、不改写。'bug_report' 是本迁移之后
-- 才会出现的新行，开发库里的历史 bug_report 行不存在，无需回填。
--
-- 方向差异（F-15 §5）：前五种是「站方 → 用户」，'bug_report' 是「访客 → 站方
-- 邮箱」，recipient 恒为 email:<FEEDBACK_TO_EMAIL>，payload 携用户自填正文
-- （F-11 §4 登记的第二个 payload 例外）。

CREATE TABLE notification_outbox_new (
    id            TEXT PRIMARY KEY,
    kind          TEXT NOT NULL
                  CHECK (kind IN ('magic_link', 'claim_result', 'submission_result',
                                  'source_unhealthy', 'source_recovered', 'bug_report')),
    ref_id        TEXT,
    recipient     TEXT NOT NULL,            -- user:<id> 或 email:<小写地址>，幂等键组成
    payload       TEXT NOT NULL,            -- JSON；bug_report 之外的类型不含正文与 token 明文（F-11 §4）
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

-- 索引随旧表一起删除，换名后原样重建（C-13 幂等键与 F-11 worker 扫描各一条）。
DROP TABLE notification_outbox;
ALTER TABLE notification_outbox_new RENAME TO notification_outbox;

CREATE UNIQUE INDEX idx_outbox_idempotency
    ON notification_outbox (kind, COALESCE (ref_id, ''), recipient);

CREATE INDEX idx_outbox_status_retry ON notification_outbox (status, next_retry_at);
