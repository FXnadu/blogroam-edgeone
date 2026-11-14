-- 0005_follows.down.sql · 回滚关注表（发布回滚路径，X-02 §5）
DROP INDEX IF EXISTS idx_follows_blog;
DROP INDEX IF EXISTS idx_follows_user_time;
DROP TABLE IF EXISTS follows;
