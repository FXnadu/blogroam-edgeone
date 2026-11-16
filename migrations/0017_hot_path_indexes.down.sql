-- 0017_hot_path_indexes.down.sql · 回滚四条热路径索引
-- 只删索引，不动数据与约束；DROP INDEX IF EXISTS 保证重复执行幂等。

DROP INDEX IF EXISTS idx_magic_links_email_time;
DROP INDEX IF EXISTS idx_notifications_user_time;
DROP INDEX IF EXISTS idx_claims_user_status;
DROP INDEX IF EXISTS idx_submissions_user_time;
