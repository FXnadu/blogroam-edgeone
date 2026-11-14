-- 0003_feed_validators.down.sql · 回滚验证器列（T-2.9 剩余）
-- SQLite 3.35+ 支持 DROP COLUMN；modernc.org/sqlite v1.62 满足。
-- 回滚后条件请求退化为恒全量抓取（功能不中断，仅失去 304 优化）。

ALTER TABLE blogs DROP COLUMN last_modified;
ALTER TABLE blogs DROP COLUMN etag;
