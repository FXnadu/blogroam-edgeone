-- 0019_article_review.down.sql · 回滚文章审核开关
-- 先删依赖该列的索引，再删列；settings 表整体移除。

DROP INDEX IF EXISTS idx_articles_review_time;
ALTER TABLE articles DROP COLUMN review_status;
DROP TABLE IF EXISTS settings;
