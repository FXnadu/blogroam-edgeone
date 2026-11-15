-- 0010_blog_classification.down.sql · 回滚博客自填分类
-- 先删索引再删列；SQLite 3.35+ 支持 ALTER TABLE DROP COLUMN（0008 / 0009 down 已用）。

DROP INDEX IF EXISTS idx_blogs_blog_type;

ALTER TABLE blogs DROP COLUMN blog_type;
ALTER TABLE blogs DROP COLUMN blog_tags;

ALTER TABLE submissions DROP COLUMN blog_type;
ALTER TABLE submissions DROP COLUMN blog_tags;
