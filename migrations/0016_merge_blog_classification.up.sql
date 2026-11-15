-- 0016_merge_blog_classification.up.sql · 将博客主类型合并进博客自填标签
-- 旧 blog_type 非空且未以完整逗号边界项出现在 blog_tags 时， prepend 到标签开头。
-- 不截断历史文本；tags / article_tags（文章派生标签）不在本迁移范围内。

UPDATE blogs
SET blog_tags = CASE
	WHEN blog_type = '' OR blog_tags = '' THEN blog_type || blog_tags
	WHEN instr(',' || blog_tags || ',', ',' || blog_type || ',') > 0 THEN blog_tags
	ELSE blog_type || ',' || blog_tags
END;

UPDATE submissions
SET blog_tags = CASE
	WHEN blog_type = '' OR blog_tags = '' THEN blog_type || blog_tags
	WHEN instr(',' || blog_tags || ',', ',' || blog_type || ',') > 0 THEN blog_tags
	ELSE blog_type || ',' || blog_tags
END;

DROP INDEX IF EXISTS idx_blogs_blog_type;

ALTER TABLE blogs DROP COLUMN blog_type;
ALTER TABLE submissions DROP COLUMN blog_type;
